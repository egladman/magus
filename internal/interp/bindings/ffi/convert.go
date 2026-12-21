package ffi

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/types"
)

// --- arg decoders (0-indexed; a missing or wrong-typed arg yields the zero value) ---

// String reads arg n as a string, "" if absent or not a string.
func String(args []vm.Value, n int) string {
	if n >= len(args) {
		return ""
	}
	v := args[n]
	// A str-backed ENUM case crosses as the case's value. The compiler lowers both
	// `Enum.case` and an inferred `.case` to the enum member, so a host method
	// declaring an enum argument receives the enum value rather than a str, and
	// without this it read as "" and the host reported the argument as unset. That is
	// the failure mode vm.Value.EnumValue's own doc names: an enum decoding to nothing,
	// silently, which is the thing a typed enum was adopted to prevent.
	if inner, isEnum := v.EnumValue(); isEnum {
		v = inner
	}
	if v.IsString() {
		return v.AsString()
	}
	return ""
}

// Int reads arg n as an int (accepting int or float), def if absent. An int
// this build's Go int cannot hold, possible only on 32-bit, yields def as a
// wrong-typed argument does.
func Int(args []vm.Value, n, def int) int {
	if n >= len(args) {
		return def
	}
	switch v := args[n]; {
	case v.IsInt():
		if i, ok := vm.GoInt(v.AsInt()); ok {
			return i
		}
		return def
	case v.IsFloat():
		return int(v.AsFloat())
	default:
		return def
	}
}

// Float reads arg n as a float64, accepting both int and float Buzz values.
func Float(args []vm.Value, n int, def float64) float64 {
	if n >= len(args) {
		return def
	}
	switch v := args[n]; {
	case v.IsFloat():
		return v.AsFloat()
	case v.IsInt():
		return float64(v.AsInt())
	default:
		return def
	}
}

// Bool reads arg n as a bool, def if absent or not a bool.
func Bool(args []vm.Value, n int, def bool) bool {
	if n >= len(args) {
		return def
	}
	if v := args[n]; v.IsBool() {
		return v.AsBool()
	}
	return def
}

// StringSlice reads arg n as []string, nil if absent or not a list.
func StringSlice(args []vm.Value, n int) []string {
	if n >= len(args) {
		return nil
	}
	return stringSliceFromValue(args[n])
}

// stringSliceFromValue converts a Buzz list to []string, stringifying non-string
// items. Returns nil if v is not a list.
func stringSliceFromValue(v vm.Value) []string {
	if !v.IsList() {
		return nil
	}
	items := v.ListItems()
	out := make([]string, 0, len(items))
	for _, it := range items {
		if it.IsString() {
			out = append(out, it.AsString())
		} else {
			out = append(out, it.String())
		}
	}
	return out
}

// StringMap reads arg n as map[string]string, nil if absent or not a map.
func StringMap(args []vm.Value, n int) map[string]string {
	if n >= len(args) {
		return nil
	}
	v := args[n]
	if !v.IsMap() {
		return nil
	}
	out := map[string]string{}
	for _, k := range v.MapKeys() {
		mv, ok := v.MapGet(k)
		if !ok {
			continue
		}
		if mv.IsString() {
			out[k] = mv.AsString()
		} else {
			out[k] = mv.String()
		}
	}
	return out
}

// AnyMap reads arg n as map[string]any, nil if absent or neither a map nor an object
// instance. An object a script builds for an Object argument (PipeRecord{...}) arrives
// as its {field: value} map, as a map literal does. A cyclic or too deep value is an error.
func AnyMap(args []vm.Value, n int) (m map[string]any, err error) {
	if n >= len(args) {
		return m, err
	}
	v, err := valToAny(args[n])
	if err != nil {
		return m, err
	}
	m, _ = v.(map[string]any)
	return m, err
}

// Any reads arg n as a plain Go value, nil if absent. A cyclic or too deep value is an error.
func Any(args []vm.Value, n int) (v any, err error) {
	if n >= len(args) {
		return v, err
	}
	return valToAny(args[n])
}

// VariadicString collects args from index n onward as []string.
func VariadicString(args []vm.Value, n int) []string {
	if n >= len(args) {
		return nil
	}
	out := make([]string, 0, len(args)-n)
	for _, v := range args[n:] {
		if v.IsString() {
			out = append(out, v.AsString())
		} else {
			out = append(out, v.String())
		}
	}
	return out
}

