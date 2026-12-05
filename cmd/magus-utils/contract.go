package main

//go:generate go run . contract -src ../../internal/spell/contract.go -out ../../internal/interp/bindings/gen/decode/contract.go

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"reflect"
	"strconv"
	"strings"

	"github.com/egladman/magus/internal/generate/emit"
	"github.com/egladman/magus/libs/clikit/command"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/gopherbuzz/buzzgen"
	"github.com/egladman/magus/types"
)

// contractFunc is one field of internal/spell.Contract: the mgs_ function a spell exports
// and the Buzz return type the checker must see on it.
type contractFunc struct {
	Name    string
	Field   string
	Returns string
	// Params is the Buzz parameter list of a func-typed field, "" for a load-time function.
	Params   string
	Required bool
	Handler  bool
	// Fun marks a function whose answer is a Buzz fun of the field's func signature,
	// rendered into Returns. The decoder hands the fun back unread.
	Fun bool
	Doc string
	// Decoded is the Go type the generated decoder returns: the field's type, with a
	// handler field holding what each handler returned.
	Decoded reflect.Type
}

// contractCommand renders the spell contract's signature table into the decode package
// (-out) and its reference page (-docs), from the Contract struct in internal/spell.
//
// It PARSES that file rather than importing internal/spell: internal/spell imports the
// decode package this writes, so linking it here would let a stale decode file stop the
// generator that repairs it from building.
func contractCommand() command.Command {
	var srcPath, outPath, docsPath string
	return command.Command{
		Name:  "contract",
		Short: "Render the spell contract's signature table and reference page",
		Flags: []command.Flag{
			{Name: "src", Kind: command.String, Doc: "path to internal/spell/contract.go", Target: &srcPath},
			{Name: "out", Kind: command.String, Doc: "output Go file path for the signature table", Target: &outPath},
			{Name: "docs", Kind: command.String, Doc: "output Markdown path for the reference page", Target: &docsPath},
		},
		Run: func(context.Context, command.Invocation) error {
			if srcPath == "" || outPath == "" && docsPath == "" {
				return exit.Usagef("usage: magus-utils contract -src <contract.go> [-out <contract.go>] [-docs <page.md>]")
			}
			funcs, err := readContract(srcPath, "Contract")
			if err != nil {
				return err
			}
			if outPath != "" {
				harness, err := readContract(srcPath, "harnessContract")
				if err != nil {
					return err
				}
				src, err := renderContractTable(funcs, harness)
				if err != nil {
					return err
				}
				if err := emit.File(outPath, src); err != nil {
					return err
				}
			}
			if docsPath != "" {
				if err := emit.File(docsPath, renderContractDocs(funcs)); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// readContract parses the struct named structName out of path and resolves each field's
// Go type to the Buzz type its mgs_ function returns. A func-typed field is a function
// called with arguments: its parameters become Params and its one result the return.
func readContract(path, structName string) ([]contractFunc, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	imports := contractImports(file)
	st, err := contractStruct(file, structName)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	var out []contractFunc
	seen := map[string]bool{}
	for _, field := range st.Fields.List {
		pos := fset.Position(field.Pos())
		if len(field.Names) != 1 {
			return nil, fmt.Errorf("%s: Contract fields are declared one per line", pos)
		}
		fieldName := field.Names[0].Name
		if field.Tag == nil {
			return nil, fmt.Errorf("%s: Contract.%s has no mgs tag", pos, fieldName)
		}
		tag, _ := strconv.Unquote(field.Tag.Value)
		name, opts, _ := strings.Cut(reflect.StructTag(tag).Get("mgs"), ",")
		if !strings.HasPrefix(name, "mgs_") {
			return nil, fmt.Errorf("%s: Contract.%s: mgs tag %q does not name an mgs_ function", pos, fieldName, name)
		}
		if seen[name] {
			return nil, fmt.Errorf("%s: Contract.%s: %s is declared twice", pos, fieldName, name)
		}
		seen[name] = true
		fn := contractFunc{Name: name, Field: fieldName, Doc: strings.Join(strings.Fields(field.Doc.Text()), " ")}
		handler, err := mgsTagOptions(&fn, opts)
		if err != nil {
			return nil, fmt.Errorf("%s: Contract.%s: %w", pos, fieldName, err)
		}
		typeExpr := field.Type
		if ft, isFunc := typeExpr.(*ast.FuncType); isFunc || fn.Fun {
			var done bool
			if typeExpr, done, err = contractFuncField(&fn, ft, handler, imports); err != nil {
				return nil, fmt.Errorf("%s: %s.%s: %w", pos, structName, fieldName, err)
			}
			if done {
				out = append(out, fn)
				continue
			}
		}
		rt, err := contractFieldType(typeExpr, imports)
		if err != nil {
			return nil, fmt.Errorf("%s: Contract.%s: %w", pos, fieldName, err)
		}
		fn.Returns, err = contractReturn(rt, handler)
		if err != nil {
			return nil, fmt.Errorf("%s: Contract.%s: %w", pos, fieldName, err)
		}
		fn.Handler, fn.Decoded = handler, rt
		out = append(out, fn)
	}
	return out, nil
}

func contractStruct(file *ast.File, name string) (*ast.StructType, error) {
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok || ts.Name.Name != name {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				return nil, fmt.Errorf("type %s is not a struct", name)
			}
			return st, nil
		}
	}
	return nil, fmt.Errorf("no %s struct", name)
}

// contractFuncSignature renders a func field's parameters as the Buzz parameter list its
// export declares, and returns the expression of its one result. Parameter names are
// part of the declaration, so each must be named.
func contractFuncSignature(ft *ast.FuncType, imports map[string]string) (ast.Expr, string, error) {
	if ft.Results == nil || len(ft.Results.List) != 1 || len(ft.Results.List[0].Names) > 1 {
		return nil, "", fmt.Errorf("a func field returns exactly one value")
	}
	var params []string
	for _, p := range ft.Params.List {
		if len(p.Names) == 0 {
			return nil, "", fmt.Errorf("a func field names each parameter")
		}
		rt, err := contractFieldType(p.Type, imports)
		if err != nil {
			return nil, "", err
		}
		buzzType, _, err := buzzgen.FieldType(rt, mirrorOptions())
		if err != nil {
			return nil, "", err
		}
		for _, n := range p.Names {
			params = append(params, fmt.Sprintf("%s: %s", n.Name, buzzType))
		}
	}
	return ft.Results.List[0].Type, strings.Join(params, ", "), nil
}

// contractFieldType turns a field's type expression into the reflect.Type it names, so
// buzzgen can name it exactly as the mirrors do. A named type must be a registered
// boundary type or enum; the registry is what maps the Go name to the Buzz one.
func contractFieldType(expr ast.Expr, imports map[string]string) (reflect.Type, error) {
	switch x := expr.(type) {
	case *ast.Ident:
		switch x.Name {
		case "string":
			return reflect.TypeFor[string](), nil
		case "bool":
			return reflect.TypeFor[bool](), nil
		case "int":
			return reflect.TypeFor[int](), nil
		case "float64":
			return reflect.TypeFor[float64](), nil
		}
		return nil, fmt.Errorf("unsupported type %s", x.Name)
	case *ast.StarExpr:
		elem, err := contractFieldType(x.X, imports)
		if err != nil {
			return nil, err
		}
		return reflect.PointerTo(elem), nil
	case *ast.ArrayType:
		if x.Len != nil {
			return nil, fmt.Errorf("an array has no Buzz type, use a slice")
		}
		elem, err := contractFieldType(x.Elt, imports)
		if err != nil {
			return nil, err
		}
		return reflect.SliceOf(elem), nil
	case *ast.MapType:
		key, err := contractFieldType(x.Key, imports)
		if err != nil {
			return nil, err
		}
		val, err := contractFieldType(x.Value, imports)
		if err != nil {
			return nil, err
		}
		return reflect.MapOf(key, val), nil
	case *ast.SelectorExpr:
		pkg, ok := x.X.(*ast.Ident)
		if !ok {
			return nil, fmt.Errorf("unsupported type expression")
		}
		pkgPath := imports[pkg.Name]
		for _, entry := range boundaryTypes() {
			if entry.Type.PkgPath() == pkgPath && entry.Type.Name() == x.Sel.Name {
				return entry.Type, nil
			}
		}
		for _, en := range boundaryEnumList() {
			if en.Type != nil && en.Type.PkgPath() == pkgPath && en.Type.Name() == x.Sel.Name {
				return en.Type, nil
			}
		}
		return nil, fmt.Errorf("%s.%s does not cross into Buzz: add it to boundaryRoots (cmd/magus-utils/boundary_types.go)", pkg.Name, x.Sel.Name)
	}
	return nil, fmt.Errorf("unsupported type expression %T", expr)
}

// contractImports maps each import's name in file to its path.
func contractImports(file *ast.File) map[string]string {
	imports := map[string]string{}
	for _, imp := range file.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		name := p[strings.LastIndex(p, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		}
		imports[name] = p
	}
	return imports
}

// mgsTagOptions sets fn's options from an mgs tag's option list, and reports handler,
// which only a field that is not a func records.
func mgsTagOptions(fn *contractFunc, opts string) (handler bool, err error) {
	for _, opt := range strings.Split(opts, ",") {
		switch opt {
		case "":
		case "required":
			fn.Required = true
		case "handler":
			handler = true
		case "fun":
			fn.Fun = true
		default:
			return false, fmt.Errorf("unknown mgs tag option %q", opt)
		}
	}
	return handler, nil
}

// contractFuncField reads a func-typed field, ft, into fn and returns its result type.
// done reports a fun field, whose Returns is already its whole Buzz fun type.
func contractFuncField(fn *contractFunc, ft *ast.FuncType, handler bool, imports map[string]string) (ast.Expr, bool, error) {
	switch {
	case ft == nil:
		return nil, false, errors.New("a fun field has the func type of the fun it returns")
	case handler:
		return nil, false, errors.New("a func field cannot be a handler")
	}
	result, params, err := contractFuncSignature(ft, imports)
	if err != nil {
		return nil, false, err
	}
	if fn.Fun {
		fn.Returns, err = contractFunReturn(result, params, imports)
		return result, true, err
	}
	fn.Params = params
	return result, false, nil
}

// contractFunReturn names the Buzz fun type a fun field's function returns, from the
// field's parameters and the expression of its one result.
func contractFunReturn(result ast.Expr, params string, imports map[string]string) (string, error) {
	rt, err := contractFieldType(result, imports)
	if err != nil {
		return "", err
	}
	name, _, err := buzzgen.FieldType(rt, mirrorOptions())
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("fun (%s) > %s", params, name), nil
}

// contractReturn names the Buzz return type of the function a field answers for. A
// pointer is a function a spell may omit, so it returns the element type; a handler map
// holds functions from Target to the element type.
func contractReturn(rt reflect.Type, handler bool) (string, error) {
	if rt.Kind() == reflect.Pointer {
		rt = rt.Elem()
	}
	if !handler {
		name, _, err := buzzgen.FieldType(rt, mirrorOptions())
		return name, err
	}
	if rt.Kind() != reflect.Map || rt.Key().Kind() != reflect.String {
		return "", fmt.Errorf("a handler field is a map from op name to what the handler returns, not %s", rt)
	}
	elem, _, err := buzzgen.FieldType(rt.Elem(), mirrorOptions())
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("{str: fun(%s) %s}", buzzName(reflect.TypeFor[types.Target]()), elem), nil
}

func renderContractTable(funcs, harness []contractFunc) ([]byte, error) {
	e := newDecodeEmitter(inboundTypes())
	decoders, err := renderContractDecoders(e, funcs, harness)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	writeContractHeader(&b, e.pkgs)
	writeContractFuncTables(&b, funcs, harness)
	b.Write(decoders)
	out, err := format.Source(b.Bytes())
	if err != nil {
		return nil, gofmtError(err, b.String())
	}
	return out, nil
}

// renderContractDecoders writes one strict decoder per contract function. It runs before
// the header is written, because the packages the header imports are the ones e reached.
func renderContractDecoders(e *decodeEmitter, funcs, harness []contractFunc) ([]byte, error) {
	var decoders bytes.Buffer
	for _, table := range []struct {
		prefix string
		funcs  []contractFunc
	}{{"decodeContract", funcs}, {"decodeHarnessFunc", harness}} {
		for _, fn := range table.funcs {
			if fn.Fun {
				writeFunDecoder(&decoders, table.prefix, fn)
			} else if err := writeFieldDecoder(e, &decoders, table.prefix, fn); err != nil {
				return nil, err
			}
		}
	}
	if len(e.enums) > 0 {
		return nil, fmt.Errorf("a Contract field reaches an enum directly, which the contract decoders do not render")
	}
	return decoders.Bytes(), nil
}

// writeFieldDecoder writes the strict decoder of a field that is not a fun.
func writeFieldDecoder(e *decodeEmitter, b *bytes.Buffer, prefix string, fn contractFunc) error {
	fmt.Fprintf(b, "func %s%s(v vm.Value) (%s, error) {\n", prefix, fn.Field, e.goType(fn.Decoded))
	fmt.Fprintf(b, "\tvar out %s\n", e.goType(fn.Decoded))
	if err := e.assign(b, "v", strconv.Quote(fn.Name), "out", fn.Field, fn.Decoded, "\t"); err != nil {
		return fmt.Errorf("%s: %w", fn.Name, err)
	}
	fmt.Fprintln(b, "\treturn out, nil")
	fmt.Fprintln(b, "}")
	fmt.Fprintln(b)
	return nil
}

// writeFunDecoder writes the decoder of a fun field. It refuses a value that is not a
// fun. It returns the fun itself for the caller to locate, since a fun outlives no session.
func writeFunDecoder(b *bytes.Buffer, prefix string, fn contractFunc) {
	fmt.Fprintf(b, "func %s%s(v vm.Value) (vm.Value, error) {\n", prefix, fn.Field)
	fmt.Fprintln(b, "\tif !v.IsFun() {")
	fmt.Fprintf(b, "\t\treturn vm.Null, fmt.Errorf(\"%%s: want a fun, got %%s\", %q, v.Kind())\n", fn.Name)
	fmt.Fprintln(b, "\t}")
	fmt.Fprintln(b, "\treturn v, nil")
	fmt.Fprintln(b, "}")
	fmt.Fprintln(b)
}

func writeContractHeader(b *bytes.Buffer, pkgs map[string]bool) {
	fmt.Fprintln(b, "// Code generated by magus-utils contract. DO NOT EDIT.")
	fmt.Fprintln(b)
	fmt.Fprintln(b, "package decode")
	fmt.Fprintln(b)
	fmt.Fprintln(b, "import (")
	fmt.Fprintln(b, `	"fmt"`)
	fmt.Fprintln(b)
	fmt.Fprintln(b, `	vm "github.com/egladman/magus/libs/gopherbuzz/vm"`)
	if pkgs["spells"] {
		fmt.Fprintln(b, `	"github.com/egladman/magus/spells"`)
	}
	if pkgs["types"] {
		fmt.Fprintln(b, `	"github.com/egladman/magus/types"`)
	}
	fmt.Fprintln(b, ")")
	fmt.Fprintln(b)
	fmt.Fprint(b, contractFuncType)
}

// contractFuncType is the generated ContractFunc declaration.
const contractFuncType = `// ContractFunc is one load-time function of the spell contract, generated from a field
// of internal/spell.Contract.
type ContractFunc struct {
	// Name is the mgs_ function a spell exports.
	Name string
	// Field is the Contract field its value decodes into.
	Field string
	// Returns is the return annotation the function must declare, as Buzz source spells
	// it. A spell may space it differently.
	Returns string
	// Params is the parameter list the function must declare. A load-time function takes none.
	Params string
	// Required marks the function a module must export to be a spell at all.
	Required bool
	// Handler marks a {str: fun(Target) T} map: the caller invokes each handler once with a
	// null Target and passes Decode the map of what they returned.
	Handler bool
	// Fun marks a function that returns a Buzz fun of the signature Returns spells. Decode
	// hands back the fun itself, for the caller to locate.
	Fun bool
	// Decode reads the function's result strictly into the Go type of the Contract field,
	// naming the field path of any mismatch.
	Decode func(v vm.Value) (any, error)
}

`

// contractFuncRow and harnessFuncRow format one entry of ContractFuncs and HarnessFuncs.
const (
	contractFuncRow = "\t{Name: %q, Field: %q, Returns: %q, Required: %t, Handler: %t, Fun: %t, Decode: func(v vm.Value) (any, error) { return decodeContract%s(v) }},\n"
	harnessFuncRow  = "\t{Name: %q, Field: %q, Returns: %q, Params: %q, Required: %t, Decode: func(v vm.Value) (any, error) { return decodeHarnessFunc%s(v) }},\n"
)

func writeContractFuncTables(b *bytes.Buffer, funcs, harness []contractFunc) {
	fmt.Fprintln(b, "// ContractFuncs is every load-time function of the spell contract, in the order")
	fmt.Fprintln(b, "// internal/spell.Contract declares them.")
	fmt.Fprintln(b, "var ContractFuncs = []ContractFunc{")
	for _, fn := range funcs {
		fmt.Fprintf(b, contractFuncRow, fn.Name, fn.Field, fn.Returns, fn.Required, fn.Handler, fn.Fun, fn.Field)
	}
	fmt.Fprintln(b, "}")
	fmt.Fprintln(b)
	fmt.Fprintln(b, "// HarnessFuncs is every function of the harness contract, in the order")
	fmt.Fprintln(b, "// internal/spell's harnessContract declares them. Required marks each function a harness must export.")
	fmt.Fprintln(b, "var HarnessFuncs = []ContractFunc{")
	for _, fn := range harness {
		fmt.Fprintf(b, harnessFuncRow, fn.Name, fn.Field, fn.Returns, fn.Params, fn.Required, fn.Field)
	}
	fmt.Fprintln(b, "}")
	fmt.Fprintln(b)
}

func renderContractDocs(funcs []contractFunc) []byte {
	var b bytes.Buffer
	fmt.Fprintln(&b, "---")
	fmt.Fprintln(&b, "title: Spell contract")
	fmt.Fprintln(&b, "generated_from: internal/spell/contract.go")
	fmt.Fprintln(&b, "description: Every mgs_ function a spell may export, with the return type magus checks it against. Generated from the spell contract.")
	fmt.Fprintln(&b, "tags: [spells, contract, mgs_, reference, MGS1051]")
	fmt.Fprintln(&b, "---")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "# Spell contract")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "A spell answers magus through exported `mgs_` functions. magus calls each one once, with no arguments, when it loads the spell, before any target runs. Each function must declare exactly the return type below; a different one, `> any`, or an `mgs_` name this page does not list is [MGS1051](codes/magusfile/MGS1051.md).")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "Only `mgs_getName` is required. Leaving any other function out declares nothing for it.")
	for _, fn := range funcs {
		fmt.Fprintln(&b)
		fmt.Fprintf(&b, "## %s\n", fn.Name)
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, "```buzz")
		fmt.Fprintf(&b, "export fun %s() > %s\n", fn.Name, fn.Returns)
		fmt.Fprintln(&b, "```")
		fmt.Fprintln(&b)
		if fn.Required {
			fmt.Fprint(&b, "Required. ")
		}
		fmt.Fprintln(&b, fn.Doc)
	}
	return b.Bytes()
}
