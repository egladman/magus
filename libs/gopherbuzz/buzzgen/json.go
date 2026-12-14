package buzzgen

import (
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"slices"
	"strings"
)

func jsonFamily() family {
	return family{
		name: "json",
		calls: map[string]stdRule{
			"encoding/json.Marshal":   jsonMarshal,
			"encoding/json.Unmarshal": jsonUnmarshal,
		},
		gaps:    []Gap{stdGap("encoding/json")},
		imports: []string{"serialize", "serializecore"},
		needs:   []string{"bytes", "errors"},
		support: jsonSupport,
	}
}

// The shim knows JSON values. Only the caller knows the declared Go types,
// their Buzz members and which variable an address names. Emit that part in
// a local function so capture and retError handle both calls like any other.
type jsonCodec struct {
	*fn
	pos  token.Pos
	temp func(string) string
}

func newJSONCodec(f *fn, pos token.Pos) *jsonCodec {
	c := &jsonCodec{fn: f.u.newFunction(), pos: pos, temp: f.temp}
	c.depth = f.depth + 2
	return c
}

func (c *jsonCodec) finish(result string) callText {
	c.u.helper("json")
	code := "fun () > " + result + " !> any {\n" + c.b.String() + strings.Repeat("    ", c.depth-1) + "}()"
	return callText{code: code, rule: resultRule{Type: result, Raises: true}}
}

func (c *jsonCodec) refuse(format string, args ...any) error {
	return refuseAt(c.pos, stdGap("encoding/json"), format, args...)
}

func (c *jsonCodec) begin(format string, args ...any) {
	c.line(format+" {", args...)
	c.depth++
}

func (c *jsonCodec) end() {
	c.depth--
	c.line("}")
}

func jsonMarshal(f *fn, x *ast.CallExpr) (callText, error) {
	arg := ast.Unparen(x.Args[0])
	if addr, ok := arg.(*ast.UnaryExpr); ok && addr.Op == token.AND {
		arg = addr.X
	}
	value, err := f.expr(arg)
	if err != nil {
		return callText{}, err
	}
	c := newJSONCodec(f, x.Pos())
	src := c.temp("input")
	c.line("final %s = %s;", src, value)
	wire, err := c.encode(f.exprType(arg), src)
	if err != nil {
		return callText{}, err
	}
	c.line("return %s\\jsonMarshal(%s);", c.u.shim, wire)
	return c.finish("mut [int]"), nil
}

func jsonUnmarshal(f *fn, x *ast.CallExpr) (callText, error) {
	data, err := f.expr(x.Args[0])
	if err != nil {
		return callText{}, err
	}
	c := newJSONCodec(f, x.Pos())
	arg := ast.Unparen(x.Args[1])
	ptr, ok := types.Unalias(f.exprType(arg)).(*types.Pointer)
	if !ok {
		return callText{}, c.refuse("json.Unmarshal needs an addressable destination")
	}
	var dst string
	if addr, ok := arg.(*ast.UnaryExpr); ok && addr.Op == token.AND {
		dst, err = f.target(addr.X)
	} else {
		var expr string
		expr, err = f.expr(arg)
		typ, typeErr := f.buzzType(ptr)
		if typeErr != nil {
			return callText{}, typeErr
		}
		dst = c.temp("destination")
		c.line("final %s: %s = %s;", dst, typ.Name, expr)
		c.line("if (%s == null) { throw %s\\newError(\"json: Unmarshal(nil pointer)\"); }", dst, c.u.shim)
		dst += "!"
	}
	if err != nil {
		return callText{}, err
	}
	root := c.temp("document")
	c.line("final %s = %s\\jsonDecode(%s);", root, c.u.shim, data)
	if err := c.decode(ptr.Elem(), dst, root); err != nil {
		return callText{}, err
	}
	return c.finish("void"), nil
}

type jsonField struct {
	key, member string
	typ         types.Type
	omit, quote bool
}