// Fun returns arg n when it is a Buzz function value. A generated callback
// adapter wraps it as the Go func type its Impl takes.
func Fun(args []vm.Value, n int) (vm.Value, bool) {
	if n >= len(args) || !args[n].IsFun() {
		return vm.Null, false
	}
	return args[n], true
}

// ResultBool decodes a callback's result as the bool its Go type declares.
func ResultBool(v vm.Value) (bool, error) {
	if !v.IsBool() {
		return false, fmt.Errorf("the callback returned %s, want bool", v.Kind())
	}
	return v.AsBool(), nil
}

// EnumArgument maps a closed Buzz enum's ordinal to its Go value. The
// generator emits the table in the same order as the Buzz declaration.
func EnumArgument[T ~string](args []vm.Value, index int, typ string, values []T) (T, error) {
	if index >= 0 && index < len(args) {
		v := args[index]
		enum, _, ok := v.EnumCase()
		backing, _ := v.EnumValue()
		if ok && enum == typ && backing.IsInt() {
			ordinal := backing.AsInt()
			if ordinal >= 0 && ordinal < int64(len(values)) {
				return values[ordinal], nil
			}
		}
	}
	return "", fmt.Errorf("argument %d requires a case of %s", index+1, typ)
}

// ResultEnum decodes a callback's result as a case of enum typ, or its
// backing string, refusing any other value with the cases it accepts.
func ResultEnum(v vm.Value, typ string, cases []string) (string, error) {
	if backing, ok := v.EnumValue(); ok {
		v = backing
	}
	if v.IsString() && slices.Contains(cases, v.AsString()) {
		return v.AsString(), nil
	}
	return "", fmt.Errorf("the callback returned %s, want a %s: %s", v.String(), typ, strings.Join(cases, ", "))
}

// ResultAny is a callback's result as a plain Go value. A cyclic or too deep value is an error.
func ResultAny(v vm.Value) (any, error) {
	return valToAny(v)
}

func StringVal(s string) vm.Value { return vm.StringValue(s) }
func IntVal(i int) vm.Value       { return vm.IntValue(int64(i)) }
func BoolVal(b bool) vm.Value     { return vm.BoolValue(b) }
func FloatVal(f float64) vm.Value { return vm.FloatValue(f) }

// OptStringVal is a `str?` return: nil crosses as null.
func OptStringVal(s *string) vm.Value {
	if s == nil {
		return vm.Null
	}
	return vm.StringValue(*s)
}

// ByteSlice converts argument n to raw bytes, accepting either a str (taken as
// its bytes) or a list of ints.
//
// BOTH forms, because the two are how bytes reach a host method from either
// direction: a literal payload is written as a str, while anything a previous
// host call produced (an HMAC digest, a base64 decode) is a byte list, and an
// AWS SigV4 signing chain feeds one straight back as the key of the next.
func ByteSlice(args []vm.Value, n int) []byte {
	if n >= len(args) {
		return nil
	}
	v := args[n]
	if v.IsString() {
		return []byte(v.AsString())
	}
	if !v.IsList() {
		return nil
	}
	items := v.ListItems()
	out := make([]byte, 0, len(items))
	for _, it := range items {
		if it.IsInt() {
			out = append(out, byte(it.AsInt()))
		}
	}
	return out
}

// ByteSliceVal converts raw bytes to a Buzz list of ints.
//
// A list rather than a str: a Buzz string is rune-oriented, so a NUL or a 0xFF
// does not survive a round trip through one, and a digest that lost a byte would
// be wrong rather than obviously broken.
func ByteSliceVal(b []byte) vm.Value {
	items := make([]vm.Value, len(b))
	for i, x := range b {
		items[i] = vm.IntValue(int64(x))
	}
	return vm.ListValue(items)
}

// StringSliceSlice converts argument n to [][]string, skipping non-list rows.
func StringSliceSlice(args []vm.Value, n int) [][]string {
	if n >= len(args) {
		return nil
	}
	v := args[n]
	if !v.IsList() {
		return nil
	}
	rows := v.ListItems()
	out := make([][]string, 0, len(rows))
	for _, row := range rows {
		if !row.IsList() {
			continue
		}
		out = append(out, stringSliceFromValue(row))
	}
	return out
}

