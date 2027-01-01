package vm

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// arith evaluates +, -, *, /, % with Buzz's numeric promotion rules.
// optimization: int+int fast path avoids float promotion for the hot case.
// measured: eliminates conditional float-check on every arithmetic op.
// trade-off: code slightly longer; branch predictor handles it well.
// assumes: tagInt and tagFloat are distinct (value.go invariant).
func arith(vm *VM, op OpCode, left, right Value) (Value, error) {
	// Fast path: int op int (most common in loops)
	if left.tag() == tagInt && right.tag() == tagInt {
		return intArith(op, int64(left.num()), int64(right.num()))
	}

	// String concatenation (OpAdd only)
	if op == OpAdd {
		if left.tag() == tagStr {
			// A short left is interned with right, as appendString would, so
			// staging right in the scratch first copies it twice and leaves the
			// scratch at right's size for the VM's life.
			if l := vm.asString(left); l.buf == nil && len(l.V) < strBufThreshold {
				return vm.newString(l.V + right.String()), nil
			}
			vm.strScratch = append(vm.strScratch[:0], right.String()...)
			return vm.appendString(left, vm.strScratch), nil
		}
		if left.tag() == tagList && right.tag() == tagList {
			leftList, rightList := vm.asList(left), vm.asList(right)
			merged := make([]Value, 0, len(leftList.Items)+len(rightList.Items))
			merged = append(merged, leftList.Items...)
			merged = append(merged, rightList.Items...)
			return alloc(vm, tagList, &listObj{Items: merged}), nil
		}
		// Map merge, the counterpart of list concatenation above. Both operands are
		// left untouched (a fresh map is built) because `+` is an expression, not a
		// mutation: `a + b` must not alter a, even though `a += b` reassigns it.
		// Right wins on a duplicate key, matching upstream and every other merge in
		// the language.
		if left.tag() == tagMap && right.tag() == tagMap {
			leftMap, rightMap := left.asMap(), right.asMap()
			merged := newMapObj()
			out := vm.allocMap(merged)
			for i, k := range leftMap.keyVals {
				merged.setVal(k, leftMap.Vals[i])
			}
			for i, k := range rightMap.keyVals {
				merged.setVal(k, rightMap.Vals[i])
			}
			return out, nil
		}
	}

	if k := left.sizedKind(); k != 0 {
		return vm.sizedBinop(k, sizedOpOf[op], left, right)
	}

	// Float promotion
	leftFloat, leftOk := asNumeric(left)
	rightFloat, rightOk := asNumeric(right)
	if !leftOk || !rightOk {
		return Null, fmt.Errorf("buzz: cannot apply %q to %s and %s",
			opSymbol(op), left.buzzKind(), right.buzzKind())
	}
	return floatArith(op, leftFloat, rightFloat)
}

func intArith(op OpCode, a, b int64) (Value, error) {
	switch op {
	case OpAdd:
		return IntValue(a + b), nil
	case OpSub:
		return IntValue(a - b), nil
	case OpMul:
		return IntValue(a * b), nil
	case OpDiv:
		if b == 0 {
			return Null, fmt.Errorf("buzz: integer division by zero")
		}
		return IntValue(a / b), nil
	case OpMod:
		if b == 0 {
			return Null, fmt.Errorf("buzz: integer modulo by zero")
		}
		return IntValue(floorMod(a, b)), nil
	default:
		return Null, fmt.Errorf("buzz: unknown arith opcode %d", op)
	}
}

// floorMod is upstream's int `%` (Zig's @mod): the result takes the divisor's
// sign, where Go's `%` takes the dividend's. b must not be 0.
func floorMod(a, b int64) int64 {
	r := a % b
	if r != 0 && (r^b) < 0 {
		r += b
	}
	return r
}

// FloatToInt truncates f toward zero to a Buzz int. NaN, an infinity or a
// value past 48 bits is an error: Go's int64(f) answers whatever the CPU
// gives there, and upstream's @intFromFloat traps.
func FloatToInt(f float64) (int64, error) {
	t := math.Trunc(f)
	if math.IsNaN(f) || t < -(1<<47) || t >= 1<<47 {
		return 0, fmt.Errorf("buzz: %v does not fit a 48-bit int", f)
	}
	return int64(t), nil
}

// floorModFloat is upstream's double `%`, floored like floorMod; math.Mod
// truncates.
func floorModFloat(a, b float64) float64 {
	r := math.Mod(a, b)
	if r != 0 && (r < 0) != (b < 0) {
		r += b
	}
	return r
}

func floatArith(op OpCode, a, b float64) (Value, error) {
	switch op {
	case OpAdd:
		return FloatValue(a + b), nil
	case OpSub:
		return FloatValue(a - b), nil
	case OpMul:
		return FloatValue(a * b), nil
	case OpDiv:
		if b == 0 {
			return Null, fmt.Errorf("buzz: division by zero")
		}
		return FloatValue(a / b), nil
	case OpMod:
		// Guarded like OpDiv above rather than returning math.Mod's NaN, so a zero
		// divisor reports the same way whichever numeric type it came from.
		if b == 0 {
			return Null, fmt.Errorf("buzz: modulo by zero")
		}
		return FloatValue(floorModFloat(a, b)), nil
	default:
		return Null, fmt.Errorf("buzz: unknown arith opcode %d", op)
	}
}

// floatBinop is the float+float fast path shared by the fused superinstruction
// handlers (OpBinLL/OpBinLC). It mirrors what applyBinop would
// compute for two float operands, but inline, skipping arith's int/str probes,
// the two asNumeric type switches, and floatArith's opcode switch.
//
// ok==false means "not a float-handled op here, fall back to applyBinop": that
// is OpMod (kept off this hot path; arith computes the fmod) and float division
// by zero, which must surface arith's exact error. The standalone OpAdd/OpSub/…
// handlers inline their own single-op float path (the op is statically known
// there); this helper exists only where the sub-opcode is a runtime value.
//
// optimization: collapses the float arithmetic/compare dispatch the fused ops
//
//	otherwise pay via applyBinop→arith→asNumeric×2→floatArith. The float kernels
//	(Mandelbrot, NBody) drive their inner-loop locals through the fused ops, so
//	every iteration hit that chain before this path.
//	measured: BenchmarkComparison/{Mandelbrot,NBody}/Warm/Gopherbuzz -14.8% /
//	  -7.5% ns/op (benchstat n=10, Go 1.25.10, amd64; Mandelbrot -22% B/op);
//	  see benchmarks/comparison and bench/floatfast.txt.
//	trade-off: a second tag-pair test per fused op on the int-operand path
//	  (one predicted-not-taken branch); int benches (LoopSum/Fib) unchanged.
//	assumes: caller has verified both operands are tagFloat.
func floatBinop(op OpCode, a, b float64) (Value, bool) {
	switch op {
	case OpAdd:
		return FloatValue(a + b), true
	case OpSub:
		return FloatValue(a - b), true
	case OpMul:
		return FloatValue(a * b), true
	case OpDiv:
		if b == 0 {
			return Null, false // let arith() raise buzz's float divide-by-zero error
		}
		return FloatValue(a / b), true
	case OpLess:
		return BoolValue(a < b), true
	case OpLessEqual:
		return BoolValue(a <= b), true
	case OpGreater:
		return BoolValue(a > b), true
	case OpGreaterEqual:
		return BoolValue(a >= b), true
	case OpEqual:
		return BoolValue(a == b), true
	case OpNotEqual:
		return BoolValue(a != b), true
	}
	return Null, false // OpMod → applyBinop computes the float remainder
}

// applyBinop dispatches a fused binary op (OpBinLC) to the same semantics
// the unfused opcode would run. It is the polymorphic fallback the fused handler
// uses once its inline int fast path misses; keeping it here means the fused op
// and the standalone OpAdd/OpLess/… handlers can never drift apart.
func applyBinop(vm *VM, op OpCode, left, right Value) (Value, error) {
	switch op {
	case OpAdd, OpSub, OpMul, OpDiv, OpMod:
		return arith(vm, op, left, right) // arith handles str/list concat for OpAdd
	case OpLess, OpLessEqual, OpGreater, OpGreaterEqual:
		return compare(vm, op, left, right)
	case OpEqual:
		return BoolValue(valuesEqual(left, right)), nil
	case OpNotEqual:
		return BoolValue(!valuesEqual(left, right)), nil
	default:
		return Null, fmt.Errorf("buzz: bad fused op %d", op)
	}
}

// compare evaluates <, >, <=, >= for numbers and strings.
func compare(vm *VM, op OpCode, left, right Value) (Value, error) {
	// Fast path: int vs int
	if left.tag() == tagInt && right.tag() == tagInt {
		a, b := int64(left.num()), int64(right.num())
		var result bool
		switch op {
		case OpLess:
			result = a < b
		case OpLessEqual:
			result = a <= b
		case OpGreater:
			result = a > b
		default: // OpGreaterEqual
			result = a >= b
		}
		return BoolValue(result), nil
	}

	// String comparison
	if left.tag() == tagStr && right.tag() == tagStr {
		order := strings.Compare(vm.asString(left).V, vm.asString(right).V)
		return BoolValue(cmpResult(op, order)), nil
	}

	if k := left.sizedKind(); k != 0 {
		return vm.sizedBinop(k, sizedOpOf[op], left, right)
	}

	// Float promotion
	leftFloat, leftOk := asNumeric(left)
	rightFloat, rightOk := asNumeric(right)
	if !leftOk || !rightOk {
		return Null, fmt.Errorf("buzz: cannot compare %s and %s", left.buzzKind(), right.buzzKind())
	}
	var order int
	switch {
	case leftFloat < rightFloat:
		order = -1
	case leftFloat > rightFloat:
		order = 1
	}
	return BoolValue(cmpResult(op, order)), nil
}

func cmpResult(op OpCode, order int) bool {
	switch op {
	case OpLess:
		return order < 0
	case OpGreater:
		return order > 0
	case OpLessEqual:
		return order <= 0
	default: // OpGreaterEqual
		return order >= 0
	}
}

func asNumeric(v Value) (float64, bool) {
	switch v.tag() {
	case tagInt:
		return float64(int64(v.num())), true
	case tagFloat:
		return math.Float64frombits(v.num()), true
	default:
		return 0, false
	}
}

func asInt(v Value) (int64, bool) {
	switch v.tag() {
	case tagInt:
		return int64(v.num()), true
	case tagFloat:
		return int64(math.Float64frombits(v.num())), true
	default:
		k, bits, ok := v.Sized()
		if !ok {
			return 0, false
		}
		// A uint64 past MaxInt64 indexes nothing; clamping keeps it out of bounds.
		if !k.signed() && bits > math.MaxInt64 {
			return math.MaxInt64, true
		}
		return int64(bits), true
	}
}

