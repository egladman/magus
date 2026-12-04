package main

//go:generate go run . boundarydecode -out ../../internal/interp/bindings/gen/decode/decode.go -list ../../internal/interp/bindings/gen/inbound_list_test.go -bindings-pkg bindgen -ops ../../internal/interp/bindings/gen/boundary_ops.go -op-vars ../../internal/interp/bindings/gen/providerops/providerops.go

import (
	"bytes"
	"context"
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/egladman/magus/internal/generate/emit"
	"github.com/egladman/magus/libs/clikit/command"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/gopherbuzz/buzzgen"
)

// boundaryDecodeCommand emits a strict Buzz-to-Go decoder per inbound type into
// internal/interp/bindings/gen/decode, plus the list of inbound types its round-trip
// test iterates and the provider op table. -ops and -op-vars, given together, also emit
// the ProviderOp type into bindgen and its values into package providerops.
//
// The decoders replace walking string keys by hand, where a wrong-typed scalar read as
// absent and decoded to a silent default. Generated from the same registry the mirror
// and the encoder read, a decoder cannot accept a field the mirror does not declare or
// miss one it does.
//
// The decode package imports only vm and the boundaryPackages, so internal/spell can import it.
func boundaryDecodeCommand() command.Command {
	var outPath, listPath, bindingsPkg, opsPath, opVarsPath string
	return command.Command{
		Name:  "boundarydecode",
		Short: "Generate the Buzz-to-Go decoder of each inbound type",
		Flags: []command.Flag{
			{Name: "out", Kind: command.String, Doc: "output Go file path for the decoders", Target: &outPath},
			{Name: "list", Kind: command.String, Doc: "output Go test file path for the inbound type list, in the bindings package", Target: &listPath},
			{Name: "bindings-pkg", Kind: command.String, Doc: "package clause of internal/interp/bindings/gen, whose encoders the list calls", Target: &bindingsPkg},
			{Name: "ops", Kind: command.String, Doc: "output Go file path for the ProviderOp type, in the bindings package", Target: &opsPath},
			{Name: "op-vars", Kind: command.String, Doc: "output Go file path for package providerops", Target: &opVarsPath},
		},
		Run: func(context.Context, command.Invocation) error {
			if outPath == "" || listPath == "" || bindingsPkg == "" || (opsPath == "") != (opVarsPath == "") {
				return exit.Usagef("usage: magus-utils boundarydecode -out <decode.go> -list <inbound_list_test.go> -bindings-pkg <package> [-ops <boundary_ops.go> -op-vars <providerops.go>]")
			}
			entries := inboundTypes()
			e := newDecodeEmitter(entries)
			for _, entry := range entries {
				if err := e.emitStruct(entry); err != nil {
					return fmt.Errorf("inbound type %s: %w", entry.Name, err)
				}
			}
			if err := emitProviderFuncs(e); err != nil {
				return err
			}
			src, err := e.file()
			if err != nil {
				return err
			}
			if err := emit.File(outPath, src); err != nil {
				return err
			}
			list, err := e.listFile(entries, bindingsPkg)
			if err != nil {
				return err
			}
			if err := emit.File(listPath, list); err != nil {
				return err
			}
			if opsPath == "" {
				return nil
			}
			opType, err := renderProviderOpType(bindingsPkg)
			if err != nil {
				return err
			}
			if err := emit.File(opsPath, opType); err != nil {
				return err
			}
			opVars, err := renderProviderOpVars(bindingsPkg)
			if err != nil {
				return err
			}
			// providerops is its own package, so a fresh checkout may not hold its directory yet.
			if err := os.MkdirAll(filepath.Dir(opVarsPath), 0o755); err != nil {
				return err
			}
			return emit.File(opVarsPath, opVars)
		},
	}
}

