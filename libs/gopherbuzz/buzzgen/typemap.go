package buzzgen

import (
	"bytes"
	"fmt"
	"go/types"
	"reflect"
	"slices"
	"strings"
)

// BuzzType is a Go type as Buzz spells it.
type BuzzType struct {
	// Name is the type as written in a declaration: str, mut [Item], mut Item?.
	Name string
	// Zero is the expression Go's zero value lowers to. Empty when the type
	// has none, such as an enum with no case for "".
	Zero string
	// Mutable marks a mut type. Buzz gives a field or parameter of one no
	// default, since a default would be created once and shared.
	Mutable bool
	// Nullable marks a type whose values may be null.
	Nullable bool
	// Object marks a struct or a pointer to one.
	Object bool
	// Import is the module that declares Name, empty when none does.
	Import string
}

// TypeOptions configure how LowerType spells a go/types type.
type TypeOptions struct {
	// From is the package the text is written into. A type declared in
	// another package is spelled through Qualify.
	From *types.Package
	// Qualify returns the import alias a module names pkg by. Nil spells
	// every type by its bare name.
	Qualify func(pkg *types.Package) string
	// Mapped answers for a type a Registry maps, ahead of every other rule.
	Mapped func(*types.TypeName) (BuzzType, bool)
	// Enum reports the enum a named string type renders as.
	Enum func(*types.Named) (Enum, bool)
	// Refused reports why a declared type was not rendered, so a use of it
	// is refused as well. Nil refuses none.
	Refused func(*types.TypeName) error
	// Unexported mirrors unexported struct fields too. Lowered code reads
	// them; a mirror of data crossing to Buzz does not.
	Unexported bool
}