// errorOutOfBound words a bad subscript as upstream's vm.zig does: "Out of bound list
// access." for a list either way, but for a str "string" when the index is negative
// and "str" when it is past the end.
func errorOutOfBound(kind string, i int64, n int) error {
	return fmt.Errorf("buzz: Out of bound %s access (index %d, len %d)", kind, i, n)
}

// indexGet evaluates obj[idx] for lists, strs (int) and maps (any key; see
// mapKeyEqual). When optional is set (the checked subscript form obj[?idx]), an
// out-of-bounds list/str index yields null instead of an error.
func indexGet(vm *VM, obj, idx Value, optional bool) (Value, error) {
	switch obj.tag() {
	case tagList:
		list := vm.asList(obj)
		i, ok := asInt(idx)
		if !ok {
			return Null, fmt.Errorf("buzz: list index must be an int, got %s", idx.buzzKind())
		}
		if i < 0 || i >= int64(len(list.Items)) {
			if optional {
				return Null, nil
			}
			return Null, errorOutOfBound("list", i, len(list.Items))
		}
		return list.Items[i], nil
	case tagStr:
		// Yields a one-BYTE string, as upstream does, so s[i] agrees with len(), sub()
		// and foreach: a multibyte character spans several indexes.
		s := vm.asString(obj).V
		i, ok := asInt(idx)
		if !ok {
			return Null, fmt.Errorf("buzz: str index must be an int, got %s", idx.buzzKind())
		}
		if i < 0 || i >= int64(len(s)) {
			if optional {
				return Null, nil
			}
			if i < 0 {
				return Null, errorOutOfBound("string", i, len(s))
			}
			return Null, errorOutOfBound("str", i, len(s))
		}
		return vm.newString(s[i : i+1]), nil
	case tagMap:
		m := vm.asMap(obj)
		if v, ok := m.getVal(idx); ok {
			return v, nil
		}
		return Null, nil
	default:
		return Null, fmt.Errorf("buzz: cannot index %s", obj.buzzKind())
	}
}

// errorImmutable reports an in-place mutation of an immutable value. Buzz
// collections and objects are immutable unless built with `mut`.
func errorImmutable(kind string) error {
	return fmt.Errorf("buzz: cannot mutate immutable %s (declare it with `mut`)", kind)
}

// setIndex evaluates obj[idx] = val for lists and maps.
func setIndex(vm *VM, obj, idx, val Value) error {
	switch obj.tag() {
	case tagList:
		list := vm.asList(obj)
		if !list.Mut {
			return errorImmutable("list")
		}
		i, ok := asInt(idx)
		if !ok {
			return fmt.Errorf("buzz: list index must be an int, got %s", idx.buzzKind())
		}
		if i < 0 || i >= int64(len(list.Items)) {
			return errorOutOfBound("list", i, len(list.Items))
		}
		list.Items[i] = val
		return nil
	case tagMap:
		m := vm.asMap(obj)
		if !m.Mut {
			return errorImmutable("map")
		}
		m.setVal(idx, val)
		return nil
	default:
		return fmt.Errorf("buzz: cannot index-assign %s", obj.buzzKind())
	}
}

// setMember evaluates obj.name = val for maps and object instances.
func setMember(vm *VM, obj Value, name string, val Value) error {
	switch obj.tag() {
	case tagMap:
		m := vm.asMap(obj)
		if !m.Mut {
			return errorImmutable("map")
		}
		m.set(name, val)
		return nil
	case tagObject:
		inst := vm.asObject(obj)
		if !inst.Mut {
			return errorImmutable("object")
		}
		if i := inst.Def.fieldIndex(name); i >= 0 {
			inst.Fields[i] = val
			return nil
		}
		return fmt.Errorf("buzz: object %s has no field %q", inst.Def.Name, name)
	case tagObjectDef:
		// Static fields are the one writable member of a type value, and they carry
		// no `mut` requirement: the type is shared state by declaration, not an
		// instance whose mutability the constructor chose.
		def := vm.asObjectDef(obj)
		if i := def.staticFieldIndex(name); i >= 0 {
			def.StaticFields[i].Val = val
			return nil
		}
		return fmt.Errorf("buzz: object %s has no static field %q", def.Name, name)
	default:
		return fmt.Errorf("buzz: cannot set field on %s", obj.buzzKind())
	}
}

// builtinMethod resolves a built-in method on a primitive receiver and returns
// the callable itself rather than a Value for it, so a call site can invoke it
// without allocating (see newDirect and OpInvoke). nil means name is not a
// builtin method of obj.
//
// A map receiver is deliberately NOT handled here: a stored key of the same name
// shadows the builtin, and honouring that rule inside this function would cost
// every record field read a second map lookup. getMember and OpInvoke each apply
// the priority themselves, against a single map lookup, and call mapMethod
// directly.
func builtinMethod(vm *VM, obj Value, name string) *directObj {
	switch obj.tag() {
	case tagList:
		return listMethod(vm, obj, name)
	case tagStr:
		return stringMethod(vm, obj, name)
	case tagFib:
		return fibMethod(vm, obj, name)
	case tagPat:
		return patMethod(vm, obj, name)
	case tagRange:
		return rngMethod(vm, obj, name)
	}
	return nil
}

// boundBuiltin makes the value of a built-in method read off recv and not called.
// It names recv, whose items the method reads through Go pointers no mark follows.
func (vm *VM) boundBuiltin(method *directObj, recv Value) Value {
	method.captures = []Value{recv}
	return alloc(vm, tagDirect, method)
}

// getMember resolves obj.name.
func getMember(vm *VM, obj Value, name string) (Value, error) {
	switch obj.tag() {
	case tagList, tagStr, tagFib, tagPat, tagRange:
		if d := builtinMethod(vm, obj, name); d != nil {
			return vm.boundBuiltin(d, obj), nil
		}
		return Null, nil
	case tagMap:
		m := vm.asMap(obj)
		// A STORED KEY wins over a builtin of the same name. gopherbuzz represents an
		// anonymous object literal as a map, and upstream's anonymous objects have
		// fields and no methods at all -- so for the record-shaped maps that access
		// `.field` on, the field is the only sensible answer. The priority used to be
		// the other way, which meant adding any builtin could silently shadow a field:
		// `obj{ map: {K: V} }` stopped reading its `map` field the moment map.map
		// existed. A name the map does not hold still resolves to the builtin.
		// OpInvoke mirrors this ordering; keep the two in step.
		if v, ok := m.get(name); ok {
			return v, nil
		}
		if bm := mapMethod(vm, obj, name); bm != nil {
			return vm.boundBuiltin(bm, obj), nil
		}
		return Null, nil
	case tagObject:
		instance := vm.asObject(obj)
		if i := instance.Def.fieldIndex(name); i >= 0 {
			return instance.Fields[i], nil
		}
		if method, ok := instance.Def.method(name); ok {
			bound := *method
			bound.This = obj
			return vm.allocFun(&bound), nil
		}
		return Null, nil
	case tagObjectDef:
		// Member access on a type value resolves a static method (Foo.make): the
		// unbound closure, callable with no receiver. Instance methods live on
		// instances, not the type, so they are not resolvable here.
		def := vm.asObjectDef(obj)
		if s, ok := def.staticMethod(name); ok {
			return vm.allocFun(s), nil
		}
		if i := def.staticFieldIndex(name); i >= 0 {
			return def.StaticFields[i].Val, nil
		}
		return Null, nil
	case tagEnumDef:
		enumDef := vm.asEnumDef(obj)
		for i, c := range enumDef.Cases {
			if c == name {
				return vm.enumCase(obj, i), nil
			}
		}
		return Null, fmt.Errorf("buzz: enum %s has no case %q", enumDef.Name, name)
	case tagEnumVal:
		switch name {
		case "name":
			return vm.newString(vm.asEnumVal(obj).Case), nil
		case "value":
			return vm.asEnumVal(obj).Val, nil
		}
		return Null, nil
	default:
		return Null, nil
	}
}

// ReceiverKind names a primitive receiver whose built-in methods a static reader
// can ask about through BuiltinMethods and HasBuiltinMethod.
type ReceiverKind uint8

const (
	ListReceiver ReceiverKind = iota
	MapReceiver
	StrReceiver
)

// builtinMethodNames is every name listMethod, mapMethod and stringMethod resolve,
// sorted. TestBuiltinMethodNamesMatchDispatch reads those switches and fails when
// a case and this table disagree in either direction.
var builtinMethodNames = [...][]string{
	ListReceiver: {
		"append", "clone", "cloneImmutable", "cloneMutable", "copyImmutable", "copyMutable",
		"fill", "filter", "forEach", "indexOf", "insert", "join", "len", "map", "pop",
		"reduce", "remove", "reverse", "sort", "sub",
	},
	MapReceiver: {
		"clone", "cloneImmutable", "cloneMutable", "copyImmutable", "copyMutable", "diff",
		"filter", "forEach", "hasKey", "intersect", "keys", "len", "map", "reduce", "remove",
		"size", "sort", "values",
	},
	StrReceiver: {
		"bin", "byte", "decodeBase64", "encodeBase64", "endsWith", "hex", "indexOf", "len",
		"lower", "repeat", "replace", "split", "startsWith", "sub", "trim", "upper",
		"utf8Codepoints", "utf8Len", "utf8Valid",
	},
}

// BuiltinMethods returns the sorted names of k's built-in methods. The slice is
// a copy the caller may keep or modify.
func BuiltinMethods(k ReceiverKind) []string {
	return slices.Clone(builtinMethodNames[k])
}

// HasBuiltinMethod reports whether name is a built-in method of k. For a map it
// answers for the builtin alone; a stored key of the same name still shadows it
// at run time.
func HasBuiltinMethod(k ReceiverKind, name string) bool {
	_, found := slices.BinarySearch(builtinMethodNames[k], name)
	return found
}