// decodeEmitter renders decoders the way buzzValueEmitter renders encoders: plain field
// reads, loops and vm accessors, with all the reflection spent at generate time.
type decodeEmitter struct {
	funcs   bytes.Buffer
	inbound map[reflect.Type]string
	enums   map[string]boundaryEnum
	// enumTypes keys the same enums by Go type: two types may share one Buzz name.
	enumTypes map[string]boundaryEnum
	pkgs      map[string]bool
}

func newDecodeEmitter(entries []boundaryType) *decodeEmitter {
	e := &decodeEmitter{inbound: map[reflect.Type]string{}, enums: map[string]boundaryEnum{}, enumTypes: map[string]boundaryEnum{}, pkgs: map[string]bool{}}
	for _, entry := range entries {
		e.inbound[entry.Type] = entry.Name
	}
	return e
}

func (e *decodeEmitter) qualify(t reflect.Type) string {
	e.pkgs[typePackage(t).alias] = true
	return qualifyType(t)
}

func (e *decodeEmitter) emitStruct(entry boundaryType) error {
	t := entry.Type
	goType := e.qualify(t)
	var body bytes.Buffer
	fmt.Fprintf(&body, "// Decode%s decodes a Buzz %s, an object instance or a map, into a %s.\n", typeIdent(t), entry.Name, goType)
	fmt.Fprintf(&body, "func Decode%s(v vm.Value) (%s, error) {\n", typeIdent(t), goType)
	fmt.Fprintf(&body, "\treturn decode%s(v, %q)\n}\n\n", typeIdent(t), buzzgen.LowerFirstWord(entry.Name))

	fmt.Fprintf(&body, "func decode%s(v vm.Value, path string) (%s, error) {\n", typeIdent(t), goType)
	fmt.Fprintf(&body, "\tvar out %s\n", goType)
	fmt.Fprintln(&body, "\tfields, ok := v.MapView()")
	fmt.Fprintln(&body, "\tif !ok {")
	fmt.Fprintf(&body, "\t\treturn out, mismatch(path, %q, v)\n", entry.Name)
	fmt.Fprintln(&body, "\t}")
	required := entry.Required
	declared := map[string]bool{}
	for _, bf := range emit.ObjectFields(t) {
		declared[buzzVMFieldName(bf.StructField)] = true
	}
	for _, key := range required {
		if !declared[key] {
			return fmt.Errorf(".buzzgen.yaml requires %q of %s, which it does not declare", key, entry.Name)
		}
		fmt.Fprintf(&body, "\thas%s := false\n", goCase(key))
	}
	fmt.Fprintln(&body, "\tfor _, key := range fields.MapKeys() {")
	fmt.Fprintln(&body, "\t\titem, _ := fields.MapGet(key)")
	fmt.Fprintln(&body, "\t\tswitch key {")
	for _, bf := range emit.ObjectFields(t) {
		f := bf.StructField
		key := buzzVMFieldName(f)
		fmt.Fprintf(&body, "\t\tcase %q:\n", key)
		if slices.Contains(required, key) {
			fmt.Fprintf(&body, "\t\t\thas%s = true\n", goCase(key))
		}
		if err := e.assign(&body, "item", fmt.Sprintf("path+%q", "."+key), "out."+bf.Selector, f.Name, f.Type, "\t\t\t"); err != nil {
			return fmt.Errorf("%s.%s: %w", t.Name(), f.Name, err)
		}
	}
	fmt.Fprintln(&body, "\t\tdefault:")
	fmt.Fprintf(&body, "\t\t\treturn out, unknownMember(path, %q, key)\n", entry.Name)
	fmt.Fprintln(&body, "\t\t}")
	fmt.Fprintln(&body, "\t}")
	for _, key := range required {
		fmt.Fprintf(&body, "\tif !has%s {\n\t\treturn out, missingMember(path, %q, %q)\n\t}\n", goCase(key), entry.Name, key)
	}
	fmt.Fprintln(&body, "\treturn out, nil")
	fmt.Fprintln(&body, "}")
	fmt.Fprintln(&body)
	e.funcs.Write(body.Bytes())
	return nil
}

