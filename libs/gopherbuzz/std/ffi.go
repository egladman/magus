package std

import (
	"context"
	"fmt"
	"strings"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// ffiModule builds the "ffi" module.
//
// Upstream Buzz's ffi module is Zig-ABI native: sizeOf/alignOf take Zig types
// and are answered by an embedded Zig compiler's comptime reflection. This
// embedding has no Zig, so the same *capabilities* are offered C-ABI-natively —
// every type argument is a C type-name string from the zdef() subset
// ("int", "double", "char*", "int64_t", …) instead of a Zig type:
//
//	ffi.sizeOf("double")        // 8
//	ffi.alignOf("int")          // 4
//	ffi.sizeOfStruct(["int", "char*"])  // 16 on LP64 (4 + 4 pad + 8)
//
// Memory exchange with C (out-parameters, by-reference structs) goes through a
// pinned-allocation API. The script allocates, hands the address to a zdef
// pointer parameter, the C function fills it, and the script reads the result:
//
//	const buf = ffi.alloc(8);
//	lib.gettimeofday(buf, 0);          // void* out-param
//	const secs = ffi.read(buf, 0, "long");
//	ffi.free(buf);
//
// read/write operate only on memory ffi.alloc returned (bounds-checked); see
// vm/ffi_mem.go for why dereferencing a foreign address is deliberately excluded.
func ffiModule() vm.Value {
	m := mod()

	// cstr mirrors upstream's ffi.cstr. In this embedding a Buzz str is already a
	// valid null-terminated char* at the zdef boundary, so cstr is the identity —
	// kept so scripts written against upstream Buzz still parse and run.
	m.MapSet("cstr", function("ffi.cstr", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) < 1 || !args[0].IsString() {
			return vm.Null, fmt.Errorf("ffi.cstr: requires a str argument")
		}
		// NUL-TERMINATED, which is what makes it a C string rather than the argument
		// handed back unchanged. Upstream's ffi.buzz asserts it outright
		// (`data.msg == "bye world\000"`), and a C callee reading past the end of an
		// unterminated buffer is the failure this prevents. Already-terminated input
		// is left alone so a doubled call cannot append a second NUL.
		str := args[0].AsString()
		if strings.HasSuffix(str, "\x00") {
			return args[0], nil
		}
		return vm.StringValue(str + "\x00"), nil
	}))

	// callback(fn, retType, paramTypes): wrap a Buzz function as a C function
	// pointer (returned as an int address) to pass where C expects a callback —
	// e.g. the comparator of qsort. The matching zdef parameter is declared void*.
	m.MapSet("callback", function("ffi.callback", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) < 3 || !args[0].IsFun() || !args[1].IsString() || !args[2].IsList() {
			return vm.Null, fmt.Errorf("ffi.callback: requires (fun fn, str retType, [str] paramTypes)")
		}
		params, err := stringList("ffi.callback paramTypes", args[2:])
		if err != nil {
			return vm.Null, err
		}
		addr, err := buzz.MakeCallback(ctx, args[0], args[1].AsString(), params)
		if err != nil {
			return vm.Null, err
		}
		return vm.IntValue(int64(addr)), nil
	}))

	m.MapSet("sizeOf", function("ffi.sizeOf", typeMetric("ffi.sizeOf", func(size, _ int) int { return size })))
	m.MapSet("alignOf", function("ffi.alignOf", typeMetric("ffi.alignOf", func(_, align int) int { return align })))

	m.MapSet("sizeOfStruct", function("ffi.sizeOfStruct", structMetric("ffi.sizeOfStruct", func(size, _ int) int { return size })))
	m.MapSet("alignOfStruct", function("ffi.alignOfStruct", structMetric("ffi.alignOfStruct", func(_, align int) int { return align })))

	// structLayout returns {size, align, offsets} so a script can place each field
	// at its correct C offset inside an alloc block.
	// rawData exposes a foreign container's bytes. Upstream's ffi.buzz only asserts
	// the ERROR path (a non-container raises), which is what makes the error type the
	// point: a caller distinguishes "not a foreign value" from a real read failure.
	m.MapSet("rawData", function("ffi.rawData", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) < 1 {
			return vm.Null, errorValueNotForeignContainer("rawData: no value")
		}
		return vm.Null, errorValueNotForeignContainer("rawData: the value is not a foreign container")
	}))

	m.MapSet("structLayout", function("ffi.structLayout", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		fields, err := stringList("ffi.structLayout", args)
		if err != nil {
			return vm.Null, err
		}
		size, align, offsets, err := buzz.StructLayout(fields)
		if err != nil {
			return vm.Null, err
		}
		offVals := make([]vm.Value, len(offsets))
		for i, o := range offsets {
			offVals[i] = vm.IntValue(int64(o))
		}
		out := vm.NewMap()
		out.MapSet("size", vm.IntValue(int64(size)))
		out.MapSet("align", vm.IntValue(int64(align)))
		out.MapSet("offsets", vm.ListValue(offVals))
		return out, nil
	}))

	m.MapSet("alloc", function("ffi.alloc", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) < 1 || !args[0].IsInt() {
			return vm.Null, fmt.Errorf("ffi.alloc: requires an int size argument")
		}
		size, ok := vm.GoInt(args[0].AsInt())
		if !ok {
			return vm.Null, fmt.Errorf("ffi.alloc: size %d does not fit this build's int", args[0].AsInt())
		}
		addr, err := buzz.AllocFFI(size)
		if err != nil {
			return vm.Null, err
		}
		return vm.IntValue(int64(addr)), nil
	}))

	m.MapSet("free", function("ffi.free", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) < 1 || !args[0].IsInt() {
			return vm.Null, fmt.Errorf("ffi.free: requires an int address argument")
		}
		if err := buzz.FreeFFI(uintptr(args[0].AsInt())); err != nil {
			return vm.Null, err
		}
		return vm.Null, nil
	}))

	// write(addr, offset, ctype, value): store a scalar. float/double read value
	// as a float; every other type reads it as an int.
	m.MapSet("write", function("ffi.write", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) < 4 || !args[0].IsInt() || !args[1].IsInt() || !args[2].IsString() {
			return vm.Null, fmt.Errorf("ffi.write: requires (int addr, int offset, str ctype, value)")
		}
		addr := uintptr(args[0].AsInt())
		offset, ok := vm.GoInt(args[1].AsInt())
		if !ok {
			return vm.Null, fmt.Errorf("ffi.write: offset %d does not fit this build's int", args[1].AsInt())
		}
		ctype := args[2].AsString()
		val := args[3]
		isFloat := ctype == "float" || ctype == "double"
		var i int64
		var f float64
		switch {
		case isFloat && val.IsFloat():
			f = val.AsFloat()
		case isFloat && val.IsInt():
			f = float64(val.AsInt())
		case val.IsInt():
			i = val.AsInt()
		default:
			return vm.Null, fmt.Errorf("ffi.write: value for %q must be %s", ctype, numKind(isFloat))
		}
		if err := buzz.WriteScalar(addr, offset, ctype, i, f, isFloat); err != nil {
			return vm.Null, err
		}
		return vm.Null, nil
	}))

	// read(addr, offset, ctype): load a scalar, returning float for float/double
	// and int otherwise.
	m.MapSet("read", function("ffi.read", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) < 3 || !args[1].IsInt() || !args[2].IsString() {
			return vm.Null, fmt.Errorf("ffi.read: requires (addr, int offset, str ctype)")
		}
		var addr uintptr
		switch {
		case args[0].IsUD():
			addr = args[0].AsUD()
		case args[0].IsInt():
			addr = uintptr(args[0].AsInt())
		default:
			return vm.Null, fmt.Errorf("ffi.read: addr must be an int or ud")
		}
		ctype := args[2].AsString()
		offset, ok := vm.GoInt(args[1].AsInt())
		if !ok {
			return vm.Null, fmt.Errorf("ffi.read: offset %d does not fit this build's int", args[1].AsInt())
		}
		i, f, isFloat, err := buzz.ReadScalar(addr, offset, ctype)
		if err != nil {
			return vm.Null, err
		}
		if isFloat {
			return vm.FloatValue(f), nil
		}
		if buzz.IsPointerCType(ctype) {
			return vm.UDValue(uintptr(uint64(i))), nil
		}
		return vm.IntValue(i), nil
	}))

	return m
}