// listMethod returns the callable for the named built-in List method, or nil if
// name is not a known list method. It returns a *directObj rather than a Value
// so an immediate call never allocates one; see newDirect.
func listMethod(vm *VM, list Value, name string) *directObj {
	lo := vm.asList(list)
	// In-place mutators require a mutable list (immutable by default).
	switch name {
	case "append", "insert", "remove", "pop", "fill":
		if !lo.Mut {
			return newDirect("list."+name, func(context.Context, []Value) (Value, error) {
				return Null, errorImmutable("list")
			})
		}
	}
	switch name {
	case "len":
		return newDirect("list.len", func(_ context.Context, _ []Value) (Value, error) {
			return IntValue(int64(len(lo.Items))), nil
		})
	case "append":
		return newDirect("list.append", func(_ context.Context, args []Value) (Value, error) {
			if len(args) < 1 {
				return Null, fmt.Errorf("list.append: requires a value argument")
			}
			lo.Items = append(lo.Items, args[0])
			return Null, nil
		})
	case "insert":
		return newDirect("list.insert", func(_ context.Context, args []Value) (Value, error) {
			if len(args) < 2 || !args[0].IsInt() {
				return Null, fmt.Errorf("list.insert: requires (int index, T value)")
			}
			at := args[0].AsInt()
			if at < 0 || at > int64(len(lo.Items)) {
				return Null, fmt.Errorf("list.insert: index %d out of range [0,%d]", at, len(lo.Items))
			}
			idx := int(at)
			lo.Items = append(lo.Items, Null)
			copy(lo.Items[idx+1:], lo.Items[idx:])
			lo.Items[idx] = args[1]
			return args[1], nil
		})
	case "remove":
		return newDirect("list.remove", func(_ context.Context, args []Value) (Value, error) {
			if len(args) < 1 || !args[0].IsInt() {
				return Null, fmt.Errorf("list.remove: requires int index")
			}
			at := args[0].AsInt()
			// Out of bounds is NULL, not an error: upstream documents remove as
			// "removes and returns the item at `at`, or null when out of bounds", and
			// its tests assert `list.remove(12) == null`. Raising made a miss
			// unrecoverable where upstream lets the caller coalesce it.
			if at < 0 || at >= int64(len(lo.Items)) {
				return Null, nil
			}
			idx := int(at)
			removed := lo.Items[idx]
			lo.Items = append(lo.Items[:idx], lo.Items[idx+1:]...)
			return removed, nil
		})
	case "pop":
		return newDirect("list.pop", func(_ context.Context, _ []Value) (Value, error) {
			if len(lo.Items) == 0 {
				return Null, nil
			}
			last := lo.Items[len(lo.Items)-1]
			lo.Items = lo.Items[:len(lo.Items)-1]
			return last, nil
		})
	case "sub":
		return newDirect("list.sub", func(_ context.Context, args []Value) (Value, error) {
			if len(args) < 1 || !args[0].IsInt() {
				return Null, fmt.Errorf("list.sub: requires (int start, int? len)")
			}
			start := args[0].AsInt()
			if start < 0 {
				start = 0
			}
			if start > int64(len(lo.Items)) {
				return vm.listValue(nil, lo.Mut), nil
			}
			end := int64(len(lo.Items))
			if len(args) >= 2 && args[1].IsInt() {
				length := args[1].AsInt()
				if length < 0 {
					length = 0
				}
				if start+length < end {
					end = start + length
				}
			}
			cp := make([]Value, end-start)
			copy(cp, lo.Items[start:end])
			return vm.listValue(cp, lo.Mut), nil
		})
	case "indexOf":
		return newDirect("list.indexOf", func(_ context.Context, args []Value) (Value, error) {
			if len(args) < 1 {
				return Null, fmt.Errorf("list.indexOf: requires a value argument")
			}
			for i, it := range lo.Items {
				if it.Equal(args[0]) {
					return IntValue(int64(i)), nil
				}
			}
			return Null, nil
		})
	case "join":
		return newDirect("list.join", func(_ context.Context, args []Value) (Value, error) {
			sep := ""
			if len(args) >= 1 && args[0].IsString() {
				sep = args[0].AsString()
			}
			parts := make([]string, len(lo.Items))
			for i, it := range lo.Items {
				parts[i] = it.String()
			}
			return vm.newString(strings.Join(parts, sep)), nil
		})
	case "forEach":
		return newDirect("list.forEach", func(ctx context.Context, args []Value) (Value, error) {
			if len(args) < 1 {
				return Null, fmt.Errorf("list.forEach: requires a callback function")
			}
			cb := newCallback(ctx, vm, args[0])
			vm.holdSpan(lo.Items)
			for i, it := range lo.Items {
				if _, err := cb.call(IntValue(int64(i)), it); err != nil {
					return Null, err
				}
			}
			return Null, nil
		})
	case "map":
		return newDirect("list.map", func(ctx context.Context, args []Value) (Value, error) {
			if len(args) < 1 {
				return Null, fmt.Errorf("list.map: requires a callback function")
			}
			cb := newCallback(ctx, vm, args[0])
			items := lo.Items
			out := make([]Value, len(items))
			vm.holdSpan(items)
			vm.holdSpan(out)
			for i, it := range items {
				v, err := cb.call(IntValue(int64(i)), it)
				if err != nil {
					return Null, err
				}
				out[i] = v
			}
			return vm.listValue(out, false), nil
		})
	case "filter":
		return newDirect("list.filter", func(ctx context.Context, args []Value) (Value, error) {
			if len(args) < 1 {
				return Null, fmt.Errorf("list.filter: requires a callback function")
			}
			cb := newCallback(ctx, vm, args[0])
			vm.holdSpan(lo.Items)
			var out []Value
			for i, it := range lo.Items {
				v, err := cb.call(IntValue(int64(i)), it)
				if err != nil {
					return Null, err
				}
				if v.Bool() {
					out = append(out, it)
				}
			}
			return vm.listValue(out, lo.Mut), nil
		})
	case "reduce":
		return newDirect("list.reduce", func(ctx context.Context, args []Value) (Value, error) {
			if len(args) < 2 {
				return Null, fmt.Errorf("list.reduce: requires (callback, initial)")
			}
			cb := newCallback(ctx, vm, args[0])
			vm.holdSpan(lo.Items)
			acc := args[1]
			for i, it := range lo.Items {
				v, err := cb.call(IntValue(int64(i)), it, acc)
				if err != nil {
					return Null, err
				}
				acc = v
			}
			return acc, nil
		})
	case "sort":
		return newDirect("list.sort", func(ctx context.Context, args []Value) (Value, error) {
			if len(args) < 1 {
				return Null, fmt.Errorf("list.sort: requires a comparator callback")
			}
			cb := newCallback(ctx, vm, args[0])
			// Upstream sorts IN PLACE and returns the list ("Sorts the list in place with
			// the comparison callback and returns the list"), so its own tests discard the
			// result and inspect the receiver. Sorting a copy left the receiver untouched.
			if !lo.Mut {
				return Null, errorImmutable("list")
			}
			// Sort a snapshot, then write it back. The comparator can
			// resize this list mid-sort, and an in-place sort would index
			// a stale array.
			snapshot := make([]Value, len(lo.Items))
			copy(snapshot, lo.Items)
			vm.holdSpan(snapshot)
			identity := func(v Value) Value { return v }
			if err := sortStable(snapshot, &cb, identity); err != nil {
				return Null, err
			}
			// Only as many elements as the list still has: a comparator that shrank it
			// must not resurrect the dropped tail.
			copy(lo.Items, snapshot[:min(len(lo.Items), len(snapshot))])
			return list, nil
		})
	case "reverse":
		return newDirect("list.reverse", func(_ context.Context, _ []Value) (Value, error) {
			cp := make([]Value, len(lo.Items))
			for i, v := range lo.Items {
				cp[len(lo.Items)-1-i] = v
			}
			return vm.listValue(cp, lo.Mut), nil
		})
	case "fill":
		// fill(value, start: int?, len: int?): upstream fills a RANGE, defaulting to
		// the whole list. Ignoring start/len silently filled everything, which passes
		// the simple case and quietly corrupts the windowed one.
		return newDirect("list.fill", func(_ context.Context, args []Value) (Value, error) {
			if len(args) < 1 {
				return Null, fmt.Errorf("list.fill: requires a value argument")
			}
			n := int64(len(lo.Items))
			start := int64(0)
			if len(args) > 1 && args[1].IsInt() {
				start = args[1].AsInt()
			}
			count := n - start
			if len(args) > 2 && args[2].IsInt() {
				count = args[2].AsInt()
			}
			// Clamp rather than raise: a window past the end fills what exists, which
			// is what a shallow copy-into semantics implies.
			if start < 0 {
				start = 0
			}
			if end := start + count; end > 0 && start < n {
				end = min(end, n)
				for i := start; i < end; i++ {
					lo.Items[i] = args[0]
				}
			}
			return list, nil
		})
	case "clone", "cloneMutable", "cloneImmutable", "copyMutable", "copyImmutable":
		// cloneMutable yields a mutable copy; the rest an immutable one. copyMutable
		// and copyImmutable are upstream's aliases for the two clone forms (obj.zig
		// declares them via .aliases), not separate operations.
		mut := name == "cloneMutable" || name == "copyMutable"
		return newDirect("list."+name, func(_ context.Context, _ []Value) (Value, error) {
			cp := make([]Value, len(lo.Items))
			copy(cp, lo.Items)
			return vm.listValue(cp, mut), nil
		})
	}
	return nil
}