// assign renders statements decoding the vm.Value expression src into the Go lvalue dst.
// path is a Go expression for the field path an error names, and name seeds the
// temporaries, which are named after the field path as buzzValueEmitter's are.
func (e *decodeEmitter) assign(w *bytes.Buffer, src, path, dst, name string, t reflect.Type, indent string) error {
	ret := func(expr string) {
		fmt.Fprintf(w, "%sif err != nil {\n%s\treturn out, err\n%s}\n", indent, indent, indent)
		fmt.Fprintf(w, "%s%s = %s\n", indent, dst, expr)
	}
	if t == reflect.TypeFor[time.Time]() {
		s, at := "s"+name, "at"+name
		fmt.Fprintf(w, "%s%s, err := decodeString(%s, %s)\n", indent, s, src, path)
		fmt.Fprintf(w, "%sif err != nil {\n%s\treturn out, err\n%s}\n", indent, indent, indent)
		fmt.Fprintf(w, "%sif %s != \"\" {\n", indent, s)
		fmt.Fprintf(w, "%s\t%s, err := time.Parse(time.RFC3339Nano, %s)\n", indent, at, s)
		fmt.Fprintf(w, "%s\tif err != nil {\n%s\t\treturn out, fmt.Errorf(\"%%s: %%w\", %s, err)\n%s\t}\n", indent, indent, path, indent)
		fmt.Fprintf(w, "%s\t%s = %s\n", indent, dst, at)
		fmt.Fprintf(w, "%s}\n", indent)
		e.pkgs["time"] = true
		return nil
	}
	if t == reflect.TypeFor[time.Duration]() {
		return fmt.Errorf("time.Duration has no decoder: the mirror declares it str and the encoder writes int")
	}
	if en, ok := buzzEnum(t); ok {
		e.noteEnum(t, en)
		s := "s" + name
		fmt.Fprintf(w, "%s%s, err := decodeEnum(%s, %s, %q, enum%sValues)\n", indent, s, src, path, en.Name, en.Name)
		ret(fmt.Sprintf("%s(%s)", e.qualify(t), s))
		return nil
	}
	switch t.Kind() {
	case reflect.Interface:
		if t != reflect.TypeFor[any]() {
			return fmt.Errorf("interface %s has no decoder: only any decodes, as opaque host JSON", t)
		}
		a := "a" + name
		fmt.Fprintf(w, "%s%s, err := decodeAny(%s, %s)\n", indent, a, src, path)
		ret(a)
	case reflect.String:
		s := "s" + name
		fmt.Fprintf(w, "%s%s, err := decodeString(%s, %s)\n", indent, s, src, path)
		if t != reflect.TypeFor[string]() {
			ret(fmt.Sprintf("%s(%s)", e.qualify(t), s))
		} else {
			ret(s)
		}
	case reflect.Bool:
		b := "b" + name
		fmt.Fprintf(w, "%s%s, err := decodeBool(%s, %s)\n", indent, b, src, path)
		ret(b)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n := "n" + name
		fmt.Fprintf(w, "%s%s, err := decodeInt(%s, %s)\n", indent, n, src, path)
		ret(e.convert(t, n))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n := "n" + name
		fmt.Fprintf(w, "%s%s, err := decodeUint(%s, %s)\n", indent, n, src, path)
		ret(e.convert(t, n))
	case reflect.Float32, reflect.Float64:
		n := "n" + name
		fmt.Fprintf(w, "%s%s, err := decodeFloat(%s, %s)\n", indent, n, src, path)
		ret(e.convert(t, n))
	case reflect.Struct:
		if _, ok := e.inbound[t]; !ok {
			return fmt.Errorf("%s (%s) is not inbound: no parameter or inbound boundaryRoots entry reaches it (cmd/magus-utils/boundary_types.go)", t, buzzName(t))
		}
		x := "x" + name
		fmt.Fprintf(w, "%s%s, err := decode%s(%s, %s)\n", indent, x, typeIdent(t), src, path)
		ret(x)
	case reflect.Pointer:
		x := "opt" + name
		fmt.Fprintf(w, "%sif !%s.IsNull() {\n", indent, src)
		fmt.Fprintf(w, "%s\tvar %s %s\n", indent, x, e.goType(t.Elem()))
		if err := e.assign(w, src, path, x, name, t.Elem(), indent+"\t"); err != nil {
			return err
		}
		fmt.Fprintf(w, "%s\t%s = &%s\n", indent, dst, x)
		fmt.Fprintf(w, "%s}\n", indent)
	case reflect.Slice:
		want, err := e.buzzType(t)
		if err != nil {
			return err
		}
		if t == reflect.TypeFor[[]string]() {
			strs := "strs" + name
			fmt.Fprintf(w, "%s%s, err := decodeStringList(%s, %s)\n", indent, strs, src, path)
			ret(strs)
			return nil
		}
		list, items, index, item := "list"+name, "items"+name, "index"+name, "item"+name
		fmt.Fprintf(w, "%s%s, err := decodeList(%s, %s, %q)\n", indent, list, src, path, want)
		fmt.Fprintf(w, "%sif err != nil {\n%s\treturn out, err\n%s}\n", indent, indent, indent)
		fmt.Fprintf(w, "%sif len(%s) > 0 {\n", indent, list)
		fmt.Fprintf(w, "%s\t%s := make(%s, len(%s))\n", indent, items, e.goType(t), list)
		fmt.Fprintf(w, "%s\tfor %s, %s := range %s {\n", indent, index, item, list)
		elemPath := fmt.Sprintf("fmt.Sprintf(\"%%s[%%d]\", %s, %s)", path, index)
		if err := e.assign(w, item, elemPath, fmt.Sprintf("%s[%s]", items, index), name+"Item", t.Elem(), indent+"\t\t"); err != nil {
			return err
		}
		fmt.Fprintf(w, "%s\t}\n", indent)
		fmt.Fprintf(w, "%s\t%s = %s\n", indent, dst, items)
		fmt.Fprintf(w, "%s}\n", indent)
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return fmt.Errorf("map key %s is not a string", t.Key())
		}
		want, err := e.buzzType(t)
		if err != nil {
			return err
		}
		entries, mapped, key, elem, value := "entries"+name, "mapped"+name, "key"+name, "elem"+name, "value"+name
		fmt.Fprintf(w, "%s%s, err := decodeMap(%s, %s, %q)\n", indent, entries, src, path, want)
		fmt.Fprintf(w, "%sif err != nil {\n%s\treturn out, err\n%s}\n", indent, indent, indent)
		fmt.Fprintf(w, "%sif keys := %s.MapKeys(); len(keys) > 0 {\n", indent, entries)
		fmt.Fprintf(w, "%s\t%s := make(%s, len(keys))\n", indent, mapped, e.goType(t))
		fmt.Fprintf(w, "%s\tfor _, %s := range keys {\n", indent, key)
		fmt.Fprintf(w, "%s\t\t%s, _ := %s.MapGet(%s)\n", indent, elem, entries, key)
		fmt.Fprintf(w, "%s\t\tvar %s %s\n", indent, value, e.goType(t.Elem()))
		elemPath := fmt.Sprintf("fmt.Sprintf(\"%%s[%%q]\", %s, %s)", path, key)
		if err := e.assign(w, elem, elemPath, value, name+"Value", t.Elem(), indent+"\t\t"); err != nil {
			return err
		}
		fmt.Fprintf(w, "%s\t\t%s[%s] = %s\n", indent, mapped, key, value)
		fmt.Fprintf(w, "%s\t}\n", indent)
		fmt.Fprintf(w, "%s\t%s = %s\n", indent, dst, mapped)
		fmt.Fprintf(w, "%s}\n", indent)
	default:
		return fmt.Errorf("unsupported field type %s", t)
	}
	return nil
}