// The JSON key defaults to the Go name, independent of the Buzz field name.
// Like objectFields, walk promoted fields in declaration order.
func (c *jsonCodec) fields(st *types.Struct) ([]jsonField, error) {
	var fields []jsonField
	for i := range st.NumFields() {
		v := st.Field(i)
		tag := reflect.StructTag(st.Tag(i))
		raw := tag.Get("json")
		if raw == "-" || !v.Exported() && !v.Embedded() {
			continue
		}
		key, options, _ := strings.Cut(raw, ",")
		if tag.Get("buzz") == "-" {
			return nil, c.refuse("field %s has no Buzz member", v.Name())
		}
		if v.Embedded() {
			inner, ok := v.Type().Underlying().(*types.Struct)
			if !ok || key != "" {
				return nil, c.refuse("named or pointer embedding %s", v.Name())
			}
			promoted, err := c.fields(inner)
			if err != nil {
				return nil, err
			}
			fields = append(fields, promoted...)
			continue
		}
		if key == "" {
			key = v.Name()
		}
		opts := strings.Split(options, ",")
		if slices.Contains(opts, "omitzero") {
			return nil, c.refuse("field %s uses omitzero", v.Name())
		}
		_, scalar := v.Type().Underlying().(*types.Basic)
		fields = append(fields, jsonField{
			key:    key,
			member: memberName(reflect.StructField{Name: v.Name(), Tag: tag}),
			typ:    v.Type(),
			omit:   slices.Contains(opts, "omitempty"),
			quote:  scalar && slices.Contains(opts, "string"),
		})
	}
	seen := map[string]bool{}
	for _, field := range fields {
		if seen[field.key] {
			return nil, c.refuse("conflicting JSON key %q", field.key)
		}
		seen[field.key] = true
	}
	return fields, nil
}

func (field jsonField) present(src string) string {
	if !field.omit {
		return ""
	}
	switch t := field.typ.Underlying().(type) {
	case *types.Basic:
		bt, _ := basicType(t)
		return src + " != " + bt.Zero
	case *types.Pointer, *types.Interface:
		return src + " != null"
	case *types.Map, *types.Slice:
		return src + ".len() != 0"
	case *types.Array:
		if t.Len() == 0 {
			return "false"
		}
	}
	return ""
}

func (c *jsonCodec) check(t types.Type) error {
	n, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return nil
	}
	for _, method := range []string{"MarshalJSON", "UnmarshalJSON", "MarshalText", "UnmarshalText"} {
		if obj, _, _ := types.LookupFieldOrMethod(n, true, nil, method); obj != nil {
			return c.refuse("%s defines %s", t, method)
		}
	}
	if _, ok := c.u.g.enum(n); ok {
		return c.refuse("enum %s cannot hold an unknown JSON value", n)
	}
	return nil
}

func (c *jsonCodec) encode(t types.Type, src string) (string, error) {
	if err := c.check(t); err != nil {
		return "", err
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return src, nil
	case *types.Pointer:
		out := c.temp("optional")
		c.line("var %s: any? = null;", out)
		c.begin("if (%s != null)", src)
		value, err := c.encode(u.Elem(), src+"!")
		if err != nil {
			return "", err
		}
		c.line("%s = %s;", out, value)
		c.end()
		return out, nil
	case *types.Struct:
		fields, err := c.fields(u)
		if err != nil {
			return "", err
		}
		out := c.temp("record")
		c.line("final %s = mut {<str: any?>};", out)
		for _, field := range fields {
			member := src + "." + field.member
			cond := field.present(member)
			if cond != "" {
				c.begin("if (%s)", cond)
			}
			typ := field.typ
			if ptr, ok := typ.Underlying().(*types.Pointer); ok && field.omit {
				// The enclosing omitempty condition has ruled out null.
				typ, member = ptr.Elem(), member+"!"
			}
			value, err := c.encode(typ, member)
			if err != nil {
				return "", err
			}
			if field.quote {
				value = c.u.shim + "\\jsonQuote(" + value + ")"
			}
			c.line("%s[%s] = %s;", out, quote(field.key), value)
			if cond != "" {
				c.end()
			}
		}
		return out, nil
	case *types.Map:
		if !types.Identical(u.Key().Underlying(), types.Typ[types.String]) {
			return "", c.refuse("JSON map key %s is not a string", u.Key())
		}
		out, key, item := c.temp("entries"), c.temp("key"), c.temp("item")
		c.line("final %s = mut {<str: any?>};", out)
		c.begin("foreach (%s, %s in %s)", key, item, src)
		value, err := c.encode(u.Elem(), item)
		if err != nil {
			return "", err
		}
		c.line("%s[%s] = %s;", out, key, value)
		c.end()
		return c.u.shim + "\\jsonSorted(" + out + ")", nil
	case *types.Slice, *types.Array:
		elem := u.(interface{ Elem() types.Type }).Elem()
		if _, slice := u.(*types.Slice); slice && types.Identical(elem, types.Typ[types.Byte]) {
			return "", c.refuse("[]byte requires base64 encoding")
		}
		out, item := c.temp("items"), c.temp("item")
		c.line("final %s = mut [<any?>];", out)
		if array, fixed := u.(*types.Array); fixed {
			// A partially populated Go literal lowers to the supplied list.
			// Include its implicit zero elements in the wire representation.
			bt, err := c.buzzType(elem)
			if err != nil {
				return "", err
			}
			if bt.Zero == "" {
				return "", c.refuse("no zero for JSON array element %s", elem)
			}
			i := c.temp("index")
			c.begin("for (var %s = 0; %s < %d; %s += 1)", i, i, array.Len(), i)
			c.line("final %s: %s = if (%s < %s.len()) %s[%s] else %s;", item, bt.Name, i, src, src, i, bt.Zero)
		} else {
			c.begin("foreach (%s in %s)", item, src)
		}
		value, err := c.encode(elem, item)
		if err != nil {
			return "", err
		}
		c.line("%s.append(%s);", out, value)
		c.end()
		return out, nil
	}
	return "", c.refuse("cannot marshal %s", t)
}