// mapMethod returns the callable for the named built-in Map method, or nil if
// name is not a known map method. Callers must give a stored key of the same
// name priority over the builtin; see getMember.
func mapMethod(vm *VM, m Value, name string) *directObj {
	mp := vm.asMap(m)
	// In-place mutators require a mutable map (immutable by default).
	if name == "remove" && !mp.Mut {
		return newDirect("map.remove", func(context.Context, []Value) (Value, error) {
			return Null, errorImmutable("map")
		})
	}
	switch name {
	// "len" and "size" are the same count. The checker has always typed map.len as
	// Int (see inferMember's MapType case) while the VM only answered to "size", so
	// m.len() type-checked and then died at runtime with "null is not callable",
	// the worst shape of bug, since the checker actively vouched for it.
	case "len", "size":
		// Builtins otherwise win over stored keys (see the caller), but a map is also
		// how an object like buffer.Buffer is modelled, and such a type defines its
		// own len; Buffer's even takes an alignment argument. Yield to a stored entry
		// rather than shadowing it; "size" keeps the old unconditional behavior since
		// nothing stores that name.
		if name == "len" {
			if _, ok := mp.get("len"); ok {
				return nil
			}
		}
		return newDirect("map."+name, func(_ context.Context, _ []Value) (Value, error) {
			return IntValue(int64(len(mp.Keys))), nil
		})
	case "remove":
		// Upstream: "Removes `at` and returns its value, or null when the key is
		// absent." `at` is typed K, so it takes whatever the map is keyed by.
		return newDirect("map.remove", func(_ context.Context, args []Value) (Value, error) {
			if len(args) < 1 {
				return Null, fmt.Errorf("map.remove: requires a key argument")
			}
			if i := mp.indexOfVal(args[0]); i >= 0 {
				return mp.removeAt(i), nil
			}
			return Null, nil
		})
	case "keys":
		return newDirect("map.keys", func(_ context.Context, _ []Value) (Value, error) {
			out := make([]Value, len(mp.keyVals))
			copy(out, mp.keyVals)
			return vm.listValue(out, false), nil
		})
	case "values":
		return newDirect("map.values", func(_ context.Context, _ []Value) (Value, error) {
			out := make([]Value, len(mp.Vals))
			copy(out, mp.Vals)
			return vm.listValue(out, false), nil
		})
	case "forEach":
		return newDirect("map.forEach", func(ctx context.Context, args []Value) (Value, error) {
			if len(args) < 1 {
				return Null, fmt.Errorf("map.forEach: requires a callback function")
			}
			cb := newCallback(ctx, vm, args[0])
			vm.holdSpan(mp.keyVals)
			for i, k := range mp.keyVals {
				if _, err := cb.call(k, mp.Vals[i]); err != nil {
					return Null, err
				}
			}
			return Null, nil
		})
	case "map":
		// Upstream: "Returns a map made from applying the callback to each key-value
		// pair." The callback yields the new entry as a record with `key` and `value`
		// members, which an anonymous `.{ key = ..., value = ... }` literal builds, so
		// the result may arrive as a map or, when it resolved to a named object, as an
		// instance. Both are read through getMember.
		return newDirect("map.map", func(ctx context.Context, args []Value) (Value, error) {
			if len(args) < 1 {
				return Null, fmt.Errorf("map.map: requires a callback function")
			}
			cb := newCallback(ctx, vm, args[0])
			out := vm.mapValue(false)
			vm.hold(out)
			vm.holdSpan(mp.keyVals)
			for i, k := range mp.keyVals {
				entry, err := cb.call(k, mp.Vals[i])
				if err != nil {
					return Null, err
				}
				// PRESENCE, not err: getMember answers (Null, nil) for a member a map does
				// not hold, so testing err let a callback returning the wrong shape through
				// and collapsed every entry onto the stringified null key.
				newKey, _ := getMember(vm, entry, "key")
				newVal, _ := getMember(vm, entry, "value")
				if newKey.tag() == tagNull {
					return Null, fmt.Errorf("map.map: the callback must return a record with a `key` member, got %s", entry.buzzKind())
				}
				out.asMap().setVal(newKey, newVal)
			}
			return out, nil
		})
	case "filter":
		return newDirect("map.filter", func(ctx context.Context, args []Value) (Value, error) {
			if len(args) < 1 {
				return Null, fmt.Errorf("map.filter: requires a callback function")
			}
			cb := newCallback(ctx, vm, args[0])
			out := vm.mapValue(mp.Mut)
			vm.hold(out)
			vm.holdSpan(mp.keyVals)
			vm.holdSpan(mp.Vals)
			for i, k := range mp.keyVals {
				v, err := cb.call(k, mp.Vals[i])
				if err != nil {
					return Null, err
				}
				if v.Bool() {
					out.asMap().setVal(k, mp.Vals[i])
				}
			}
			return out, nil
		})
	case "reduce":
		return newDirect("map.reduce", func(ctx context.Context, args []Value) (Value, error) {
			if len(args) < 2 {
				return Null, fmt.Errorf("map.reduce: requires (callback, initial)")
			}
			cb := newCallback(ctx, vm, args[0])
			vm.holdSpan(mp.keyVals)
			acc := args[1]
			for i, k := range mp.keyVals {
				v, err := cb.call(k, mp.Vals[i], acc)
				if err != nil {
					return Null, err
				}
				acc = v
			}
			return acc, nil
		})
	case "hasKey":
		return newDirect("map.hasKey", func(_ context.Context, args []Value) (Value, error) {
			if len(args) < 1 {
				return Null, fmt.Errorf("map.hasKey: requires 1 argument")
			}
			_, ok := mp.getVal(args[0])
			return BoolValue(ok), nil
		})
	case "clone", "cloneMutable", "cloneImmutable", "copyMutable", "copyImmutable":
		// cloneMutable yields a mutable copy; the rest an immutable one. copyMutable
		// and copyImmutable are upstream's aliases for the two clone forms.
		mut := name == "cloneMutable" || name == "copyMutable"
		return newDirect("map."+name, func(_ context.Context, _ []Value) (Value, error) {
			nm := vm.mapValue(mut)
			for i, k := range mp.keyVals {
				nm.asMap().setVal(k, mp.Vals[i])
			}
			return nm, nil
		})
	case "diff":
		return newDirect("map.diff", func(_ context.Context, args []Value) (Value, error) {
			if len(args) < 1 || !args[0].IsMap() {
				return Null, fmt.Errorf("map.diff: requires a map argument")
			}
			other := args[0]
			out := vm.mapValue(mp.Mut)
			for i, k := range mp.keyVals {
				if _, ok := other.asMap().getVal(k); !ok {
					out.asMap().setVal(k, mp.Vals[i])
				}
			}
			return out, nil
		})
	case "intersect":
		return newDirect("map.intersect", func(_ context.Context, args []Value) (Value, error) {
			if len(args) < 1 || !args[0].IsMap() {
				return Null, fmt.Errorf("map.intersect: requires a map argument")
			}
			other := args[0]
			out := vm.mapValue(mp.Mut)
			for i, k := range mp.keyVals {
				if _, ok := other.asMap().getVal(k); ok {
					out.asMap().setVal(k, mp.Vals[i])
				}
			}
			return out, nil
		})
	case "sort":
		return newDirect("map.sort", func(ctx context.Context, args []Value) (Value, error) {
			if len(args) < 1 {
				return Null, fmt.Errorf("map.sort: requires a comparator callback")
			}
			// Reorders the receiver, so it needs the same mutability gate list.sort has.
			if !mp.Mut {
				return Null, errorImmutable("map")
			}
			cb := newCallback(ctx, vm, args[0])
			type pair struct {
				display string
				k       Value
				v       Value
			}
			pairs := make([]pair, len(mp.Keys))
			for i, k := range mp.keyVals {
				pairs[i] = pair{mp.Keys[i], k, mp.Vals[i]}
			}
			// The comparator can remove an entry the pairs still name.
			if vm.collects() {
				vm.holdSpan(slices.Clone(mp.keyVals))
				vm.holdSpan(slices.Clone(mp.Vals))
			}
			key := func(p pair) Value { return p.k }
			if err := sortStable(pairs, &cb, key); err != nil {
				return Null, err
			}
			// Upstream "sorts the map key order IN PLACE ... and returns the map", so its
			// tests discard the result and iterate the receiver. Building a fresh map left
			// the receiver in its original order. Keys/Vals/keyVals stay index-parallel and
			// the key->index hash is rebuilt, which is mapObj's invariant.
			for i, pr := range pairs {
				mp.Keys[i], mp.keyVals[i], mp.Vals[i] = pr.display, pr.k, pr.v
				if mp.M != nil {
					mp.M[pr.display] = int32(i)
				}
			}
			if mp.nums != nil {
				mp.indexScalars()
			}
			return m, nil
		})
	}
	return nil
}

// stringMethod returns the callable for the named built-in String method, or nil if
// name is not a known string method.
// enumCase returns the interned Value for one case of def. See enumDefObj.vals for
// why sharing is safe.
func (vm *VM) enumCase(def Value, i int) Value { return vm.enumCases(def)[i] }

// enumCases returns def's interned cases, building the table on first use. Each
// case is charged to def's owner (allocEnumVal), not vm's: def keeps the table, and
// a definition one session holds can be read from another, whose release would
// otherwise free cases def still hands out. vm is nil for a host read outside any VM.
func (vm *VM) enumCases(def Value) []Value {
	d := def.asEnumDef()
	if d.vals == nil {
		vals := make([]Value, len(d.Cases))
		for j := range d.Cases {
			vals[j] = vm.allocEnumVal(def, &enumValObj{
				Enum: d.Name,
				Case: d.Cases[j],
				Val:  d.Values[j],
			})
		}
		d.vals = vals
	}
	return d.vals
}