// convert renders n as t, omitting the conversion when n already has t's type, which the
// unconvert linter would otherwise flag.
func (e *decodeEmitter) convert(t reflect.Type, n string) string {
	switch t {
	case reflect.TypeFor[int64](), reflect.TypeFor[uint64](), reflect.TypeFor[float64]():
		return n
	}
	return fmt.Sprintf("%s(%s)", e.goType(t), n)
}

// goType renders t as the generated file spells it.
func (e *decodeEmitter) goType(t reflect.Type) string {
	if t.Name() != "" {
		if t.PkgPath() == "" {
			return t.Name()
		}
		if t.PkgPath() == "time" {
			e.pkgs["time"] = true
			return "time." + t.Name()
		}
		return e.qualify(t)
	}
	switch t.Kind() {
	case reflect.Pointer:
		return "*" + e.goType(t.Elem())
	case reflect.Slice:
		return "[]" + e.goType(t.Elem())
	case reflect.Map:
		return fmt.Sprintf("map[%s]%s", e.goType(t.Key()), e.goType(t.Elem()))
	}
	return t.String()
}

// buzzType names t as the mirror declares it, for the "want" half of an error.
func (e *decodeEmitter) buzzType(t reflect.Type) (string, error) {
	name, _, err := buzzgen.FieldType(t, mirrorOptions())
	return name, err
}