func (c *jsonCodec) decode(t types.Type, dst, box string) error {
	if err := c.check(t); err != nil {
		return err
	}
	bt, err := c.buzzType(t)
	if err != nil {
		return err
	}
	c.begin("if (!%s\\jsonNull(%s))", c.u.shim, box)
	switch u := t.Underlying().(type) {
	case *types.Basic:
		read := c.u.shim + "\\json" + strings.ToUpper(bt.Name[:1]) + bt.Name[1:] + "(" + box + ")"
		if bt.Name == "int" {
			read = c.integer(u, box)
		}
		c.line("%s = %s;", dst, read)
	case *types.Pointer:
		elem, err := c.buzzType(u.Elem())
		if err != nil {
			return err
		}
		c.line("if (%s == null) { %s = %s; }", dst, dst, elem.Zero)
		st, ok := u.Elem().Underlying().(*types.Struct)
		if !ok || elem.Zero == "" {
			return c.refuse("cannot allocate JSON pointer %s", t)
		}
		if err := c.check(u.Elem()); err != nil {
			return err
		}
		if err := c.decodeFields(st, dst+"!", box); err != nil {
			return err
		}
	case *types.Struct:
		if err := c.decodeFields(u, dst, box); err != nil {
			return err
		}
	case *types.Map:
		if !types.Identical(u.Key().Underlying(), types.Typ[types.String]) {
			return c.refuse("JSON map key %s is not a string", u.Key())
		}
		key, value := c.temp("key"), c.temp("value")
		c.begin("foreach (%s, %s in %s\\jsonObject(%s))", key, value, c.u.shim, box)
		item, err := c.item(u.Elem(), value)
		if err != nil {
			return err
		}
		c.line("%s[%s] = %s;", dst, key, item)
		c.end()
	case *types.Slice, *types.Array:
		elem := u.(interface{ Elem() types.Type }).Elem()
		if _, slice := u.(*types.Slice); slice && types.Identical(elem, types.Typ[types.Byte]) {
			return c.refuse("[]byte requires base64 decoding")
		}
		out, value := c.temp("items"), c.temp("value")
		c.line("final %s = %s;", out, bt.Zero)
		c.begin("foreach (%s in %s\\jsonArray(%s))", value, c.u.shim, box)
		arr, fixed := u.(*types.Array)
		if fixed {
			c.line("if (%s.len() == %d) { break; }", out, arr.Len())
		}
		item, err := c.item(elem, value)
		if err != nil {
			return err
		}
		c.line("%s.append(%s);", out, item)
		c.end()
		if fixed {
			et, err := c.buzzType(elem)
			if err != nil {
				return err
			}
			c.line("while (%s.len() < %d) { %s.append(%s); }", out, arr.Len(), out, et.Zero)
		}
		c.line("%s = %s;", dst, out)
	default:
		return c.refuse("cannot unmarshal %s", t)
	}
	c.end()
	switch t.Underlying().(type) {
	case *types.Slice, *types.Map, *types.Pointer:
		c.line("else { %s = %s; }", dst, bt.Zero)
	}
	return nil
}