func stringMethod(vm *VM, s Value, name string) *directObj {
	sobj := vm.asString(s)
	str := sobj.V
	switch name {
	case "len":
		// BYTES, matching upstream (src/builtin/str.zig: `@intCast(str.string.len)`).
		// This counted runes, which measured every non-ASCII or binary string short:
		// a 16-byte MD5 digest reported 15, and did so silently. utf8Len is the
		// codepoint count, and upstream has both for exactly this reason.
		return newDirect("str.len", func(_ context.Context, _ []Value) (Value, error) {
			return IntValue(int64(len(str))), nil
		})
	case "upper":
		return newDirect("str.upper", func(_ context.Context, _ []Value) (Value, error) {
			return vm.newString(strings.ToUpper(str)), nil
		})
	case "lower":
		return newDirect("str.lower", func(_ context.Context, _ []Value) (Value, error) {
			return vm.newString(strings.ToLower(str)), nil
		})
	case "trim":
		return newDirect("str.trim", func(_ context.Context, _ []Value) (Value, error) {
			return vm.newString(strings.TrimSpace(str)), nil
		})
	case "byte":
		return newDirect("str.byte", func(_ context.Context, args []Value) (Value, error) {
			at := int64(0)
			if len(args) >= 1 && args[0].IsInt() {
				at = args[0].AsInt()
			}
			// A BYTE index, as upstream has it (`self.string[index]`). It walked runes
			// before, so a method named `byte` handed back a CODE POINT on any string
			// holding one: "héllo".byte(2) was 233 rather than the second byte of the
			// e-acute. That also made it O(len) per call on such a string, which is
			// quadratic for the byte-at-a-time scans this method exists for.
			if at < 0 || at >= int64(len(str)) {
				return Null, fmt.Errorf("str.byte: index %d out of range", at)
			}
			return IntValue(int64(str[at])), nil
		})
	case "indexOf":
		return newDirect("str.indexOf", func(_ context.Context, args []Value) (Value, error) {
			if len(args) < 1 || !args[0].IsString() {
				return Null, fmt.Errorf("str.indexOf: requires a str needle argument")
			}
			// Optional `from:` start position, in BYTES like every other index this
			// type exposes. Without it, resuming a scan means slicing the haystack and
			// searching the copy, which allocates the whole remainder on every step and
			// turns any scan-for-the-next-match loop into a quadratic one. That shape
			// is not exotic: it is what "find the next occurrence I have not already
			// rejected" looks like, and the docs site generator does it for 47 glossary
			// terms on every rendered page.
			//
			// This is an ADDITION to upstream's signature, not a change to it: a call
			// with one argument behaves exactly as before. See docs/reference/buzz.
			from := int64(0)
			if len(args) >= 2 && args[1].IsInt() {
				from = max(args[1].AsInt(), 0)
			}

			// BYTE offsets in and out, matching upstream (`std.mem.indexOf(u8, ...)`).
			if from >= int64(len(str)) {
				return Null, nil
			}
			idx := strings.Index(str[from:], args[0].AsString())
			if idx < 0 {
				return Null, nil
			}
			return IntValue(from + int64(idx)), nil
		})
	case "startsWith":
		return newDirect("str.startsWith", func(_ context.Context, args []Value) (Value, error) {
			if len(args) < 1 || !args[0].IsString() {
				return Null, fmt.Errorf("str.startsWith: requires a str argument")
			}
			return BoolValue(strings.HasPrefix(str, args[0].AsString())), nil
		})
	case "endsWith":
		return newDirect("str.endsWith", func(_ context.Context, args []Value) (Value, error) {
			if len(args) < 1 || !args[0].IsString() {
				return Null, fmt.Errorf("str.endsWith: requires a str argument")
			}
			return BoolValue(strings.HasSuffix(str, args[0].AsString())), nil
		})
	case "replace":
		return newDirect("str.replace", func(_ context.Context, args []Value) (Value, error) {
			if len(args) < 2 || !args[0].IsString() || !args[1].IsString() {
				return Null, fmt.Errorf("str.replace: requires (str needle, str with)")
			}
			// EVERY occurrence, matching upstream: src/builtin/str.zig's replace calls
			// Zig's std.mem.replaceOwned, which substitutes throughout. This substituted
			// only the first for a long time, and the damage was quiet rather than loud:
			// an escaper is the shape that hides it best. docs/lib/feed.buzz escapes HTML
			// as s.replace("&", "&amp;").replace("<", "&lt;"), which encoded the FIRST
			// ampersand of a document and left the rest raw; spells/github/actions
			// escapeData encoded the first newline of a workflow command and let the
			// runner end the command at the second. Nothing failed: the output was just
			// wrong. .github/actions/advice/version-floor.buzz still carries the
			// workaround it forced: .replace("\"", ...) written twice to strip two quotes,
			// now a harmless no-op on the second call.
			return vm.newString(strings.ReplaceAll(str, args[0].AsString(), args[1].AsString())), nil
		})
	case "split":
		return newDirect("str.split", func(_ context.Context, args []Value) (Value, error) {
			sep := ""
			if len(args) >= 1 && args[0].IsString() {
				sep = args[0].AsString()
			}
			var parts []string
			if sep == "" {
				parts = strings.Fields(str)
			} else {
				parts = strings.Split(str, sep)
			}
			out := make([]Value, len(parts))
			for i, p := range parts {
				out[i] = vm.newString(p)
			}
			return vm.listValue(out, false), nil
		})
	case "sub":
		return newDirect("str.sub", func(_ context.Context, args []Value) (Value, error) {
			if len(args) < 1 || !args[0].IsInt() {
				return Null, fmt.Errorf("str.sub: requires (int start, int? len)")
			}
			start := max(args[0].AsInt(), 0)
			// BYTE offsets, matching upstream (`self.string[start..limit]`). This used
			// to slice runes for a multibyte string, which disagreed with len() and
			// made `s.sub(s.len())` incoherent the moment a string held one non-ASCII
			// character. Dropping that branch also removes a whole-string []rune copy
			// per call.
			end := int64(len(str))
			if start >= end {
				return vm.newString(""), nil
			}
			if len(args) >= 2 && args[1].IsInt() {
				end = min(end, start+max(args[1].AsInt(), 0))
			}
			return vm.newString(str[start:end]), nil
		})
	case "repeat":
		return newDirect("str.repeat", func(_ context.Context, args []Value) (Value, error) {
			if len(args) < 1 || !args[0].IsInt() {
				return Null, fmt.Errorf("str.repeat: requires int n")
			}
			count := max(args[0].AsInt(), 0)
			if str == "" {
				count = 0
			}
			// Dividing the ceiling by the receiver length refuses an overflowing
			// product without computing it. count > 0 means str is not empty.
			if count > 0 && count > maxNativeBytes/int64(len(str)) {
				return Null, fmt.Errorf("str.repeat: %d copies of a %d-byte string would exceed the %d-byte limit on what one native builds", count, len(str), maxNativeBytes)
			}
			n, ok := GoInt(count)
			if !ok {
				return Null, fmt.Errorf("str.repeat: count %d does not fit this build's int", args[0].AsInt())
			}
			return vm.newString(strings.Repeat(str, n)), nil
		})
	case "encodeBase64":
		return newDirect("str.encodeBase64", func(_ context.Context, _ []Value) (Value, error) {
			return vm.newString(base64.StdEncoding.EncodeToString([]byte(str))), nil
		})
	case "decodeBase64":
		return newDirect("str.decodeBase64", func(_ context.Context, _ []Value) (Value, error) {
			b, err := base64.StdEncoding.DecodeString(str)
			if err != nil {
				return Null, fmt.Errorf("str.decodeBase64: %w", err)
			}
			return vm.newString(string(b)), nil
		})
	case "hex":
		return newDirect("str.hex", func(_ context.Context, _ []Value) (Value, error) {
			return vm.newString(hex.EncodeToString([]byte(str))), nil
		})
	case "bin":
		return newDirect("str.bin", func(_ context.Context, _ []Value) (Value, error) {
			b, err := hex.DecodeString(str)
			if err != nil {
				return Null, fmt.Errorf("str.bin: %w", err)
			}
			return vm.newString(string(b)), nil
		})
	case "utf8Len":
		return newDirect("str.utf8Len", func(_ context.Context, _ []Value) (Value, error) {
			return IntValue(int64(utf8.RuneCountInString(str))), nil
		})
	case "utf8Valid":
		return newDirect("str.utf8Valid", func(_ context.Context, _ []Value) (Value, error) {
			return BoolValue(utf8.ValidString(str)), nil
		})
	case "utf8Codepoints":
		return newDirect("str.utf8Codepoints", func(_ context.Context, _ []Value) (Value, error) {
			runes := []rune(str)
			out := make([]Value, 0, len(runes))
			for _, r := range runes {
				if unicode.IsGraphic(r) || r == '\n' || r == '\t' {
					out = append(out, vm.newString(string(r)))
				}
			}
			return vm.listValue(out, false), nil
		})
	}
	return nil
}

// fibMethod returns the callable for the named built-in Fiber method,
// or Null if name is not a known fiber method.
// rngMethod returns the callable for the named range method, or nil if name is
// not one. Mirrors listMethod/mapMethod.
//
// A range runs from Lo TOWARD Hi and stops before it, in either direction, which
// is what foreach does, so `10..0` yields 10 down to 1 and has length 10. low()
// and high() report the operands as written, not the smaller and larger of them.
func rngMethod(vm *VM, r Value, name string) *directObj {
	ro := vm.asRange(r)
	switch name {
	case "low":
		return newDirect("rng.low", func(context.Context, []Value) (Value, error) {
			return IntValue(ro.Lo), nil
		})
	case "high":
		return newDirect("rng.high", func(context.Context, []Value) (Value, error) {
			return IntValue(ro.Hi), nil
		})
	case "len":
		return newDirect("rng.len", func(context.Context, []Value) (Value, error) {
			return IntValue(rngLen(ro)), nil
		})
	case "invert":
		return newDirect("rng.invert", func(context.Context, []Value) (Value, error) {
			return alloc(vm, tagRange, &rangeObj{Lo: ro.Hi, Hi: ro.Lo}), nil
		})
	case "toList":
		return newDirect("rng.toList", func(context.Context, []Value) (Value, error) {
			// A negative length is rngLen overflowing on the widest ranges.
			if n := rngLen(ro); n < 0 || n > maxNativeItems {
				return Null, fmt.Errorf("rng.toList: a range of %d items would exceed the %d-item limit on what one native builds", n, int64(maxNativeItems))
			}
			items := make([]Value, 0, rngLen(ro))
			step := int64(1)
			if ro.Hi < ro.Lo {
				step = -1
			}
			for i := ro.Lo; i != ro.Hi; i += step {
				items = append(items, IntValue(i))
			}
			return vm.listValue(items, false), nil
		})
	case "contains":
		return newDirect("rng.contains", func(_ context.Context, args []Value) (Value, error) {
			if len(args) < 1 {
				return Null, fmt.Errorf("rng.contains: requires a value")
			}
			if !args[0].IsInt() {
				return BoolValue(false), nil
			}
			n := args[0].AsInt()
			if ro.Hi < ro.Lo {
				return BoolValue(n <= ro.Lo && n > ro.Hi), nil
			}
			return BoolValue(n >= ro.Lo && n < ro.Hi), nil
		})
	}
	return nil
}

// maxNativeBytes and maxNativeItems cap what one native builds from an int.
// A native cannot be cancelled mid-allocation. The ceilings are fixed: a
// per-session or magus.yaml setting is out of scope.
const (
	maxNativeBytes = 1 << 28
	maxNativeItems = 1 << 23
)

// rngLen is the number of values a range yields: the distance between its
// operands, in either direction.
func rngLen(ro *rangeObj) int64 {
	if ro.Hi < ro.Lo {
		return ro.Lo - ro.Hi
	}
	return ro.Hi - ro.Lo
}

func fibMethod(vm *VM, fib Value, name string) *directObj {
	fo := vm.asFib(fib)
	switch name {
	case "over":
		return newDirect("fib.over", func(_ context.Context, _ []Value) (Value, error) {
			return BoolValue(fo.status == fibDone), nil
		})
	case "cancel":
		return newDirect("fib.cancel", func(_ context.Context, _ []Value) (Value, error) {
			fo.status = fibDone
			return Null, nil
		})
	case "isMain":
		return newDirect("fib.isMain", func(_ context.Context, _ []Value) (Value, error) {
			return False, nil // host-side fiber objects are never the main fiber
		})
	}
	return nil
}

// sortStable sorts items by the Buzz comparator cb, stably, as upstream's
// insertion sort does. sort.Stable asks only Less, the one answer a Buzz
// comparator gives. The first comparator error ends the calls.
func sortStable[T any](items []T, cb *callback, key func(T) Value) error {
	var sortErr error
	sort.Stable(byLess[T]{items: items, less: func(a, b T) bool {
		if sortErr != nil {
			return false
		}
		v, err := cb.call(key(a), key(b))
		if err != nil {
			sortErr = err
			return false
		}
		return v.Bool()
	}})
	return sortErr
}

type byLess[T any] struct {
	items []T
	less  func(a, b T) bool
}

func (s byLess[T]) Len() int           { return len(s.items) }
func (s byLess[T]) Less(i, j int) bool { return s.less(s.items[i], s.items[j]) }
func (s byLess[T]) Swap(i, j int)      { s.items[i], s.items[j] = s.items[j], s.items[i] }