func (e *decodeEmitter) file() ([]byte, error) {
	var b bytes.Buffer
	fmt.Fprintln(&b, "// Code generated by magus-utils boundarydecode. DO NOT EDIT.")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "// Package decode holds the strict Buzz-to-Go decoders for the boundary types Buzz")
	fmt.Fprintln(&b, "// hands to magus, one Decode<T>(vm.Value) (T, error) per type cmd/magus-utils lists in")
	fmt.Fprintln(&b, "// inboundTypes, and the spell contract's signature table.")
	fmt.Fprintln(&b, "//")
	fmt.Fprintln(&b, "// Strict means every mismatch is an error naming the field path")
	fmt.Fprintln(&b, "// (`language.comments.blockComments[1].close: want str, got int`): a wrong kind, a member")
	fmt.Fprintln(&b, "// the type does not declare, an enum string outside its cases. An absent member keeps")
	fmt.Fprintln(&b, "// its zero value, a null optional stays nil, and an empty list or map decodes to nil, so")
	fmt.Fprintln(&b, "// Decode(Object(v)) == v holds for every value, zero included.")
	fmt.Fprintln(&b, "//")
	fmt.Fprintln(&b, "// It imports only vm and the boundary type packages, so internal/spell can import it.")
	fmt.Fprintln(&b, "package decode")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "import (")
	fmt.Fprintln(&b, `	"fmt"`)
	if e.pkgs["time"] {
		fmt.Fprintln(&b, `	"time"`)
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, `	vm "github.com/egladman/magus/libs/gopherbuzz/vm"`)
	b.WriteString(importLines(e.pkgs))
	fmt.Fprintln(&b, ")")
	fmt.Fprintln(&b)
	b.Write(e.funcs.Bytes())

	names := make([]string, 0, len(e.enums))
	for name := range e.enums {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		fmt.Fprintf(&b, "var enum%sValues = []string{", name)
		for _, c := range e.enums[name].Cases {
			fmt.Fprintf(&b, "%q, ", c.Value)
		}
		fmt.Fprintln(&b, "}")
	}
	b.WriteString(decodeHelpers)

	out, err := format.Source(b.Bytes())
	if err != nil {
		return nil, gofmtError(err, b.String())
	}
	return out, nil
}

// gofmtError wraps a format.Source failure. The unformatted source goes to stderr
// rather than into the error, so the error stays one line and the offending text is
// still there to read.
func gofmtError(err error, source string) error {
	fmt.Fprintf(os.Stderr, "--- source ---\n%s\n", source)
	return fmt.Errorf("gofmt: %w", err)
}