func (c *jsonCodec) decodeFields(u *types.Struct, dst, box string) error {
	fields, err := c.fields(u)
	if err != nil {
		return err
	}
	obj := c.temp("fields")
	c.line("final %s = %s\\jsonObject(%s);", obj, c.u.shim, box)
	for _, field := range fields {
		value := c.temp("field")
		c.begin("if (%s\\jsonField(%s, name: %s) -> %s)", c.u.shim, obj, quote(field.key), value)
		if field.quote {
			decoded := c.temp("unquoted")
			c.line("final %s = %s\\jsonUnquote(%s);", decoded, c.u.shim, value)
			value = decoded
		}
		if err := c.decode(field.typ, dst+"."+field.member, value); err != nil {
			return err
		}
		c.end()
	}
	return nil
}

func (c *jsonCodec) item(t types.Type, box string) (string, error) {
	bt, err := c.buzzType(t)
	if err != nil {
		return "", err
	}
	if bt.Zero == "" {
		return "", c.refuse("no zero for JSON item %s", t)
	}
	item := c.temp("item")
	c.line("var %s: %s = %s;", item, bt.Name, bt.Zero)
	return item, c.decode(t, item, box)
}

func (c *jsonCodec) integer(t *types.Basic, box string) string {
	// Only narrower Go types need range checks beyond the VM's own.
	var bounds string
	switch t.Kind() {
	case types.Int8:
		bounds = ", minimum: -128, maximum: 127"
	case types.Uint8:
		bounds = ", minimum: 0, maximum: 255"
	case types.Int16:
		bounds = ", minimum: -32768, maximum: 32767"
	case types.Uint16:
		bounds = ", minimum: 0, maximum: 65535"
	case types.Int32:
		bounds = ", minimum: -2147483648, maximum: 2147483647"
	case types.Uint32:
		bounds = ", minimum: 0, maximum: 4294967295"
	case types.Uint, types.Uint64, types.Uintptr:
		bounds = ", minimum: 0"
	}
	return c.u.shim + "\\jsonInt(" + box + bounds + ")"
}

const jsonSupport = `
export fun jsonMarshal(value: any?) > mut [int] !> any {
    return stringBytes(serialize\jsonEncode(value));
}

export fun jsonQuote(value: any) > str {
    return serialize\jsonEncode(value);
}

export fun jsonSorted(entries: {str: any?}) > {str: any?} {
    final names = mut [<str>];
    foreach (key, value in entries) { names.append(key); }
    _ = names.sort(fun (a: str, b: str) > bool => a < b);
    final sorted = mut {<str: any?>};
    foreach (name in names) { sorted[name] = entries[name]; }
    return sorted;
}

export fun jsonDecode(data: [int]) > serialize\Boxed !> any {
    final decoded = serializecore\decode(bytesString(data));
    if (decoded.error -> message) { throw newError(message); }
    return serialize\Boxed.init(decoded.value);
}

export fun jsonNull(value: serialize\Boxed) > bool {
    return serializecore\raw(value) == null;
}

export fun jsonObject(value: serialize\Boxed) > {str: serialize\Boxed} !> any {
    if (value.map() -> fields) { return fields; }
    throw newError("json: expected an object");
}

export fun jsonField(fields: {str: serialize\Boxed}, name: str) > serialize\Boxed? {
    if (fields[name] -> exact) { return exact; }
    foreach (key, value in fields) {
        if (key.lower() == name.lower()) { return value; }
    }
    return null;
}

export fun jsonArray(value: serialize\Boxed) > [serialize\Boxed] !> any {
    if (value.list() -> items) { return items; }
    throw newError("json: expected an array");
}

export fun jsonStr(value: serialize\Boxed) > str !> any {
    if (value.string() -> text) { return text; }
    throw newError("json: expected a string");
}

export fun jsonUnquote(value: serialize\Boxed) > serialize\Boxed !> any {
    if (jsonNull(value)) { return value; }
    return jsonDecode(stringBytes(jsonStr(value)));
}

export fun jsonBool(value: serialize\Boxed) > bool !> any {
    if (value.boolean() -> flag) { return flag; }
    throw newError("json: expected a boolean");
}

export fun jsonInt(value: serialize\Boxed, minimum: int = -140737488355327 - 1, maximum: int = 140737488355327) > int !> any {
    if (value.integer() -> n) {
        if (n >= minimum and n <= maximum) { return n; }
    }
    throw newError("json: expected an integer in range");
}

export fun jsonDouble(value: serialize\Boxed) > double !> any {
    if (value.floating() -> number) { return number; }
    if (value.integer() -> n) { return std\toDouble(n); }
    throw newError("json: expected a number");
}
`