// callback runs the callbacks of one higher-order list or map builtin call.
// Each builtin call builds its own, so a callback that itself calls map runs
// the inner callbacks on a different VM.
type callback struct {
	ctx    context.Context
	caller *VM
	callee Value
	vm     *VM
	// slot is where the caller's scratch roots keep the last result, or -1.
	slot int
}

func newCallback(ctx context.Context, caller *VM, callee Value) callback {
	slot := -1
	if caller.collects() {
		slot = len(caller.scratch)
		caller.scratch = append(caller.scratch, Null)
	}
	return callback{ctx: ctx, caller: caller, callee: callee, slot: slot}
}

// keep roots v, the builtin's newest result, in place of the one before it.
func (c *callback) keep(v Value) {
	if c.slot >= 0 {
		c.caller.scratch[c.slot] = v
	}
}

// optimization: one VM runs every callback of a builtin call.
// measured: BenchmarkMapCallback (libs/gopherbuzz) -86% ns/op, -99.8% allocs.
// trade-off: the VM outlives one callback, so it must come back empty.
// assumes: a builtin stops at its first error; Exec returns frameless.
func (c *callback) call(args ...Value) (Value, error) {
	switch c.callee.tag() {
	case tagDirect:
		fn := c.caller.asDirect(c.callee).Fn
		result, err := fn(c.ctx, slices.Clone(args))
		if err != nil {
			return Null, err
		}
		c.caller.adopt(result)
		c.keep(result)
		return result, nil
	case tagFun:
		if c.vm == nil {
			c.vm = NewVM(c.ctx)
		}
		if err := c.vm.pushFrame(c.caller.asFun(c.callee), args); err != nil {
			return Null, err
		}
		result, err := c.vm.Exec()
		c.keep(result)
		return result, err
	default:
		kind := c.callee.buzzKind()
		return Null, fmt.Errorf("buzz: value of kind %q is not callable", kind)
	}
}

var opSymbols = [...]string{
	OpAdd:  "+",
	OpSub:  "-",
	OpMul:  "*",
	OpDiv:  "/",
	OpMod:  "%",
	OpBAnd: "&",
	OpBOr:  "|",
	OpBXor: "^",
	OpShl:  "<<",
	OpShr:  ">>",
	OpBNot: "~",
}

func opSymbol(op OpCode) string {
	if int(op) < len(opSymbols) && opSymbols[op] != "" {
		return opSymbols[op]
	}
	return "?"
}

// execCold runs the opcodes kept out of Exec's switch, the bitwise family and
// the typed integer opcodes, reached through its default arm. The comment on
// OpBAnd in op_code.go says why they have no case of their own.
//
//go:noinline
func (vm *VM) execCold(ins Instr) error {
	op := ins.Op
	switch op {
	case OpInt8, OpInt16, OpInt32, OpInt64, OpUint8, OpUint16, OpUint32, OpUint64:
		return vm.execSized(SizedKind(op-OpInt8)+KindInt8, SizedOp(ins.A))
	case OpRawConst, OpRawBox, OpRawBinLL, OpRawBinLC, OpRawCmpLL, OpRawCmpLC, OpRawConv:
		return vm.execRaw(ins)
	case OpSizedCheck:
		v := vm.stack[len(vm.stack)-1]
		if k := SizedKind(ins.A); v.sizedKind() != k {
			return fmt.Errorf("buzz: expected %s, got %s", k, v.buzzKind())
		}
		return nil
	case OpSizedIs:
		v := vm.pop()
		vm.push(BoolValue(v.sizedKind() == SizedKind(ins.A) || ins.B == 1 && v.tag() == tagNull))
		return nil
	case OpSizedConv:
		r, err := vm.sizedConvert(SizedKind(ins.A), ConvMode(ins.B), vm.pop())
		if err != nil {
			return err
		}
		vm.push(r)
		return nil
	case OpBNot:
		sp := len(vm.stack)
		v := vm.stack[sp-1]
		if k := v.sizedKind(); k != 0 {
			r, err := vm.sizedBinop(k, SizedNot, v, Null)
			if err != nil {
				return err
			}
			vm.stack[sp-1] = r
			return nil
		}
		if v.tag() != tagInt {
			return errorCannotBitwise(op, v)
		}
		vm.stack[sp-1] = IntValue(^int64(v.num()))
		return nil
	case OpBAnd, OpBOr, OpBXor, OpShl, OpShr:
		sp := len(vm.stack)
		right, left := vm.stack[sp-1], vm.stack[sp-2]
		if k := left.sizedKind(); k != 0 {
			r, err := vm.sizedBinop(k, sizedOpOf[op], left, right)
			if err != nil {
				return err
			}
			vm.replaceTop2(r)
			return nil
		}
		// No float promotion, unlike arith: upstream Buzz's bitwise operators are
		// declared over int alone, so a float operand is an error rather than a
		// value to truncate.
		if left.tag() != tagInt {
			return errorCannotBitwise(op, left)
		}
		if k, bits, ok := right.Sized(); ok && (op == OpShl || op == OpShr) {
			right = IntValue(sizedShiftCount(k, bits))
		}
		if right.tag() != tagInt {
			return errorCannotBitwise(op, right)
		}
		vm.replaceTop2(IntValue(bitwise(op, int64(left.num()), int64(right.num()))))
		return nil
	}
	return errorUnknownOpcode(op)
}

func bitwise(op OpCode, a, b int64) int64 {
	switch op {
	case OpBAnd:
		return a & b
	case OpBOr:
		return a | b
	case OpBXor:
		return a ^ b
	case OpShl:
		return shiftInt(a, b, true)
	default: // OpShr
		return shiftInt(a, b, false)
	}
}

// maxShift is upstream's largest shift count, the largest u5 (vm.zig OP_SHL).
const maxShift = 31

// shiftInt evaluates a shift by count, left when left is set, as upstream
// does. A negative count shifts the other way, where Go panics. A count past
// maxShift yields 0, even for a negative operand shifted right.
func shiftInt(a, count int64, left bool) int64 {
	if count < 0 {
		if count < -maxShift {
			return 0
		}
		count, left = -count, !left
	}
	if count > maxShift {
		return 0
	}
	if left {
		return a << uint(count)
	}
	return a >> uint(count)
}

// sizedShiftCount is a sized shift count as an int count. Any count past 63
// shifts every bit out, so clamping it changes no result.
func sizedShiftCount(k SizedKind, bits uint64) int64 {
	if !k.signed() || int64(bits) >= 0 {
		return int64(min(bits, 64))
	}
	return max(int64(bits), -64)
}

// sizedFits reports whether bits, read signed or unsigned as signed says,
// is a value of k: the conversion keeps the number.
func sizedFits(k SizedKind, signed bool, bits uint64) bool {
	return k.wrap(bits) == bits && (signed == k.signed() || int64(bits) >= 0)
}

// castError is a failed checked `as`. Exec raises it into Buzz as a throw a
// try/catch can catch, where any other VM error aborts the run.
type castError struct{ msg string }

func (e *castError) Error() string { return e.msg }

// errorSizedFit is a checked conversion's error for a value k cannot hold.
//
//go:noinline
func errorSizedFit(k SizedKind, v Value) error {
	return &castError{fmt.Sprintf("buzz: %s %s does not fit %s", v.buzzKind(), v.String(), k)}
}

// sizedConvert converts v to k as mode says. A checked conversion keeps the
// number or fails; a double truncates toward zero first. A wrapping one
// truncates an integer as Go does. An optional one only tests the type.
func (vm *VM) sizedConvert(k SizedKind, mode ConvMode, v Value) (Value, error) {
	if mode == ConvOptional {
		if v.sizedKind() == k {
			return v, nil
		}
		return Null, nil
	}
	signed, bits, isInt := true, uint64(0), false
	switch src, b, ok := v.Sized(); {
	case ok:
		signed, bits, isInt = src.signed(), b, true
	case v.tag() == tagInt:
		bits, isInt = uint64(int64(v.num())), true
	}
	if isInt {
		if mode == ConvWrap {
			return sizedValue(k, k.wrap(bits), vm.owner), nil
		}
		if !sizedFits(k, signed, bits) {
			return Null, errorSizedFit(k, v)
		}
		return sizedValue(k, bits, vm.owner), nil
	}
	if v.tag() != tagFloat || mode == ConvWrap {
		return Null, fmt.Errorf("buzz: cannot convert %s to %s", v.buzzKind(), k)
	}
	f := v.AsFloat()
	t := math.Trunc(f)
	width := 8 << (int(k-KindInt8) % 4)
	lo, hi := 0.0, math.Ldexp(1, width)
	if k.signed() {
		lo, hi = -math.Ldexp(1, width-1), math.Ldexp(1, width-1)
	}
	if math.IsNaN(f) || t < lo || t >= hi {
		return Null, &castError{fmt.Sprintf("buzz: %v does not fit %s", f, k)}
	}
	if k.signed() {
		return sizedValue(k, uint64(int64(t)), vm.owner), nil
	}
	return sizedValue(k, uint64(t), vm.owner), nil
}

// sizedToInt converts a sized integer to a Buzz int, refusing a value past
// the int's 48 bits.
func sizedToInt(v Value) (Value, error) {
	k, bits, _ := v.Sized()
	n := int64(bits)
	if (!k.signed() && bits >= 1<<47) || n < -(1<<47) || n >= 1<<47 {
		return Null, &castError{fmt.Sprintf("buzz: %s %s does not fit a 48-bit int", k, v.sizedString())}
	}
	return IntValue(n), nil
}

// sizedToDouble converts a sized integer to the nearest double.
func sizedToDouble(v Value) Value {
	k, bits, _ := v.Sized()
	if k.signed() {
		return FloatValue(float64(int64(bits)))
	}
	return FloatValue(float64(bits))
}

// sizedOpOf maps a generic arithmetic, comparison or bitwise opcode to its
// SizedOp, for an operand that arrives untyped.
var sizedOpOf = [...]SizedOp{
	OpAdd:          SizedAdd,
	OpSub:          SizedSub,
	OpMul:          SizedMul,
	OpDiv:          SizedDiv,
	OpMod:          SizedMod,
	OpLess:         SizedLess,
	OpLessEqual:    SizedLessEqual,
	OpGreater:      SizedGreater,
	OpGreaterEqual: SizedGreaterEqual,
	OpBAnd:         SizedAnd,
	OpBOr:          SizedOr,
	OpBXor:         SizedXor,
	OpShl:          SizedShl,
	OpShr:          SizedShr,
}