// listFile renders the inbound type list the round-trip test iterates, each entry paired
// with its encoder and decoder, plus every enum's cases so the test can populate an enum
// field with a value the decoder accepts.
func (e *decodeEmitter) listFile(entries []boundaryType, bindingsPkg string) ([]byte, error) {
	var b bytes.Buffer
	fmt.Fprintln(&b, "// Code generated by magus-utils boundarydecode. DO NOT EDIT.")
	fmt.Fprintln(&b)
	// In the bindings package rather than decode: bindgen imports decode for typed host
	// arguments, so a decode test calling bindgen's encoders would be an import cycle.
	fmt.Fprintln(&b, "package "+bindingsPkg)
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "import (")
	fmt.Fprintln(&b, `	"reflect"`)
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, `	"github.com/egladman/magus/internal/interp/bindings/gen/decode"`)
	objects := newBuzzValueEmitter()
	if slices.ContainsFunc(entries, func(entry boundaryType) bool { return objects.reachesEnum(entry.Type) }) {
		fmt.Fprintln(&b, `	"github.com/egladman/magus/internal/interp/bindings/ffi"`)
	}
	fmt.Fprintln(&b, `	vm "github.com/egladman/magus/libs/gopherbuzz/vm"`)
	// Decoder-only scalar packages are not referenced by the type list.
	pkgs := map[string]bool{}
	for _, entry := range entries {
		pkgs[typePackage(entry.Type).alias] = true
	}
	for _, en := range e.enumTypes {
		pkgs[typePackage(en.Type).alias] = true
	}
	b.WriteString(importLines(pkgs))
	fmt.Fprintln(&b, ")")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "var inboundTypes = []inboundType{")
	for _, entry := range entries {
		t := entry.Type
		q := e.qualify(t)
		// A round trip is by-value data Go decodes back, so an enum field crosses as its
		// backing str.
		enums := ""
		if objects.reachesEnum(t) {
			enums = ", ffi.EnumBacking"
		}
		fmt.Fprintf(&b, "\t{Name: %q, Zero: %s{}, Encode: func(v any) vm.Value { return Object%s(v.(%s)%s) }, Decode: func(v vm.Value) (any, error) { return decode.Decode%s(v) }},\n",
			entry.key(), q, typeIdent(t), q, enums, typeIdent(t))
	}
	fmt.Fprintln(&b, "}")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "var enumCases = map[reflect.Type][]string{")
	names := make([]string, 0, len(e.enumTypes))
	for name := range e.enumTypes {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		en := e.enumTypes[name]
		fmt.Fprintf(&b, "\treflect.TypeFor[%s](): {", e.qualify(en.Type))
		for _, c := range en.Cases {
			fmt.Fprintf(&b, "%q, ", c.Value)
		}
		fmt.Fprintln(&b, "},")
	}
	fmt.Fprintln(&b, "}")

	out, err := format.Source(b.Bytes())
	if err != nil {
		return nil, gofmtError(err, b.String())
	}
	return out, nil
}