// StringSliceSliceVal converts [][]string to a Buzz list of lists.
func StringSliceSliceVal(rows [][]string) vm.Value {
	items := make([]vm.Value, len(rows))
	for i, row := range rows {
		items[i] = StringSliceVal(row)
	}
	return vm.ListValue(items)
}

// StringMapMap converts argument n to map[string]map[string]string, skipping
// entries whose value is not itself a map.
func StringMapMap(args []vm.Value, n int) map[string]map[string]string {
	if n >= len(args) {
		return nil
	}
	v := args[n]
	if !v.IsMap() {
		return nil
	}
	out := map[string]map[string]string{}
	for _, k := range v.MapKeys() {
		inner, ok := v.MapGet(k)
		if !ok || !inner.IsMap() {
			continue
		}
		section := map[string]string{}
		for _, ik := range inner.MapKeys() {
			iv, ok := inner.MapGet(ik)
			if !ok {
				continue
			}
			if iv.IsString() {
				section[ik] = iv.AsString()
			} else {
				section[ik] = iv.String()
			}
		}
		out[k] = section
	}
	return out
}

// StringMapMapVal converts map[string]map[string]string to a Buzz map of maps.
func StringMapMapVal(m map[string]map[string]string) vm.Value {
	out := vm.NewMap()
	for k, inner := range m {
		out.MapSet(k, StringMapVal(inner))
	}
	return out
}

// FloatSlice converts argument n to []float64, skipping non-numeric items.
//
// Buzz has ONE numeric list: an int list and a double list are the same value
// here, so both cross as float64 and a caller meaning integers rounds on the way
// out. A non-numeric item is skipped rather than becoming 0, because a silent
// zero would shift a mean or a median without anything reporting it.
func FloatSlice(args []vm.Value, n int) []float64 {
	if n >= len(args) {
		return nil
	}
	v := args[n]
	if !v.IsList() {
		return nil
	}
	items := v.ListItems()
	out := make([]float64, 0, len(items))
	for _, it := range items {
		switch {
		case it.IsInt():
			out = append(out, float64(it.AsInt()))
		case it.IsFloat():
			out = append(out, it.AsFloat())
		}
	}
	return out
}

// FloatSliceVal converts []float64 to a Buzz list.
func FloatSliceVal(f []float64) vm.Value {
	items := make([]vm.Value, len(f))
	for i, v := range f {
		items[i] = vm.FloatValue(v)
	}
	return vm.ListValue(items)
}

// StringSliceVal converts []string to a Buzz list.
func StringSliceVal(s []string) vm.Value {
	items := make([]vm.Value, len(s))
	for i, v := range s {
		items[i] = vm.StringValue(v)
	}
	return vm.ListValue(items)
}

// StringMapVal converts map[string]string to a Buzz map.
func StringMapVal(m map[string]string) vm.Value {
	out := vm.NewMap()
	for k, v := range m {
		out.MapSet(k, vm.StringValue(v))
	}
	return out
}

func anyMapVal(m map[string]any) vm.Value {
	out := vm.NewMap()
	for k, v := range m {
		out.MapSet(k, AnyVal(v))
	}
	return out
}

// AnyVal converts a Go value to a Buzz Value; unknown types become null.
func AnyVal(v any) vm.Value {
	switch x := v.(type) {
	case nil:
		return vm.Null
	case string:
		return vm.StringValue(x)
	case bool:
		return vm.BoolValue(x)
	case int:
		return vm.IntValue(int64(x))
	case int64:
		return vm.IntValue(x)
	case float64:
		return vm.FloatValue(x)
	case []string:
		return StringSliceVal(x)
	case []any:
		items := make([]vm.Value, len(x))
		for i, vv := range x {
			items[i] = AnyVal(vv)
		}
		return vm.ListValue(items)
	case map[string]any:
		return anyMapVal(x)
	// types.BuzzObject is a NAMED map[string]any, and a type switch matches on type
	// IDENTITY, not on underlying type, so without its own case it falls through to
	// the null below. That is not theoretical: it is what broke every NESTED boundary
	// value the moment the named type was introduced: a nested boundary map arrived in a
	// magusfile as null, and every field read off it read null too. The generated
	// encoders no longer produce one (they nest vm.Value directly), but AnyVal is also
	// the path for a hand-written BuzzObject and for an untyped AnyMap return.
	case types.BuzzObject:
		return anyMapVal(x)
	case map[string]string:
		return StringMapVal(x)
	// An interpolation's value is `any` and may hold a nested Template, which the
	// generated encoder hands here.
	case types.Template:
		return templateVal(x)
	}
	// A defined type over a basic kind, such as check.Status, misses every
	// case above. Reflection catches it, since naming each type would
	// silently read the next one as null.
	return namedBasicVal(v)
}