var sizedOpSymbols = [...]string{
	SizedAdd:          "+",
	SizedSub:          "-",
	SizedMul:          "*",
	SizedDiv:          "/",
	SizedMod:          "%",
	SizedNeg:          "-",
	SizedAnd:          "&",
	SizedOr:           "|",
	SizedXor:          "^",
	SizedShl:          "<<",
	SizedShr:          ">>",
	SizedNot:          "~",
	SizedEqual:        "==",
	SizedNotEqual:     "!=",
	SizedLess:         "<",
	SizedLessEqual:    "<=",
	SizedGreater:      ">",
	SizedGreaterEqual: ">=",
}

// execSized runs a typed integer opcode on the top of the stack.
func (vm *VM) execSized(k SizedKind, op SizedOp) error {
	if op < SizedAdd || op > SizedGreaterEqual {
		return errorUnknownOpcode(SizedOpCode(k))
	}
	sp := len(vm.stack)
	if op == SizedNeg || op == SizedNot {
		r, err := vm.sizedBinop(k, op, vm.stack[sp-1], Null)
		if err != nil {
			return err
		}
		vm.stack[sp-1] = r
		return nil
	}
	r, err := vm.sizedBinop(k, op, vm.stack[sp-2], vm.stack[sp-1])
	if err != nil {
		return err
	}
	vm.replaceTop2(r)
	return nil
}

// sizedBinop applies op to left and right, where left must be of type k. right
// must be of type k too, except as a shift count, which may be any integer,
// and for a unary op, which ignores it.
func (vm *VM) sizedBinop(k SizedKind, op SizedOp, left, right Value) (Value, error) {
	a, ok := sizedOperand(k, left)
	if !ok {
		return Null, errorSizedOperands(op, left, right)
	}
	var b uint64
	switch op {
	case SizedNeg, SizedNot:
	case SizedShl, SizedShr:
		n, err := shiftCount(right)
		if err != nil {
			return Null, err
		}
		b = n
	case SizedAdd, SizedSub, SizedMul, SizedDiv, SizedMod, SizedAnd, SizedOr, SizedXor,
		SizedEqual, SizedNotEqual, SizedLess, SizedLessEqual, SizedGreater, SizedGreaterEqual:
		if b, ok = sizedOperand(k, right); !ok {
			return Null, errorSizedOperands(op, left, right)
		}
	}
	return sizedApply(k, op, a, b, vm.owner)
}

// sizedOperand returns v's value as 64 bits when v is of type k.
func sizedOperand(k SizedKind, v Value) (uint64, bool) {
	t := v.tag()
	switch k {
	case KindInt64:
		if t != tagInt64 && t != tagBoxInt64 {
			return 0, false
		}
		return v.wideBits(), true
	case KindUint64:
		if t != tagUint64 && t != tagBoxUint64 {
			return 0, false
		}
		return v.wideBits(), true
	case KindInt8, KindInt16, KindInt32, KindUint8, KindUint16, KindUint32:
		if t != tagSmall || SizedKind(v.num()>>32) != k {
			return 0, false
		}
		return k.wrap(uint64(uint32(v.num()))), true
	}
	return 0, false
}

// shiftCount reads a shift count, an int or any sized integer. Go refuses a
// negative count, and so does a typed shift.
func shiftCount(v Value) (uint64, error) {
	if v.tag() == tagInt {
		if n := int64(v.num()); n >= 0 {
			return uint64(n), nil
		}
	} else if k, bits, ok := v.Sized(); ok {
		if !k.signed() || int64(bits) >= 0 {
			return bits, nil
		}
	} else {
		return 0, fmt.Errorf("buzz: shift count is %s, not an integer", v.buzzKind())
	}
	return 0, fmt.Errorf("buzz: negative shift count %s", v.String())
}

// sizedApply computes op over a and b, values of type k carried as 64 bits,
// and boxes a wide result under o.
func sizedApply(k SizedKind, op SizedOp, a, b uint64, o *Owner) (Value, error) {
	r, err := sizedRaw(k, op, a, b)
	if err != nil {
		return Null, err
	}
	if op >= SizedEqual {
		return BoolValue(r != 0), nil
	}
	return sizedValue(k, r, o), nil
}

// sizedRaw computes op over a and b, values of type k as 64 bits. It wraps an
// arithmetic result to k's width and gives a comparison as 1 or 0. A shift
// count in b is not negative.
func sizedRaw(k SizedKind, op SizedOp, a, b uint64) (uint64, error) {
	var r uint64
	switch op {
	case SizedAdd:
		r = a + b
	case SizedSub:
		r = a - b
	case SizedMul:
		r = a * b
	case SizedDiv, SizedMod:
		if b == 0 {
			if op == SizedDiv {
				return 0, fmt.Errorf("buzz: integer division by zero")
			}
			return 0, fmt.Errorf("buzz: integer modulo by zero")
		}
		r = sizedDivMod(k, op == SizedDiv, a, b)
	case SizedNeg:
		r = -a
	case SizedNot:
		r = ^a
	case SizedAnd:
		r = a & b
	case SizedOr:
		r = a | b
	case SizedXor:
		r = a ^ b
	case SizedShl:
		if b < 64 {
			r = a << b
		}
	case SizedShr:
		r = sizedShr(k, a, b)
	case SizedEqual:
		return boolBit(a == b), nil
	case SizedNotEqual:
		return boolBit(a != b), nil
	case SizedLess:
		return boolBit(sizedLess(k, a, b)), nil
	case SizedLessEqual:
		return boolBit(!sizedLess(k, b, a)), nil
	case SizedGreater:
		return boolBit(sizedLess(k, b, a)), nil
	case SizedGreaterEqual:
		return boolBit(!sizedLess(k, a, b)), nil
	}
	return k.wrap(r), nil
}