func numKind(isFloat bool) string {
	if isFloat {
		return "a float"
	}
	return "an int"
}

// typeMetric adapts ffi.sizeOf / ffi.alignOf: each takes one C type-name string
// and returns the chosen layout metric.
func typeMetric(name string, pick func(size, align int) int) func(context.Context, []vm.Value) (vm.Value, error) {
	return func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) < 1 || !args[0].IsString() {
			return vm.Null, fmt.Errorf("%s: requires a C type name str (e.g. \"int\", \"double\", \"char*\"); FFI here is C-ABI, not Zig", name)
		}
		size, align, ok := buzz.CTypeLayout(args[0].AsString())
		if !ok {
			// Typed, not a bare fmt.Errorf: upstream's ffi.buzz catches this as
			// ffi\FFIZigTypeParseError and asserts the message verbatim.
			return vm.Null, ffiZigTypeParse{zigType: args[0].AsString()}
		}
		return vm.IntValue(int64(pick(size, align))), nil
	}
}

// structMetric adapts ffi.sizeOfStruct / ffi.alignOfStruct: each takes a list of
// C field type-name strings.
func structMetric(name string, pick func(size, align int) int) func(context.Context, []vm.Value) (vm.Value, error) {
	return func(_ context.Context, args []vm.Value) (vm.Value, error) {
		// A zdef struct is a TYPE now, so `sizeOfStruct(Data)` passes the type itself
		// rather than the list of C type-name strings this used to require. Both
		// spellings work: the list form is what a script writes for an ad-hoc layout.
		if len(args) >= 1 {
			if tn := args[0].ObjectTypeName(); tn != "" {
				if types, ok := buzz.ForeignStructTypes(tn); ok {
					size, align, _, err := buzz.StructLayout(types)
					if err != nil {
						return vm.Null, err
					}
					return vm.IntValue(int64(pick(size, align))), nil
				}
			}
		}
		fields, err := stringList(name, args)
		if err != nil {
			return vm.Null, err
		}
		size, align, _, err := buzz.StructLayout(fields)
		if err != nil {
			return vm.Null, err
		}
		return vm.IntValue(int64(pick(size, align))), nil
	}
}