// templateVal encodes t with the members the generated Template encoder writes.
func templateVal(t types.Template) vm.Value {
	interpolations := make([]vm.Value, len(t.Interpolations))
	for i, in := range t.Interpolations {
		item := vm.NewMap()
		item.MapSet("value", AnyVal(in.Value))
		item.MapSet("expression", vm.StringValue(in.Expression))
		item.MapSet("conversion", vm.StringValue(in.Conversion))
		item.MapSet("encoding", vm.StringValue(in.Encoding))
		interpolations[i] = item
	}
	out := vm.NewMap()
	out.MapSet("strings", StringSliceVal(t.Strings))
	out.MapSet("interpolations", vm.ListValue(interpolations))
	out.MapSet("source", vm.StringValue(t.Source))
	return out
}

// namedBasicVal converts a defined type whose underlying kind is basic. Anything else
// stays null, which is the honest answer for a shape the boundary cannot represent.
func namedBasicVal(v any) vm.Value {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return vm.Null
	}
	switch rv.Kind() {
	case reflect.String:
		return vm.StringValue(rv.String())
	case reflect.Bool:
		return vm.BoolValue(rv.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return vm.IntValue(rv.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return vm.IntValue(int64(rv.Uint()))
	case reflect.Float32, reflect.Float64:
		return vm.FloatValue(rv.Float())
	}
	return vm.Null
}

// maxConvertDepth bounds how deep valToAny follows containers. Go cannot recover
// from a stack overflow, so a deep nest has to fail as an error.
const maxConvertDepth = 1000

// valToAny converts a Buzz Value to a plain Go value for host consumption.
func valToAny(v vm.Value) (any, error) {
	return convertAny(v, nil)
}

// convertAny is valToAny under path, the ancestors of v, each named by the address of its first element.
func convertAny(v vm.Value, path []*vm.Value) (converted any, convErr error) {
	// An enum case converts to its backing value, so a host sees "add".
	// This runs before the switch: no scalar predicate matches an enum case.
	if ev, ok := v.EnumValue(); ok {
		v = ev
	}
	switch {
	case v.IsBool():
		return v.AsBool(), nil
	case v.IsInt():
		return v.AsInt(), nil
	case v.IsFloat():
		return v.AsFloat(), nil
	case v.IsString():
		return v.AsString(), nil
	case v.IsList():
		items := v.ListItems()
		path, err := descend(path, firstElement(items))
		if err != nil {
			return nil, err
		}
		out := make([]any, len(items))
		for i, it := range items {
			if out[i], err = convertAny(it, path); err != nil {
				return nil, err
			}
		}
		return out, nil
	case v.IsMap():
		keys, vals := v.MapKeys(), v.MapValues()
		path, err := descend(path, firstElement(vals))
		if err != nil {
			return nil, err
		}
		out := make(map[string]any, len(keys))
		for i, k := range keys {
			if out[k], err = convertAny(vals[i], path); err != nil {
				return nil, err
			}
		}
		return out, nil
	case v.IsObject():
		// An object instance (e.g. a Run/Charm/PatchOp literal a spell builds)
		// marshals to its {field: value} map via MapView.
		mv, ok := v.MapView()
		if !ok {
			return converted, convErr
		}
		path, err := descend(path, firstElement(mv.MapValues()))
		if err != nil {
			return nil, err
		}
		out := map[string]any{}
		for _, k := range mv.MapKeys() {
			if val, ok := mv.MapGet(k); ok {
				if out[k], err = convertAny(val, path); err != nil {
					return nil, err
				}
			}
		}
		return out, nil
	}
	return converted, convErr
}

// firstElement is the address of items[0], nil when items is empty.
func firstElement(items []vm.Value) *vm.Value {
	if len(items) == 0 {
		return nil
	}
	return &items[0]
}

// descend adds the container named by id to path. An empty one (nil id) cannot cycle.
func descend(path []*vm.Value, id *vm.Value) ([]*vm.Value, error) {
	if id == nil {
		return path, nil
	}
	if slices.Contains(path, id) {
		return nil, errors.New("cannot convert a value that contains itself (cycle)")
	}
	if len(path) >= maxConvertDepth {
		return nil, fmt.Errorf("cannot convert a value nested more than %d levels deep", maxConvertDepth)
	}
	return append(path, id), nil
}

// ValueToAny converts a Buzz Value to a plain Go value, the inverse of [AnyVal].
func ValueToAny(v vm.Value) (any, error) { return valToAny(v) }

// BoundaryType pairs a runtime boundary type with the encoder generated for it, so a
// test can walk every value that crosses into Buzz. Encode takes any because the list is
// heterogeneous; the generated closure asserts the concrete type back, which is safe
// precisely because the same generator wrote both halves.
type BoundaryType struct {
	// Name is the BUZZ name, the registry key: `Commit`, `Projects`.
	Name string
	// Zero is the zero value, for a test to populate through reflection.
	Zero any
	// Encode is the generated encoder, bound to Zero's concrete type. A type with no
	// enum field below it ignores enums.
	Encode func(v any, enums EnumCases) vm.Value
}

// ObjectSlice marshals a list of boundary values through the encoder generated for the
// element type, the return form for list-of-object Impls like vcs.history.
//
// Written once here rather than generated per element type: the body is the same loop
// whatever T is, and the generator emitting one copy per type meant a list return added
// a function nobody would ever read.
func ObjectSlice[T any](values []T, encode func(T) vm.Value) vm.Value {
	items := make([]vm.Value, len(values))
	for i, v := range values {
		items[i] = encode(v)
	}
	return vm.ListValue(items)
}

// Error wraps an error on its way from a host method into the VM so a magusfile
// always catches the same SHAPE.
//
// gopherbuzz deliberately leaves a plain error as a string, because upstream Buzz does and
// its conformance fixtures pin that; enriching is the embedder's opt-in. This is magus
// taking it. Without it magus would have two error shapes (coded diagnostics
// arriving as maps, everything else as text), and an author would have to know which calls
// raise which before knowing whether e["code"] is safe to read. That is the kind of thing
// you memorise instead of learn.
//
// A diagnostic keeps its own fields (code, url); anything else gets message alone. Every
// generated trampoline routes its error through here, so the guarantee holds by
// construction rather than by remembering.
func Error(err error) error {
	if err == nil {
		return nil
	}
	var se vm.StructuredError
	if errors.As(err, &se) {
		return err // already carries its own fields
	}
	return hostError{err}
}

// ResultValue is the Buzz `result\Result` holding value.
func ResultValue(value vm.Value) vm.Value {
	out := vm.NewMap()
	out.MapSet("value", value)
	out.MapSet("error", vm.Null)
	return out
}

// ResultError is the Buzz `result\Result` whose error is err. A diagnostic keeps
// its code, url and hint; any other error gives its message alone.
func ResultError(err error) vm.Value {
	fields := map[string]string{}
	var se vm.StructuredError
	if errors.As(err, &se) {
		fields = se.BuzzError()
	}
	if fields["message"] == "" {
		fields["message"] = err.Error()
	}
	diagnostic := vm.NewMap()
	for _, key := range []string{"code", "message", "url", "hint"} {
		diagnostic.MapSet(key, vm.StringValue(fields[key]))
	}
	out := vm.NewMap()
	out.MapSet("value", vm.Null)
	out.MapSet("error", diagnostic)
	return out
}

// hostError gives a bare error the minimum structured shape: just a message.
type hostError struct{ err error }

func (e hostError) Error() string { return e.err.Error() }
func (e hostError) Unwrap() error { return e.err }
func (e hostError) BuzzError() map[string]string {
	return map[string]string{"message": e.err.Error()}
}