func boolBit(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

// rawLocals returns the top frame and its raw window, grown to cover every
// local its chunk declares. The window sits at the frame's stack base, so a
// callee's never overlaps its caller's.
func (vm *VM) rawLocals() (*frame, []uint64) {
	f := &vm.frames[len(vm.frames)-1]
	end := f.base + f.chunk.LocalCount
	if end > len(vm.raw) {
		vm.raw = append(vm.raw, make([]uint64, end-len(vm.raw))...)
	}
	return f, vm.raw[f.base:end]
}

// execRaw runs a raw local opcode. Each reads the raw window rather than the
// stack, so a value never takes a tag until OpRawBox gives it one.
func (vm *VM) execRaw(ins Instr) error {
	f, raw := vm.rawLocals()
	consts := f.chunk.Consts
	switch op := ins.Op; {
	case op == OpRawConst:
		_, raw[ins.A], _ = consts[ins.B].Sized()
		f.ip++
	case op == OpRawConv:
		bits, err := vm.rawConvert(convSpec(ins.C), raw, f.base, ins.B)
		if err != nil {
			return err
		}
		raw[ins.A] = bits
		f.ip += 2
	case op == OpRawBox:
		vm.push(sizedValue(SizedKind(ins.B), raw[ins.A], vm.owner))
	case op == OpRawBinLL || op == OpRawBinLC:
		spec := rawSpec(ins.B >> 16)
		b := rawRight(ins.Op == OpRawBinLL, raw, consts, ins.C)
		if op := spec.op(); (op == SizedShl || op == SizedShr) && spec.kind().signed() && int64(b) < 0 {
			return fmt.Errorf("buzz: negative shift count %d", int64(b))
		}
		r, err := sizedRaw(spec.kind(), spec.op(), raw[ins.B&0xFFFF], b)
		if err != nil {
			return err
		}
		raw[ins.A] = r
		f.ip += 3
	case op == OpRawCmpLL || op == OpRawCmpLC:
		spec := rawSpec(ins.C)
		b := rawRight(ins.Op == OpRawCmpLL, raw, consts, ins.B)
		target := int(f.chunk.Code[f.ip].A)
		f.ip += 3
		if r, _ := sizedRaw(spec.kind(), spec.op(), raw[ins.A], b); r == 0 {
			if target < f.ip {
				if err := vm.checkCancel(); err != nil {
					return err
				}
			}
			f.ip = target
		}
	}
	return nil
}

// rawConvert converts local n, raw when spec names its kind and tagged
// otherwise, to spec's kind.
func (vm *VM) rawConvert(spec convSpec, raw []uint64, base int, n int32) (uint64, error) {
	k := spec.kind()
	if src := spec.source(); src != 0 {
		bits := raw[n]
		if spec.mode() == ConvWrap {
			return k.wrap(bits), nil
		}
		if !sizedFits(k, src.signed(), bits) {
			return 0, errorSizedFit(k, sizedValue(src, bits, vm.owner))
		}
		return bits, nil
	}
	v, err := vm.sizedConvert(k, spec.mode(), vm.stack[base+int(n)])
	if err != nil {
		return 0, err
	}
	_, bits, _ := v.Sized()
	return bits, nil
}

// rawRight reads a fused raw op's right operand: raw slot n, or constant n.
func rawRight(slot bool, raw []uint64, consts []Value, n int32) uint64 {
	if slot {
		return raw[n]
	}
	_, bits, _ := consts[n].Sized()
	return bits
}

// rawWindow is a bytecode window PromoteRawLocals can fuse into one raw op. It
// is a sized constant stored to a local, a typed op stored to a local, or a
// typed comparison feeding OpJumpFalse.
type rawWindow struct {
	op      OpCode // OpRawConst, OpRawConv, OpRawBinLL, OpRawBinLC, OpRawCmpLL or OpRawCmpLC
	mode    ConvMode
	n       int // instructions the window spans
	at      int // the window's first instruction
	kind    SizedKind
	sop     SizedOp
	dst     int32 // the stored local, for OpRawConst and the bin forms
	left    int32 // the left operand local
	right   int32 // the right operand: a local, or a constant index
	target  int32 // the comparison's jump target
	operand []int32
}

// matchRawWindow reports the raw window starting at i, if one does. No branch
// may land inside a window, or fusing it would skip the operands a jump there
// expects to find evaluated.
func matchRawWindow(c *Chunk, targets map[int]bool, i int) (rawWindow, bool) {
	code := c.Code
	constKind := func(idx int32) SizedKind {
		if idx < 0 || int(idx) >= len(c.Consts) {
			return 0
		}
		return c.Consts[idx].sizedKind()
	}
	if i+1 < len(code) && code[i].Op == OpLoadConst && code[i+1].Op == OpSetLocal && !targets[i+1] {
		if k := constKind(code[i].A); k != 0 {
			return rawWindow{op: OpRawConst, n: 2, at: i, kind: k, dst: code[i+1].A, right: code[i].A}, true
		}
	}
	// A conversion stores its kind whatever it read. Its source need not be
	// raw, so a parameter enters the raw window through one.
	if i+2 < len(code) && code[i].Op == OpGetLocal && code[i+1].Op == OpSizedConv && code[i+2].Op == OpSetLocal &&
		!targets[i+1] && !targets[i+2] {
		k, mode := SizedKind(code[i+1].A), ConvMode(code[i+1].B)
		if k >= KindInt8 && k <= KindUint64 && (mode == ConvChecked || mode == ConvWrap) {
			return rawWindow{op: OpRawConv, n: 3, at: i, kind: k, mode: mode, dst: code[i+2].A, left: code[i].A}, true
		}
	}
	if i+3 >= len(code) || code[i].Op != OpGetLocal || targets[i+1] || targets[i+2] || targets[i+3] {
		return rawWindow{}, false
	}
	typed := code[i+2].Op
	if typed < OpInt8 || typed > OpUint64 {
		return rawWindow{}, false
	}
	w := rawWindow{n: 4, at: i, kind: SizedKind(typed-OpInt8) + KindInt8, sop: SizedOp(code[i+2].A), left: code[i].A, right: code[i+1].A}
	w.operand = []int32{w.left}
	byLocal := code[i+1].Op == OpGetLocal
	switch {
	case byLocal:
		w.operand = append(w.operand, w.right)
	case code[i+1].Op != OpLoadConst || constKind(w.right) != w.kind:
		return rawWindow{}, false
	}
	switch {
	case code[i+3].Op == OpSetLocal && w.sop >= SizedAdd && w.sop <= SizedShr && w.sop != SizedNeg:
		w.op, w.dst = OpRawBinLC, code[i+3].A
		if byLocal {
			w.op = OpRawBinLL
		}
	case code[i+3].Op == OpJumpFalse && w.sop >= SizedEqual && w.sop <= SizedGreaterEqual:
		w.op, w.target = OpRawCmpLC, code[i+3].A
		if byLocal {
			w.op = OpRawCmpLL
		}
	default:
		return rawWindow{}, false
	}
	return w, true
}

// PromoteRawLocals rewrites c and its nested chunks in place so each local
// provably of one sized type lives raw. Run it after FusePeephole, before the
// chunk is shared.
//
// Each store to such a local is a raw window over raw operands, and comes
// before any read. No parameter, capture, cell or generic fused op names it.
func PromoteRawLocals(c *Chunk) {
	for _, fc := range c.Funs {
		PromoteRawLocals(fc)
	}
	kinds := rawLocalKinds(c)
	if kinds == nil {
		return
	}
	targets := branchTargets(c.Code)
	code := c.Code
	for i := 0; i < len(code); i++ {
		if w, ok := matchRawWindow(c, targets, i); ok && rawWindowFuses(w, kinds) {
			code[i] = rawInstr(w, kinds)
			for j := 1; j < w.n; j++ {
				code[i+j] = Instr{Op: OpNop}
			}
			if w.op == OpRawCmpLL || w.op == OpRawCmpLC {
				code[i+1].A = w.target
			}
			i += w.n - 1
			continue
		}
		if s := code[i].A; code[i].Op == OpGetLocal && rawKind(kinds, s) != 0 {
			code[i] = Instr{Op: OpRawBox, A: s, B: int32(kinds[s])}
		}
	}
}

// rawWindowFuses reports whether w's locals all live raw as w's kind.
func rawWindowFuses(w rawWindow, kinds []SizedKind) bool {
	if w.op == OpRawConst || w.op == OpRawConv || w.op == OpRawBinLL || w.op == OpRawBinLC {
		if rawKind(kinds, w.dst) != w.kind {
			return false
		}
	}
	for _, s := range w.operand {
		if rawKind(kinds, s) != w.kind {
			return false
		}
	}
	return true
}

// rawKind is the kind local s lives raw as, or 0 for a tagged or unknown slot.
func rawKind(kinds []SizedKind, s int32) SizedKind {
	if s < 0 || int(s) >= len(kinds) {
		return 0
	}
	return kinds[s]
}

func rawInstr(w rawWindow, kinds []SizedKind) Instr {
	spec := newRawSpec(w.kind, w.sop)
	switch op := w.op; {
	case op == OpRawConst:
		return Instr{Op: OpRawConst, A: w.dst, B: w.right}
	case op == OpRawConv:
		return Instr{Op: OpRawConv, A: w.dst, B: w.left, C: int32(newConvSpec(w.kind, rawKind(kinds, w.left), w.mode))}
	case op == OpRawBinLL || op == OpRawBinLC:
		return Instr{Op: w.op, A: w.dst, B: w.left | int32(spec)<<16, C: w.right}
	}
	return Instr{Op: w.op, A: w.left, B: w.right, C: int32(spec)}
}

// rawLocalKinds returns the kind each local of c lives raw as, 0 for a local
// that stays tagged, or nil when none qualifies.
func rawLocalKinds(c *Chunk) []SizedKind {
	n := c.LocalCount
	code := c.Code
	if n == 0 || n >= 1<<16 || !slices.ContainsFunc(code, func(ins Instr) bool {
		return ins.Op >= OpInt8 && ins.Op <= OpUint64 || ins.Op == OpSizedConv
	}) {
		return nil
	}
	targets := branchTargets(code)
	kinds := make([]SizedKind, n)
	banned := make([]bool, n)
	inRange := func(s int32) bool { return s >= 0 && int(s) < n }
	ban := func(s int32) {
		if inRange(s) {
			banned[s] = true
		}
	}
	for s := range min(len(c.Params), n) {
		banned[s] = true
	}
	for _, fc := range c.Funs {
		for _, u := range fc.UpvalInfos {
			if u.IsLocal {
				ban(u.Index)
			}
		}
	}
	var stores []rawWindow
	storeEnds := map[int]bool{}
	for i, ins := range code {
		if w, ok := matchRawWindow(c, targets, i); ok {
			if w.op == OpRawConst || w.op == OpRawConv || w.op == OpRawBinLL || w.op == OpRawBinLC {
				stores = append(stores, w)
				storeEnds[w.at+w.n-1] = true
			}
		}
		switch op := ins.Op; {
		case op == OpSetLocal:
			if !storeEnds[i] {
				ban(ins.A)
			}
		case op == OpNewCell || op == OpGetLocalCell || op == OpSetLocalCell || op == OpCmpLC:
			ban(ins.A)
		case op == OpBinLL:
			ban(ins.A)
			ban(ins.B & 0xFFFF)
			ban(ins.C - 1)
		case op == OpBinLC:
			ban(ins.A)
			ban(ins.C - 1)
		case op >= OpRawConst && op <= OpRawConv:
			return nil // already promoted
		}
	}
	// firstStore is where each local is first stored. A read at or before it
	// would see a raw slot's stale bits where the stack slot holds null.
	firstStore := make([]int, n)
	for s := range firstStore {
		firstStore[s] = len(code)
	}
	for _, w := range stores {
		if !inRange(w.dst) {
			continue
		}
		firstStore[w.dst] = min(firstStore[w.dst], w.at+w.n-1)
		if kinds[w.dst] != 0 && kinds[w.dst] != w.kind {
			banned[w.dst] = true
		}
		kinds[w.dst] = w.kind
	}
	for i, ins := range code {
		if ins.Op == OpGetLocal && inRange(ins.A) && firstStore[ins.A] >= i {
			banned[ins.A] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for _, w := range stores {
			if !inRange(w.dst) || banned[w.dst] {
				continue
			}
			for _, o := range w.operand {
				if !inRange(o) || banned[o] || kinds[o] != w.kind {
					banned[w.dst], changed = true, true
					break
				}
			}
		}
	}
	promoted := false
	for s := range kinds {
		if banned[s] {
			kinds[s] = 0
		}
		promoted = promoted || kinds[s] != 0
	}
	if !promoted {
		return nil
	}
	return kinds
}

// sizedDivMod is Go's truncating `/` or `%`. b is not 0. The most negative
// value divided by -1 is itself, as in Go, and wrap narrows a small kind's.
func sizedDivMod(k SizedKind, div bool, a, b uint64) uint64 {
	if k.signed() {
		x, y := int64(a), int64(b)
		if div {
			return uint64(x / y)
		}
		return uint64(x % y)
	}
	if div {
		return a / b
	}
	return a % b
}

// sizedShr shifts right by count: arithmetically for a signed kind, whose
// value a carries sign-extended, and logically otherwise.
func sizedShr(k SizedKind, a, count uint64) uint64 {
	if k.signed() {
		return uint64(int64(a) >> min(count, 63))
	}
	if count >= 64 {
		return 0
	}
	return a >> count
}

func sizedLess(k SizedKind, a, b uint64) bool {
	if k.signed() {
		return int64(a) < int64(b)
	}
	return a < b
}

//go:noinline
func errorSizedOperands(op SizedOp, left, right Value) error {
	if op == SizedNeg || op == SizedNot {
		return fmt.Errorf("buzz: cannot apply %q to %s", sizedOpSymbols[op], left.buzzKind())
	}
	return fmt.Errorf("buzz: cannot apply %q to %s and %s", sizedOpSymbols[op], left.buzzKind(), right.buzzKind())
}

// slowNeg negates a sized integer, the only operand left once Exec's OpNeg has
// tried int and double.
//
//go:noinline
func (vm *VM) slowNeg(v Value) (Value, error) {
	k := v.sizedKind()
	if k == 0 {
		return Null, errorCannotNegate(v)
	}
	return vm.sizedBinop(k, SizedNeg, v, Null)
}

// Hot/cold split for Exec's arithmetic and comparison cases [A4].
// Each method is //go:noinline so fmt.Errorf, type switches, and string/float
// paths never appear in Exec's inlined code graph — keeping Exec's stack frame
// small and its I-cache footprint tight for the hot dispatch loop.
// The int fast paths remain inline in Exec; these cover everything else.

//go:noinline
func (vm *VM) slowAdd(left, right Value) (Value, error) { return arith(vm, OpAdd, left, right) }

//go:noinline
func (vm *VM) slowSub(left, right Value) (Value, error) { return arith(vm, OpSub, left, right) }

//go:noinline
func (vm *VM) slowMul(left, right Value) (Value, error) { return arith(vm, OpMul, left, right) }

//go:noinline
func (vm *VM) slowDiv(left, right Value) (Value, error) { return arith(vm, OpDiv, left, right) }

//go:noinline
func (vm *VM) slowMod(left, right Value) (Value, error) { return arith(vm, OpMod, left, right) }

//go:noinline
func (vm *VM) slowEqual(left, right Value) bool { return valuesEqual(left, right) }

//go:noinline
func (vm *VM) slowCompare(op OpCode, left, right Value) (Value, error) {
	return compare(vm, op, left, right)
}