// decodeHelpers are the leaf readers every generated decoder calls. Each takes the path
// so the error it returns names the field.
const decodeHelpers = `
// mismatch names an object by its type, which says more than "object".
func mismatch(path, want string, got vm.Value) error {
	kind := got.Kind()
	if name := got.ObjectTypeName(); name != "" {
		kind = name
	}
	return fmt.Errorf("%s: want %s, got %s", path, want, kind)
}

func unknownMember(path, typ, key string) error {
	return fmt.Errorf("%s: %s has no member %q", path, typ, key)
}

func missingMember(path, typ, key string) error {
	return fmt.Errorf("%s: field %q is missing, and a %s requires it", path, key, typ)
}

func decodeString(v vm.Value, path string) (string, error) {
	if !v.IsString() {
		return "", mismatch(path, "str", v)
	}
	return v.AsString(), nil
}

// decodeEnum accepts an enum case or its backing string: a spell writes the case, and
// the encoder writes the string. An unset Go enum crosses as null or an empty
// backing string, so both decode to its zero value.
func decodeEnum(v vm.Value, path, typ string, cases []string) (string, error) {
    if v.IsNull() || (v.IsString() && v.AsString() == "") { return "", nil }
	if backing, ok := v.EnumValue(); ok {
		v = backing
	}
	if !v.IsString() {
		return "", mismatch(path, typ, v)
	}
	s := v.AsString()
	for _, c := range cases {
		if s == c {
			return s, nil
		}
	}
	return "", fmt.Errorf("%s: %q is not a %s case", path, s, typ)
}

func decodeBool(v vm.Value, path string) (bool, error) {
	if !v.IsBool() {
		return false, mismatch(path, "bool", v)
	}
	return v.AsBool(), nil
}

func decodeInt(v vm.Value, path string) (int64, error) {
	if !v.IsInt() {
		return 0, mismatch(path, "int", v)
	}
	return v.AsInt(), nil
}

func decodeUint(v vm.Value, path string) (uint64, error) {
	if !v.IsInt() {
		return 0, mismatch(path, "int", v)
	}
	n := v.AsInt()
	if n < 0 {
		return 0, fmt.Errorf("%s: want a non-negative int, got %d", path, n)
	}
	return uint64(n), nil
}

// decodeFloat widens an int, which Buzz writes for a whole-number double literal.
func decodeFloat(v vm.Value, path string) (float64, error) {
	switch {
	case v.IsFloat():
		return v.AsFloat(), nil
	case v.IsInt():
		return float64(v.AsInt()), nil
	}
	return 0, mismatch(path, "double", v)
}

// decodeStringList decodes a [str]; an empty list is nil, like every other generated list.
func decodeStringList(v vm.Value, path string) ([]string, error) {
	items, err := decodeList(v, path, "[str]")
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}
	out := make([]string, len(items))
	for i, item := range items {
		s, err := decodeString(item, fmt.Sprintf("%s[%d]", path, i))
		if err != nil {
			return nil, err
		}
		out[i] = s
	}
	return out, nil
}

func decodeList(v vm.Value, path, want string) ([]vm.Value, error) {
	if !v.IsList() {
		return nil, mismatch(path, want, v)
	}
	return v.ListItems(), nil
}

// decodeMap refuses an object instance: a {str: T} field takes a map, and an object's
// members are not entries.
func decodeMap(v vm.Value, path, want string) (vm.Value, error) {
	if !v.IsMap() {
		return vm.Null, mismatch(path, want, v)
	}
	return v, nil
}

// decodeAny reads an any field as the plain Go value JSON would give it: null, bool,
// int64, float64, string, []any or map[string]any, an enum case as its backing value and
// an object instance as its members. A function or any other value JSON cannot hold is an
// error, since the field is opaque host JSON.
func decodeAny(v vm.Value, path string) (any, error) {
	if backing, ok := v.EnumValue(); ok {
		v = backing
	}
	switch {
	case v.IsNull():
		return nil, nil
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
		out := make([]any, len(items))
		for i, item := range items {
			x, err := decodeAny(item, fmt.Sprintf("%s[%d]", path, i))
			if err != nil {
				return nil, err
			}
			out[i] = x
		}
		return out, nil
	}
	fields, ok := v.MapView()
	if !ok {
		return nil, mismatch(path, "any JSON value", v)
	}
	keys := fields.MapKeys()
	out := make(map[string]any, len(keys))
	for _, key := range keys {
		item, _ := fields.MapGet(key)
		x, err := decodeAny(item, fmt.Sprintf("%s[%q]", path, key))
		if err != nil {
			return nil, err
		}
		out[key] = x
	}
	return out, nil
}
`