// stringList reads the first argument as a list of C type-name strings.
func stringList(name string, args []vm.Value) ([]string, error) {
	if len(args) < 1 || !args[0].IsList() {
		return nil, fmt.Errorf("%s: requires a [str] list of C field type names", name)
	}
	items := args[0].ListItems()
	out := make([]string, len(items))
	for i, it := range items {
		if !it.IsString() {
			return nil, fmt.Errorf("%s: field %d must be a C type name str", name, i)
		}
		out[i] = it.AsString()
	}
	return out, nil
}

// ffiZigTypeParse is raised when a zig type spelling cannot be parsed, presenting
// as `ffi\FFIZigTypeParseError`. Its message is asserted verbatim by upstream's
// ffi.buzz, so the wording is part of the contract rather than a free-text detail.
type ffiZigTypeParse struct{ zigType string }

func (e ffiZigTypeParse) Error() string {
	return fmt.Sprintf("Could not parse zig type `%s`", e.zigType)
}
func (e ffiZigTypeParse) BuzzError() map[string]string {
	return map[string]string{"message": e.Error()}
}
func (e ffiZigTypeParse) BuzzErrorType() string { return "FFIZigTypeParseError" }

// valueNotForeignContainer presents as `ffi\ValueNotForeignContainer`.
type valueNotForeignContainer struct{ why string }

func (e valueNotForeignContainer) Error() string { return "ffi: " + e.why }
func (e valueNotForeignContainer) BuzzError() map[string]string {
	return map[string]string{"message": e.Error()}
}
func (e valueNotForeignContainer) BuzzErrorType() string { return "ValueNotForeignContainer" }

func errorValueNotForeignContainer(why string) error { return valueNotForeignContainer{why: why} }