func (o TypeOptions) qualified(obj *types.TypeName, name string) string {
	if obj.Pkg() == nil || o.From == nil || obj.Pkg() == o.From || o.Qualify == nil {
		return name
	}
	return o.Qualify(obj.Pkg()) + `\` + name
}

// LowerType maps a go/types type to its Buzz type. It is FieldType for what
// Load returns: a named struct mirrors as its object, a named string type
// with constants as its enum, a named scalar or an alias as the type under
// it. Buzz has no named scalar, so money.Cents is spelled int and the name
// survives only in the Go declaration.
//
// Every object is mutable, because Go may take the address of any struct
// value; a pointer to one is the same object made nullable.
func LowerType(t types.Type, o TypeOptions) (BuzzType, error) {
	switch t := types.Unalias(t).(type) {
	case *types.Basic:
		return basicType(t)
	case *types.Named:
		return namedType(t, o)
	case *types.Pointer:
		elem, err := LowerType(t.Elem(), o)
		if err != nil {
			return BuzzType{}, err
		}
		if !elem.Object {
			return BuzzType{}, refusef(gapAddressOf, "pointer to %s: Buzz has no pointer, and only an object is shared by reference", t.Elem())
		}
		return BuzzType{Name: elem.Name + "?", Zero: "null", Mutable: true, Nullable: true, Object: true}, nil
	case *types.Slice:
		return listType(t.Elem(), o)
	case *types.Array:
		return listType(t.Elem(), o)
	case *types.Map:
		return mapType(t, o)
	case *types.Signature:
		return funcType(t, o)
	case *types.Interface:
		if t.Empty() {
			return BuzzType{Name: "any?", Zero: "null", Nullable: true}, nil
		}
		return BuzzType{}, refusef(gapInterfaceType, "interface %s: gopherbuzz's is and as? never match a protocol, so a call through one has nothing to dispatch on", t)
	case *types.Chan:
		return BuzzType{}, refusef(gapChannel, "channel %s: Buzz has no channel", t)
	case *types.TypeParam:
		return BuzzType{}, refusef(gapGeneric, "type parameter %s", t)
	case *types.Struct:
		return BuzzType{}, refusef(gapSignature, "anonymous struct %s: Buzz has no structural object type", t)
	}
	return BuzzType{}, refusef(gapSignature, "unsupported Go type %s", t)
}

func basicType(t *types.Basic) (BuzzType, error) {
	info := t.Info()
	switch {
	case info&types.IsString != 0:
		return BuzzType{Name: "str", Zero: `""`}, nil
	case info&types.IsBoolean != 0:
		return BuzzType{Name: "bool", Zero: "false"}, nil
	case info&types.IsInteger != 0:
		return BuzzType{Name: "int", Zero: "0"}, nil
	case info&types.IsFloat != 0:
		return BuzzType{Name: "double", Zero: "0.0"}, nil
	case t.Kind() == types.UntypedNil:
		return BuzzType{Name: "any?", Zero: "null", Nullable: true}, nil
	}
	return BuzzType{}, refusef(gapSignature, "unsupported Go type %s", t)
}

func isErrorType(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() == nil && n.Obj().Name() == "error"
}

func namedType(t *types.Named, o TypeOptions) (BuzzType, error) {
	obj := t.Obj()
	if isErrorType(t) {
		return BuzzType{Name: "any?", Zero: "null", Nullable: true}, nil
	}
	if o.Mapped != nil {
		if bt, ok := o.Mapped(obj); ok {
			return bt, nil
		}
	}
	if o.Refused != nil {
		if err := o.Refused(obj); err != nil {
			return BuzzType{}, err
		}
	}
	if o.Enum != nil {
		if enum, ok := o.Enum(t); ok {
			name := o.qualified(obj, enum.Name)
			bt := BuzzType{Name: name}
			if zero := enum.Zero(); zero != "" {
				bt.Zero = name + "." + zero
			}
			return bt, nil
		}
	}
	switch u := t.Underlying().(type) {
	case *types.Struct:
		name := o.qualified(obj, obj.Name())
		if args := t.TypeArgs(); args.Len() > 0 {
			var spelled []string
			for i := range args.Len() {
				arg, err := LowerType(args.At(i), o)
				if err != nil {
					return BuzzType{}, err
				}
				spelled = append(spelled, arg.Name)
			}
			name += "::<" + strings.Join(spelled, ", ") + ">"
		}
		fields, err := objectFields(t, o)
		if err != nil {
			return BuzzType{}, err
		}
		zero, _ := objectLiteral(name, fields, nil)
		return BuzzType{Name: "mut " + name, Zero: zero, Mutable: true, Object: true}, nil
	case *types.Interface:
		if u.Empty() {
			return BuzzType{Name: "any?", Zero: "null", Nullable: true}, nil
		}
		return BuzzType{}, refusef(gapInterfaceType, "interface %s: gopherbuzz's is and as? never match a protocol, so a call through one has nothing to dispatch on", t)
	default:
		return LowerType(u, o)
	}
}

func listType(elem types.Type, o TypeOptions) (BuzzType, error) {
	e, err := LowerType(elem, o)
	if err != nil {
		return BuzzType{}, err
	}
	return BuzzType{Name: "mut [" + e.Name + "]", Zero: "mut [<" + e.Name + ">]", Mutable: true}, nil
}

func mapType(t *types.Map, o TypeOptions) (BuzzType, error) {
	key, err := LowerType(t.Key(), o)
	if err != nil {
		return BuzzType{}, err
	}
	if key.Mutable || key.Nullable {
		return BuzzType{}, refusef(gapMapKey, "map key %s: a Buzz map key here is a scalar or an enum; whether an object may be one is not settled", t.Key())
	}
	val, err := LowerType(t.Elem(), o)
	if err != nil {
		return BuzzType{}, err
	}
	inner := key.Name + ": " + val.Name
	return BuzzType{Name: "mut {" + inner + "}", Zero: "mut {<" + inner + ">}", Mutable: true}, nil
}

func funcType(t *types.Signature, o TypeOptions) (BuzzType, error) {
	if t.Variadic() {
		return BuzzType{}, refusef(gapVariadic, "variadic function type %s: Buzz has no variadic parameter", t)
	}
	var params []string
	for i := range t.Params().Len() {
		p, err := LowerParamType(t.Params().At(i).Type(), o)
		if err != nil {
			return BuzzType{}, err
		}
		params = append(params, fmt.Sprintf("p%d: %s", i, p.Name))
	}
	res, err := lowerResults(t.Results(), o)
	if err != nil {
		return BuzzType{}, err
	}
	// fun () > T? reads as a function returning T?, so a function type has
	// no nullable spelling, and with it no zero.
	return BuzzType{Name: fmt.Sprintf("fun (%s) > %s%s", strings.Join(params, ", "), res.Type, res.raises())}, nil
}

// LowerParamType is LowerType for a parameter. Buzz gives a nullable parameter a
// null default, which it refuses for a mutable type, so a Go pointer
// parameter is a non-null mut object.
func LowerParamType(t types.Type, o TypeOptions) (BuzzType, error) {
	bt, err := LowerType(t, o)
	if err != nil {
		return BuzzType{}, err
	}
	if bt.Mutable && bt.Nullable {
		bt.Name = strings.TrimSuffix(bt.Name, "?")
		bt.Nullable = false
	}
	return bt, nil
}

// ObjectField is one field of a struct as its object declares it.
type ObjectField struct {
	Var *types.Var
	// Member is the name a value carries it under.
	Member string
	// Decl is Member escaped for a declaration.
	Decl string
	Type BuzzType
}

// HasDefault reports whether the declaration gives the field its zero. A
// mutable field has none, so every literal names it.
func (f ObjectField) HasDefault() bool { return !f.Type.Mutable && f.Type.Zero != "" }

func objectFields(t *types.Named, o TypeOptions) ([]ObjectField, error) {
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return nil, fmt.Errorf("buzzgen: %s is not a struct", t)
	}
	var out []ObjectField
	seen := map[string]string{}
	var walk func(st *types.Struct) error
	walk = func(st *types.Struct) error {
		for i := range st.NumFields() {
			v := st.Field(i)
			tag := reflect.StructTag(st.Tag(i))
			if tag.Get("buzz") == "-" || (!v.Exported() && !o.Unexported) || v.Name() == "_" {
				continue
			}
			if v.Embedded() {
				if _, ptr := types.Unalias(v.Type()).(*types.Pointer); ptr {
					return refusef(gapEmbedded, "field %s: an embedded pointer may be nil, which an inlined field cannot say", v.Name())
				}
				inner, ok := types.Unalias(v.Type()).Underlying().(*types.Struct)
				if !ok {
					return refusef(gapEmbedded, "field %s: an embedded %s is not a struct, so it has no fields to inline", v.Name(), v.Type())
				}
				if err := walk(inner); err != nil {
					return err
				}
				continue
			}
			bt, err := LowerType(v.Type(), o)
			if err != nil {
				return fmt.Errorf("field %s: %w", v.Name(), err)
			}
			sf := reflect.StructField{Name: v.Name(), Tag: tag}
			f := ObjectField{Var: v, Member: memberName(sf), Decl: FieldName(sf), Type: bt}
			if prior, dup := seen[f.Member]; dup {
				return refusef(gapSignature, "fields %s and %s both become %s", prior, v.Name(), f.Member)
			}
			seen[f.Member] = v.Name()
			out = append(out, f)
		}
		return nil
	}
	if err := walk(st); err != nil {
		return nil, err
	}
	return out, nil
}

// objectLiteral spells mut name{...} with the given field values, naming
// each field that has no default with its zero. It reports the field that
// has neither a value nor a zero, and then spells nothing.
func objectLiteral(name string, fields []ObjectField, values map[string]string) (text, missing string) {
	var parts []string
	for _, f := range fields {
		v, ok := values[f.Member]
		if !ok {
			if f.HasDefault() {
				continue
			}
			if v = f.Type.Zero; v == "" {
				return "", f.Var.Name()
			}
		}
		parts = append(parts, f.Decl+" = "+v)
	}
	if len(parts) == 0 {
		return "mut " + name + "{}", ""
	}
	return "mut " + name + "{ " + strings.Join(parts, ", ") + " }", ""
}

// NamedObjectDecl renders a struct the loader typed as an object declaration,
// as ObjectDecl does for a reflect.Type. A field of a mutable type has no
// default. Each of methods is written inside the object, in order.
func NamedObjectDecl(t *types.Named, o TypeOptions, methods ...string) ([]byte, error) {
	fields, err := objectFields(t, o)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	keyword := "object"
	if t.Obj().Exported() {
		keyword = "export object"
	}
	fmt.Fprintf(&b, "%s %s {\n", keyword, t.Obj().Name())
	for _, f := range fields {
		if f.HasDefault() {
			fmt.Fprintf(&b, "    %s: %s = %s,\n", f.Decl, f.Type.Name, f.Type.Zero)
		} else {
			fmt.Fprintf(&b, "    %s: %s,\n", f.Decl, f.Type.Name)
		}
	}
	for _, m := range methods {
		b.WriteString("\n")
		b.WriteString(indent(m, "    "))
	}
	b.WriteString("}\n")
	return b.Bytes(), nil
}

func indent(text, prefix string) string {
	var b strings.Builder
	for line := range strings.SplitSeq(strings.TrimRight(text, "\n"), "\n") {
		if line != "" {
			b.WriteString(prefix)
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

// EnumDecl renders a derived enum as an enum<str> declaration.
func EnumDecl(e Enum) []byte {
	return RenderEnum(e.Name, e.GoType == nil || e.GoType.Obj().Exported(), false, e.Cases)
}

// RenderEnum renders an enum declaration, the one spelling every generator
// shares. A closed enum lists bare cases. Any other is an enum<str> whose
// cases carry their values.
func RenderEnum(name string, exported, closed bool, cases []EnumCase) []byte {
	var b bytes.Buffer
	if exported {
		b.WriteString("export ")
	}
	backing := "<str>"
	if closed {
		backing = ""
	}
	fmt.Fprintf(&b, "enum%s %s {\n", backing, name)
	for _, c := range cases {
		if closed {
			fmt.Fprintf(&b, "    %s,\n", c.Name)
			continue
		}
		fmt.Fprintf(&b, "    %s = %s,\n", c.Name, quote(c.Value))
	}
	b.WriteString("}\n")
	return b.Bytes()
}

// Zero names the case the zero value "" maps to, or "" when there is none.
func (e Enum) Zero() string {
	name, _ := e.CaseName("")
	return name
}

// CaseName names the case carrying value.
func (e Enum) CaseName(value string) (string, bool) {
	i := slices.IndexFunc(e.Cases, func(c EnumCase) bool { return c.Value == value })
	if i < 0 {
		return "", false
	}
	return e.Cases[i].Name, true
}

// quote spells s as a Buzz string literal. Buzz interpolates {...}, so a
// brace is escaped as well as a quote and a backslash.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"', '\\', '{':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
