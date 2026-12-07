package buzzgen

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"math"
	"reflect"
	"strconv"
	"strings"
)

// callText is a lowered call and the rule its callee's results follow.
type callText struct {
	code string
	rule resultRule
}

// maxInt is the widest integer a Buzz value holds: 48 bits, signed.
const maxInt = 1<<47 - 1

// value lowers e where a value of type want is stored.
func (f *fn) value(e ast.Expr, want types.Type) (string, error) {
	if isNil(f.info, e) && want != nil {
		bt, err := f.buzzType(want)
		if err != nil {
			return "", err
		}
		if !bt.Nullable {
			return "", refuseAt(e.Pos(), gapExpression, "nil as a %s: Buzz has no nil list or map", bt.Name)
		}
		return "null", nil
	}
	return f.expr(e)
}

func (f *fn) expr(e ast.Expr) (string, error) {
	if tv, ok := f.info.Types[e]; ok && tv.Value != nil && !f.namedConst(e) {
		return f.constant(tv.Value, tv.Type, e.Pos())
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		s, err := f.expr(x.X)
		return "(" + s + ")", err
	case *ast.Ident:
		return f.identExpr(x)
	case *ast.SelectorExpr:
		return f.selector(x)
	case *ast.CallExpr:
		if f.info.Types[x.Fun].IsType() {
			return f.conversion(x)
		}
		if isBuiltinCall(f.info, x) {
			return f.builtinExpr(x)
		}
		c, err := f.call(x)
		if err != nil {
			return "", err
		}
		if c.rule.Raises {
			return "", refuseAt(x.Pos(), gapMultiResult, "the error this call returns is used inside an expression; only an assignment or a return can take it")
		}
		if c.rule.Optional {
			return "", refuseAt(x.Pos(), gapMultiResult, "a (T, bool) call used inside an expression; only v, ok := can take it")
		}
		return c.code, nil
	case *ast.BinaryExpr:
		return f.binary(x)
	case *ast.UnaryExpr:
		return f.unary(x)
	case *ast.StarExpr:
		return "", refuseAt(x.Pos(), gapAddressOf, "*p copies the value Go points to; Buzz has no pointer and would share it")
	case *ast.CompositeLit:
		return f.composite(x, f.exprType(x))
	case *ast.IndexExpr:
		return f.index(x)
	case *ast.IndexListExpr:
		return "", refuseAt(x.Pos(), gapGeneric, "instantiating a generic: buzzgen does not lower Go generics yet")
	case *ast.SliceExpr:
		return f.sliceExpr(x)
	case *ast.TypeAssertExpr:
		bt, err := f.buzzType(f.exprType(x))
		if err != nil {
			return "", err
		}
		v, err := f.expr(x.X)
		if err != nil {
			return "", err
		}
		if bt.Nullable {
			return v, nil
		}
		return fmt.Sprintf("(%s as? %s)!", v, bareType(bt.Name)), nil
	case *ast.FuncLit:
		return f.funcLit(x)
	}
	return "", refuseAt(e.Pos(), gapExpression, "unsupported expression %T", e)
}

// namedConst reports whether e names a constant a module declares, which
// keeps its name instead of being folded to its value.
func (f *fn) namedConst(e ast.Expr) bool {
	id := selIdent(e)
	if id == nil {
		return false
	}
	c, ok := f.info.Uses[id].(*types.Const)
	if !ok || c.Pkg() == nil {
		return false
	}
	_, generated := f.u.g.paths[c.Pkg()]
	return generated
}

func (f *fn) constant(v constant.Value, t types.Type, pos token.Pos) (string, error) {
	if n, ok := types.Unalias(t).(*types.Named); ok {
		if e, ok := f.u.g.enum(n); ok && v.Kind() == constant.String {
			c, ok := e.CaseName(constant.StringVal(v))
			if !ok {
				return "", refuseAt(pos, gapEnumValue, "%q is no case of enum %s", constant.StringVal(v), e.Name)
			}
			name := f.typeOptions().qualified(n.Obj(), e.Name)
			return name + "." + c, nil
		}
	}
	t = types.Default(t)
	basic, _ := t.Underlying().(*types.Basic)
	float := basic != nil && basic.Info()&types.IsFloat != 0
	switch v.Kind() {
	case constant.Bool:
		return strconv.FormatBool(constant.BoolVal(v)), nil
	case constant.String:
		return quote(constant.StringVal(v)), nil
	case constant.Int:
		if float {
			return formatDouble(v), nil
		}
		n, exact := constant.Int64Val(v)
		if !exact || n > maxInt || n < -maxInt-1 {
			return "", refuseAt(pos, gapIntRange, "%s does not fit a Buzz int, which holds 48 bits", v)
		}
		return strconv.FormatInt(n, 10), nil
	case constant.Float:
		if !float {
			n, exact := constant.Int64Val(constant.ToInt(v))
			if exact && n <= maxInt && n >= -maxInt-1 {
				return strconv.FormatInt(n, 10), nil
			}
		}
		return formatDouble(v), nil
	}
	return "", refuseAt(pos, gapExpression, "constant %s of kind %s", v, v.Kind())
}

func formatDouble(v constant.Value) string {
	d, _ := constant.Float64Val(v)
	if math.IsInf(d, 0) || math.IsNaN(d) {
		return fmt.Sprint(d)
	}
	s := strconv.FormatFloat(d, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

func (f *fn) identExpr(x *ast.Ident) (string, error) {
	obj := f.info.ObjectOf(x)
	switch o := obj.(type) {
	case nil:
		return "", refuseAt(x.Pos(), gapExpression, "%s names nothing", x.Name)
	case *types.Nil:
		return "null", nil
	case *types.Builtin:
		return "", refuseAt(x.Pos(), gapExpression, "builtin %s used as a value", x.Name)
	case *types.Const:
		if n, ok := types.Unalias(o.Type()).(*types.Named); ok {
			if _, isEnum := f.u.g.enum(n); isEnum {
				return f.constant(o.Val(), o.Type(), x.Pos())
			}
		}
	}
	if f.recv != nil && obj == f.recv {
		return "this", nil
	}
	if obj.Pkg() != nil && obj.Parent() == obj.Pkg().Scope() {
		if err := f.u.g.refusedErr(obj); err != nil {
			return "", err
		}
	}
	return ident(x.Name), nil
}

func (f *fn) selector(x *ast.SelectorExpr) (string, error) {
	if pkgID, ok := x.X.(*ast.Ident); ok {
		if pn, ok := f.info.Uses[pkgID].(*types.PkgName); ok {
			pkg := pn.Imported()
			obj := f.info.Uses[x.Sel]
			if _, generated := f.u.g.paths[pkg]; !generated {
				return "", foreign(x.Pos(), pkg.Path(), x.Sel.Name)
			}
			if err := f.u.g.refusedErr(obj); err != nil {
				return "", err
			}
			if c, ok := obj.(*types.Const); ok {
				if n, ok := types.Unalias(c.Type()).(*types.Named); ok {
					if _, isEnum := f.u.g.enum(n); isEnum {
						return f.constant(c.Val(), c.Type(), x.Pos())
					}
				}
			}
			return f.u.alias(pkg) + `\` + ident(x.Sel.Name), nil
		}
	}
	sel := f.info.Selections[x]
	if sel == nil {
		return "", refuseAt(x.Pos(), gapExpression, "selector %s has no selection", x.Sel.Name)
	}
	switch sel.Kind() {
	case types.FieldVal:
		base, err := f.deref(x.X)
		if err != nil {
			return "", err
		}
		member, err := fieldMember(sel)
		if err != nil {
			return "", refuseAt(x.Pos(), gapEmbedded, "%v", err)
		}
		return base + "." + member, nil
	case types.MethodVal:
		return "", refuseAt(x.Pos(), gapExpression, "method value %s: wrap the call in a func literal", x.Sel.Name)
	}
	return "", refuseAt(x.Pos(), gapExpression, "method expression %s", x.Sel.Name)
}

// fieldMember names the Buzz member a field selection reads, following
// embedded fields, which the object inlines.
func fieldMember(sel *types.Selection) (string, error) {
	t := sel.Recv()
	idx := sel.Index()
	for i, n := range idx {
		if p, ok := types.Unalias(t).(*types.Pointer); ok {
			if i > 0 {
				return "", fmt.Errorf("an embedded pointer is not inlined")
			}
			t = p.Elem()
		}
		st, ok := t.Underlying().(*types.Struct)
		if !ok {
			return "", fmt.Errorf("%s is not a struct", t)
		}
		if i == len(idx)-1 {
			return memberName(reflect.StructField{Name: st.Field(n).Name(), Tag: reflect.StructTag(st.Tag(n))}), nil
		}
		t = st.Field(n).Type()
	}
	return "", fmt.Errorf("empty selection")
}

// deref lowers e for a use that needs its value present: a nil pointer
// panics in Go, and ! throws in Buzz.
func (f *fn) deref(e ast.Expr) (string, error) {
	s, err := f.expr(e)
	if err != nil {
		return "", err
	}
	if f.nullable(e) {
		return paren(s) + "!", nil
	}
	return s, nil
}

func (f *fn) nullable(e ast.Expr) bool {
	if _, ptr := types.Unalias(f.exprType(e)).Underlying().(*types.Pointer); !ptr {
		return false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		obj := f.info.ObjectOf(x)
		if obj == f.recv || f.nonNull[obj] {
			return false
		}
		if _, isFunc := obj.(*types.Func); isFunc {
			return false
		}
	case *ast.UnaryExpr:
		return x.Op != token.AND
	case *ast.CompositeLit, *ast.FuncLit:
		return false
	case *ast.CallExpr:
		if isBuiltin(f.info, x, "new") {
			return false
		}
	}
	return true
}

var binaryOps = map[token.Token]string{
	token.LAND: "and", token.LOR: "or",
}

func (f *fn) binary(x *ast.BinaryExpr) (string, error) {
	if x.Op == token.AND_NOT {
		return "", refuseAt(x.Pos(), gapExpression, "&^: Buzz has no and-not operator")
	}
	if x.Op == token.EQL || x.Op == token.NEQ {
		for _, side := range []ast.Expr{x.X, x.Y} {
			switch f.exprType(side).Underlying().(type) {
			case *types.Struct:
				return "", refuseAt(x.Pos(), gapValueCopy, "comparing struct values: Go compares fields, Buzz compares objects by identity")
			case *types.Slice, *types.Map:
				return "", refuseAt(x.Pos(), gapExpression, "comparing a slice or map to nil: Buzz has no nil list or map")
			case *types.Signature:
				return "", refuseAt(x.Pos(), gapNilFunc, "comparing a function to nil: Buzz cannot spell a nullable function type")
			case *types.Array:
				return "", refuseAt(x.Pos(), gapValueCopy, "comparing arrays: Go compares elements, Buzz compares lists by identity")
			}
		}
	}
	l, err := f.operand(x.X)
	if err != nil {
		return "", err
	}
	r, err := f.operand(x.Y)
	if err != nil {
		return "", err
	}
	op, ok := binaryOps[x.Op]
	if !ok {
		op = x.Op.String()
	}
	return l + " " + op + " " + r, nil
}

func (f *fn) operand(e ast.Expr) (string, error) {
	s, err := f.expr(e)
	if err != nil {
		return "", err
	}
	if _, ok := ast.Unparen(e).(*ast.BinaryExpr); ok {
		if _, already := e.(*ast.ParenExpr); !already {
			return "(" + s + ")", nil
		}
	}
	return s, nil
}

func (f *fn) unary(x *ast.UnaryExpr) (string, error) {
	switch x.Op {
	case token.AND:
		if lit, ok := ast.Unparen(x.X).(*ast.CompositeLit); ok {
			return f.composite(lit, f.exprType(lit))
		}
		if isStructValue(f.exprType(x.X)) && f.place(x.X) {
			// The object is already shared by reference.
			return f.expr(x.X)
		}
		return "", refuseAt(x.Pos(), gapAddressOf, "&%s: Buzz has no pointer, and only an object Go shares by address is shared", types.ExprString(x.X))
	case token.ARROW:
		return "", refuseAt(x.Pos(), gapChannel, "channel receive: Buzz has no channel")
	}
	v, err := f.operand(x.X)
	if err != nil {
		return "", err
	}
	switch x.Op {
	case token.NOT:
		return "!" + v, nil
	case token.SUB:
		return "-" + v, nil
	case token.ADD:
		return v, nil
	case token.XOR:
		return "~" + v, nil
	}
	return "", refuseAt(x.Pos(), gapExpression, "unary %s", x.Op)
}

func (f *fn) composite(x *ast.CompositeLit, t types.Type) (string, error) {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	bt, err := f.buzzType(t)
	if err != nil {
		return "", err
	}
	switch u := t.Underlying().(type) {
	case *types.Struct:
		named, ok := types.Unalias(t).(*types.Named)
		if !ok {
			return "", refuseAt(x.Pos(), gapSignature, "anonymous struct literal: Buzz has no structural object type")
		}
		fields, err := objectFields(named, f.typeOptions())
		if err != nil {
			return "", err
		}
		values := map[string]string{}
		for i, elt := range x.Elts {
			var field *types.Var
			val := elt
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				field, _ = f.info.Uses[kv.Key.(*ast.Ident)].(*types.Var)
				val = kv.Value
			} else {
				field = u.Field(i)
			}
			if field == nil || field.Embedded() {
				return "", refuseAt(elt.Pos(), gapEmbedded, "a literal setting an embedded field: the object inlines its fields")
			}
			var member string
			for _, of := range fields {
				if of.Var == field {
					member = of.Member
				}
			}
			if member == "" {
				return "", refuseAt(elt.Pos(), gapSignature, "field %s is not mirrored", field.Name())
			}
			v, err := f.element(val, field.Type())
			if err != nil {
				return "", err
			}
			values[member] = v
		}
		text, missing := objectLiteral(strings.TrimPrefix(bt.Name, "mut "), fields, values)
		if missing != "" {
			return "", refuseAt(x.Pos(), gapSignature, "literal leaves field %s unset, and its type has no zero in Buzz", missing)
		}
		return text, nil
	case *types.Slice, *types.Array:
		elem := u.(interface{ Elem() types.Type }).Elem()
		if len(x.Elts) == 0 {
			return bt.Zero, nil
		}
		var items []string
		for _, elt := range x.Elts {
			if _, ok := elt.(*ast.KeyValueExpr); ok {
				return "", refuseAt(elt.Pos(), gapExpression, "indexed element in a slice literal")
			}
			v, err := f.element(elt, elem)
			if err != nil {
				return "", err
			}
			items = append(items, v)
		}
		return "mut [" + strings.Join(items, ", ") + "]", nil
	case *types.Map:
		if len(x.Elts) == 0 {
			return bt.Zero, nil
		}
		var items []string
		for _, elt := range x.Elts {
			kv := elt.(*ast.KeyValueExpr)
			k, err := f.element(kv.Key, u.Key())
			if err != nil {
				return "", err
			}
			v, err := f.element(kv.Value, u.Elem())
			if err != nil {
				return "", err
			}
			items = append(items, k+": "+v)
		}
		return "mut {" + strings.Join(items, ", ") + "}", nil
	}
	return "", refuseAt(x.Pos(), gapExpression, "composite literal of %s", t)
}

// element lowers a literal's element, whose own literal may leave its
// type to the context.
func (f *fn) element(e ast.Expr, t types.Type) (string, error) {
	if lit, ok := e.(*ast.CompositeLit); ok && lit.Type == nil {
		return f.composite(lit, t)
	}
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		if lit, ok := u.X.(*ast.CompositeLit); ok && lit.Type == nil {
			return f.composite(lit, t)
		}
	}
	return f.value(e, t)
}

func (f *fn) index(x *ast.IndexExpr) (string, error) {
	switch t := f.exprType(x.X).Underlying().(type) {
	case *types.Signature:
		return "", refuseAt(x.Pos(), gapGeneric, "instantiating a generic: buzzgen does not lower Go generics yet")
	case *types.Map:
		base, err := f.deref(x.X)
		if err != nil {
			return "", err
		}
		key, err := f.expr(x.Index)
		if err != nil {
			return "", err
		}
		vt, err := f.buzzType(t.Elem())
		if err != nil {
			return "", err
		}
		if vt.Nullable {
			return base + "[" + key + "]", nil
		}
		if vt.Zero == "" {
			return "", refuseAt(x.Pos(), gapSignature, "a missing key reads the zero %s, which has none", vt.Name)
		}
		return "(" + base + "[" + key + "] ?? " + vt.Zero + ")", nil
	case *types.Basic:
		base, err := f.expr(x.X)
		if err != nil {
			return "", err
		}
		i, err := f.expr(x.Index)
		if err != nil {
			return "", err
		}
		return paren(base) + ".byte(" + i + ")", nil
	}
	base, err := f.deref(x.X)
	if err != nil {
		return "", err
	}
	i, err := f.expr(x.Index)
	if err != nil {
		return "", err
	}
	return base + "[" + i + "]", nil
}

func (f *fn) sliceExpr(x *ast.SliceExpr) (string, error) {
	if x.Slice3 {
		return "", refuseAt(x.Pos(), gapExpression, "three-index slice: Buzz lists have no capacity")
	}
	base, err := f.deref(x.X)
	if err != nil {
		return "", err
	}
	lo := "0"
	if x.Low != nil {
		if lo, err = f.expr(x.Low); err != nil {
			return "", err
		}
	}
	text := paren(base) + ".sub(" + lo
	if x.High != nil {
		hi, err := f.expr(x.High)
		if err != nil {
			return "", err
		}
		length := hi
		if lo != "0" {
			length = paren(hi) + " - " + paren(lo)
		}
		text += ", len: " + length
	}
	text += ")"
	if b, ok := f.exprType(x.X).Underlying().(*types.Basic); ok && b.Info()&types.IsString != 0 {
		return text, nil
	}
	// Go shares the backing array; sub copies. A write through either
	// side is not seen by the other.
	return text + ".cloneMutable()", nil
}

func (f *fn) funcLit(x *ast.FuncLit) (string, error) {
	sig := f.exprType(x).(*types.Signature)
	if sig.Variadic() {
		return "", refuseAt(x.Pos(), gapVariadic, "variadic func literal: Buzz has no variadic parameter")
	}
	inner := &fn{u: f.u, info: f.info, recv: f.recv, ptrRecv: f.ptrRecv, nonNull: f.nonNull, assigned: f.assigned, fresh: f.fresh, depth: f.depth + 1, tmp: f.tmp}
	res, err := lowerResults(sig.Results(), f.typeOptions())
	if err != nil {
		return "", err
	}
	inner.res = res
	names := paramNames(sig)
	var params []string
	for i := range sig.Params().Len() {
		p := sig.Params().At(i)
		bt, err := LowerParamType(p.Type(), f.typeOptions())
		if err != nil {
			return "", err
		}
		if _, ptr := types.Unalias(p.Type()).(*types.Pointer); ptr {
			f.nonNull[p] = true
		}
		params = append(params, names[i]+": "+bt.Name)
	}
	for i := range sig.Results().Len() {
		v := sig.Results().At(i)
		if v.Name() != "" && v.Name() != "_" {
			return "", refuseAt(x.Pos(), gapStatement, "named results in a func literal")
		}
	}
	inner.scan(x.Body)
	if err := inner.stmts(x.Body.List); err != nil {
		return "", err
	}
	f.tmp = inner.tmp
	return fmt.Sprintf("fun (%s) > %s%s {\n%s%s}", strings.Join(params, ", "), res.Type, res.raises(), inner.b.String(), strings.Repeat("    ", f.depth)), nil
}

func (f *fn) conversion(x *ast.CallExpr) (string, error) {
	to := f.exprType(x)
	arg := x.Args[0]
	from := f.exprType(arg)
	val, err := f.expr(arg)
	if err != nil {
		return "", err
	}
	toEnum, fromEnum := f.isEnum(to), f.isEnum(from)
	switch {
	case toEnum && fromEnum:
		if types.Identical(to, from) {
			return val, nil
		}
		return "", refuseAt(x.Pos(), gapConversion, "converting enum %s to enum %s", from, to)
	case toEnum:
		if !isString(from) {
			return "", refuseAt(x.Pos(), gapEnumValue, "%s(%s): only a string converts to an enum", to, types.ExprString(arg))
		}
		bt, err := f.buzzType(to)
		if err != nil {
			return "", err
		}
		// Go keeps a string that is no case; Buzz has no value for one, so
		// the unwrap stops the program there.
		return bt.Name + "(" + val + ")!", nil
	case fromEnum:
		if isString(to) {
			return paren(val) + ".value", nil
		}
	}
	tu, fu := to.Underlying(), from.Underlying()
	if _, ok := tu.(*types.Interface); ok {
		return val, nil
	}
	tb, tok := tu.(*types.Basic)
	fb, fok := fu.(*types.Basic)
	if tok && fok {
		switch {
		case tb.Info()&types.IsString != 0 && fb.Info()&types.IsString != 0:
			return val, nil
		case tb.Info()&types.IsString != 0 && fb.Info()&types.IsInteger != 0:
			return `std\char(` + val + ")", nil
		case tb.Info()&types.IsInteger != 0 && fb.Info()&types.IsFloat != 0:
			return `std\toInt(` + val + ")", nil
		case tb.Info()&types.IsFloat != 0 && fb.Info()&types.IsInteger != 0:
			return `std\toDouble(` + val + ")", nil
		case tb.Info()&types.IsFloat != 0 && fb.Info()&types.IsFloat != 0:
			return val, nil
		case tb.Info()&types.IsInteger != 0 && fb.Info()&types.IsInteger != 0:
			if narrows(tb, fb) {
				return "", refuseAt(x.Pos(), gapConversion, "%s(%s) wraps in Go; a Buzz int does not", to, from)
			}
			return val, nil
		}
	}
	if types.Identical(tu, fu) {
		if _, isStruct := tu.(*types.Struct); !isStruct {
			return val, nil
		}
	}
	if _, ok := tu.(*types.Signature); ok && types.Identical(tu, fu) {
		return val, nil
	}
	return "", refuseAt(x.Pos(), gapConversion, "%s to %s: strings and byte slices need a byte buffer type Buzz lacks", from, to)
}

func narrows(to, from *types.Basic) bool {
	size := map[types.BasicKind]int{
		types.Int8: 8, types.Uint8: 8, types.Int16: 16, types.Uint16: 16,
		types.Int32: 32, types.Uint32: 32,
	}
	t, ok := size[to.Kind()]
	if !ok {
		return false
	}
	f, ok := size[from.Kind()]
	return !ok || f > t
}

func isString(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsString != 0
}

func (f *fn) isEnum(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return false
	}
	_, isEnum := f.u.g.enum(n)
	return isEnum
}

func calleeObj(info *types.Info, call *ast.CallExpr) types.Object {
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		return info.Uses[fun]
	case *ast.SelectorExpr:
		return info.Uses[fun.Sel]
	}
	return nil
}

func isBuiltinCall(info *types.Info, call *ast.CallExpr) bool {
	_, ok := calleeObj(info, call).(*types.Builtin)
	return ok
}

func isBuiltin(info *types.Info, call *ast.CallExpr, name string) bool {
	b, ok := calleeObj(info, call).(*types.Builtin)
	return ok && b.Name() == name
}

func (f *fn) call(x *ast.CallExpr) (callText, error) {
	if x.Ellipsis.IsValid() {
		return callText{}, refuseAt(x.Pos(), gapVariadic, "spreading a slice into a variadic parameter: Buzz has no variadic parameter")
	}
	fun := ast.Unparen(x.Fun)
	switch fn := fun.(type) {
	case *ast.IndexExpr, *ast.IndexListExpr:
		return callText{}, refuseAt(x.Pos(), gapGeneric, "calling an instantiated generic: buzzgen does not lower Go generics yet")
	case *ast.Ident:
		if obj, ok := f.info.Uses[fn].(*types.Func); ok {
			if c, mapped, err := f.mappedCall(x, obj, nil); mapped {
				return c, err
			}
			return f.funcCall(x, obj, ident(fn.Name))
		}
	case *ast.SelectorExpr:
		if id, ok := fn.X.(*ast.Ident); ok {
			if pn, ok := f.info.Uses[id].(*types.PkgName); ok {
				pkg := pn.Imported()
				if obj, ok := f.info.Uses[fn.Sel].(*types.Func); ok {
					if c, mapped, err := f.mappedCall(x, obj, nil); mapped {
						return c, err
					}
				}
				if _, generated := f.u.g.paths[pkg]; !generated {
					return f.stdCall(pkg.Path(), fn.Sel.Name, x)
				}
				obj, ok := f.info.Uses[fn.Sel].(*types.Func)
				if !ok {
					break
				}
				return f.funcCall(x, obj, f.u.alias(pkg)+`\`+ident(fn.Sel.Name))
			}
		}
		if sel := f.info.Selections[fn]; sel != nil && sel.Kind() == types.MethodVal {
			return f.methodCall(x, fn, sel)
		}
	}
	// A call of a function value: its parameters are labeled p0, p1, ...
	sig, ok := f.exprType(x.Fun).Underlying().(*types.Signature)
	if !ok {
		return callText{}, refuseAt(x.Pos(), gapExpression, "call of %s", f.exprType(x.Fun))
	}
	callee, err := f.deref(x.Fun)
	if err != nil {
		return callText{}, err
	}
	if _, isLit := fun.(*ast.FuncLit); isLit {
		return callText{}, refuseAt(x.Pos(), gapExpression, "calling a func literal where it is written: bind it to a variable first")
	}
	names := make([]string, sig.Params().Len())
	for i := range names {
		names[i] = fmt.Sprintf("p%d", i)
	}
	return f.finishCall(x, sig, callee, names)
}

// mappedCall lowers a call the registry maps to Buzz that already exists.
// recv is a method call's receiver. mapped is false when nothing maps obj.
func (f *fn) mappedCall(x *ast.CallExpr, obj *types.Func, recv ast.Expr) (c callText, mapped bool, err error) {
	call, ok := f.u.g.r.mapCall(obj)
	if !ok {
		return callText{}, false, nil
	}
	// The call's own type is the instantiated one where obj is generic. A
	// call the core writes itself has none, and reads the signature.
	results := obj.Signature().Results()
	switch t := f.exprType(x).(type) {
	case nil:
	case *types.Tuple:
		results = t
	default:
		results = types.NewTuple(types.NewVar(token.NoPos, nil, "", t))
	}
	rule, err := lowerResults(results, f.typeOptions())
	if err != nil {
		return callText{}, true, err
	}
	code := call.Expr
	for i := len(x.Args); i >= 1; i-- {
		v, err := f.expr(x.Args[i-1])
		if err != nil {
			return callText{}, true, err
		}
		code = strings.ReplaceAll(code, fmt.Sprintf("$%d", i), paren(v))
	}
	if recv != nil {
		v, err := f.deref(recv)
		if err != nil {
			return callText{}, true, err
		}
		code = strings.ReplaceAll(code, "$0", paren(v))
	}
	if call.Import != "" {
		f.u.modules[call.Import] = true
	}
	return callText{code: code, rule: rule}, true, nil
}

func (f *fn) funcCall(x *ast.CallExpr, obj *types.Func, name string) (callText, error) {
	if err := f.u.g.refusedErr(obj); err != nil {
		return callText{}, refuseAt(x.Pos(), gapRefusedCallee, "%v", err)
	}
	sig := obj.Signature()
	if sig.TypeParams().Len() > 0 {
		return callText{}, refuseAt(x.Pos(), gapGeneric, "calling generic %s: buzzgen does not lower Go generics yet", obj.Name())
	}
	if sig.Variadic() {
		return callText{}, refuseAt(x.Pos(), gapVariadic, "calling variadic %s: Buzz has no variadic parameter", obj.Name())
	}
	return f.finishCall(x, sig, name, paramNames(sig))
}

func (f *fn) methodCall(x *ast.CallExpr, fun *ast.SelectorExpr, sel *types.Selection) (callText, error) {
	return f.callMethod(x, fun.X, sel.Obj().(*types.Func), sel.Recv())
}

// callMethod lowers a call of m on recv, whose type is recvT. x carries the
// arguments and the position.
func (f *fn) callMethod(x *ast.CallExpr, recv ast.Expr, m *types.Func, recvT types.Type) (callText, error) {
	if types.IsInterface(recvT) {
		if m.Name() == "Error" && m.Pkg() == nil {
			v, err := f.expr(recv)
			if err != nil {
				return callText{}, err
			}
			f.u.support = true
			return callText{code: supportName + `\text(` + v + ")", rule: resultRule{Type: "str"}}, nil
		}
		return callText{}, refuseAt(x.Pos(), gapInterfaceType, "call of %s through interface %s: gopherbuzz's is and as? never match a protocol, so there is nothing to dispatch on", m.Name(), recvT)
	}
	if m.Pkg() == nil {
		return callText{}, refuseAt(x.Pos(), gapExpression, "call of builtin method %s", m.Name())
	}
	if c, mapped, err := f.mappedCall(x, m, recv); mapped {
		return c, err
	}
	if GoName(m) == "strings.Builder."+m.Name() {
		return f.builderCall(x, recv, m.Name())
	}
	if _, generated := f.u.g.paths[m.Pkg()]; !generated {
		return callText{}, foreign(x.Pos(), m.Pkg().Path(), recvTypeName(m.Signature().Recv().Type())+"."+m.Name())
	}
	if err := f.u.g.refusedErr(m.Origin()); err != nil {
		return callText{}, refuseAt(x.Pos(), gapRefusedCallee, "%v", err)
	}
	sig := m.Signature()
	if sig.Variadic() {
		return callText{}, refuseAt(x.Pos(), gapVariadic, "calling variadic %s: Buzz has no variadic parameter", m.Name())
	}
	if !isStructValue(derefType(sig.Recv().Type())) {
		return f.callFreeMethod(x, recv, m)
	}
	if _, ptr := sig.Recv().Type().(*types.Pointer); ptr && !f.place(recv) {
		return callText{}, refuseAt(x.Pos(), gapValueCopy, "calling pointer method %s on a struct value that is a copy in Go: the Buzz object would be shared", m.Name())
	}
	base, err := f.deref(recv)
	if err != nil {
		return callText{}, err
	}
	return f.finishCall(x, sig, base+"."+ident(m.Name()), paramNames(sig))
}

// builderWrites are the strings.Builder methods that change the text.
var builderWrites = map[string]bool{"WriteString": true, "WriteByte": true, "WriteRune": true, "Write": true, "Reset": true, "Grow": true}

// builderCall lowers a strings.Builder method. A builder is the str it is
// building, so a write assigns the longer text back.
func (f *fn) builderCall(x *ast.CallExpr, recv ast.Expr, method string) (callText, error) {
	b, err := f.expr(recv)
	if err != nil {
		return callText{}, err
	}
	args, err := f.exprs(x.Args)
	if err != nil {
		return callText{}, err
	}
	void := resultRule{Type: "void"}
	switch method {
	case "WriteString":
		return callText{code: b + " = " + b + " + " + paren(args[0]), rule: void}, nil
	case "WriteByte":
		return callText{code: b + " = " + b + ` + std\char(` + args[0] + ")", rule: void}, nil
	case "Reset":
		return callText{code: b + ` = ""`, rule: void}, nil
	case "Len":
		return callText{code: paren(b) + ".len()", rule: resultRule{Type: "int"}}, nil
	case "String":
		return callText{code: b, rule: resultRule{Type: "str"}}, nil
	}
	return callText{}, refuseAt(x.Pos(), stdGap("strings"), "strings.Builder.%s: buzzgen lowers WriteString, WriteByte, Reset, Len and String", method)
}

func derefType(t types.Type) types.Type {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		return p.Elem()
	}
	return t
}

// callFreeMethod calls a method on a named scalar or an enum, which lowers
// to a function taking the receiver first.
func (f *fn) callFreeMethod(x *ast.CallExpr, recv ast.Expr, m *types.Func) (callText, error) {
	sig := m.Signature()
	rule, err := lowerResults(sig.Results(), f.typeOptions())
	if err != nil {
		return callText{}, err
	}
	name := freeMethodName(m)
	if m.Pkg() != f.u.pkg.Types {
		name = f.u.alias(m.Pkg()) + `\` + name
	}
	self, err := f.expr(recv)
	if err != nil {
		return callText{}, err
	}
	names := paramNames(sig)
	rest, err := f.args(x, sig, names)
	if err != nil {
		return callText{}, err
	}
	if rest != "" {
		rest = ", " + names[0] + ": " + rest
	}
	return callText{code: name + "(" + self + rest + ")", rule: rule}, nil
}

func (f *fn) finishCall(x *ast.CallExpr, sig *types.Signature, callee string, names []string) (callText, error) {
	rule, err := lowerResults(sig.Results(), f.typeOptions())
	if err != nil {
		return callText{}, err
	}
	args, err := f.args(x, sig, names)
	if err != nil {
		return callText{}, err
	}
	return callText{code: callee + "(" + args + ")", rule: rule}, nil
}

// args lowers a call's arguments. Buzz labels every argument after the
// first with its parameter's name.
func (f *fn) args(x *ast.CallExpr, sig *types.Signature, names []string) (string, error) {
	var parts []string
	for i, arg := range x.Args {
		pt := sig.Params().At(i).Type()
		_, ptr := types.Unalias(pt).(*types.Pointer)
		if ptr && isNil(f.info, arg) {
			return "", refuseAt(arg.Pos(), gapNilParam, "nil for pointer parameter %s: Buzz refuses a nullable mutable parameter, since it would default to null", names[i])
		}
		var v string
		var err error
		if ptr {
			v, err = f.deref(arg)
		} else {
			v, err = f.element(arg, pt)
		}
		if err != nil {
			return "", err
		}
		if i > 0 {
			v = names[i] + ": " + v
		}
		parts = append(parts, v)
	}
	return strings.Join(parts, ", "), nil
}

func (f *fn) builtinExpr(x *ast.CallExpr) (string, error) {
	name := calleeObj(f.info, x).Name()
	switch name {
	case "len":
		v, err := f.deref(x.Args[0])
		if err != nil {
			return "", err
		}
		return paren(v) + ".len()", nil
	case "make":
		bt, err := f.buzzType(f.exprType(x))
		if err != nil {
			return "", err
		}
		if _, isSlice := f.exprType(x).Underlying().(*types.Slice); isSlice && len(x.Args) > 1 {
			if tv := f.info.Types[x.Args[1]]; tv.Value == nil || constant.Sign(tv.Value) != 0 {
				return "", refuseAt(x.Pos(), gapExpression, "make with a length: Go fills it with zeros, and a Buzz list starts empty")
			}
		}
		if _, isChan := f.exprType(x).Underlying().(*types.Chan); isChan {
			return "", refuseAt(x.Pos(), gapChannel, "make(chan): Buzz has no channel")
		}
		return bt.Zero, nil
	case "new":
		bt, err := f.buzzType(f.exprType(x).(*types.Pointer).Elem())
		if err != nil {
			return "", err
		}
		if !bt.Object {
			return "", refuseAt(x.Pos(), gapAddressOf, "new of a non-object: Buzz has no pointer")
		}
		return bt.Zero, nil
	case "min", "max":
		if len(x.Args) != 2 || !pure(x.Args[0]) || !pure(x.Args[1]) {
			return "", refuseAt(x.Pos(), gapExpression, "%s of other than two plain operands: each is read twice", name)
		}
		a, err := f.expr(x.Args[0])
		if err != nil {
			return "", err
		}
		b, err := f.expr(x.Args[1])
		if err != nil {
			return "", err
		}
		op := "<"
		if name == "max" {
			op = ">"
		}
		return fmt.Sprintf("(if (%s %s %s) %s else %s)", a, op, b, a, b), nil
	case "append":
		return "", refuseAt(x.Pos(), gapExpression, "append whose result is not assigned back to its first argument: Go may copy, Buzz appends in place")
	case "cap":
		return "", refuseAt(x.Pos(), gapExpression, "cap: Buzz lists have no capacity")
	}
	return "", refuseAt(x.Pos(), gapExpression, "builtin %s", name)
}

// pure reports an operand that reads the same twice: a name, a field or a
// literal.
func pure(e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident, *ast.BasicLit:
		return true
	case *ast.SelectorExpr:
		return pure(x.X)
	}
	return false
}

func (f *fn) builtinStmt(x *ast.CallExpr) (string, bool, error) {
	b, ok := calleeObj(f.info, x).(*types.Builtin)
	if !ok {
		return "", false, nil
	}
	switch b.Name() {
	case "delete":
		m, err := f.deref(x.Args[0])
		if err != nil {
			return "", true, err
		}
		k, err := f.expr(x.Args[1])
		if err != nil {
			return "", true, err
		}
		return m + ".remove(" + k + ");", true, nil
	case "panic":
		v, err := f.expr(x.Args[0])
		if err != nil {
			return "", true, err
		}
		if !isString(f.exprType(x.Args[0])) {
			f.u.support = true
			v = supportName + `\text(` + v + ")"
		}
		return `std\panic(` + v + ");", true, nil
	case "close":
		return "", true, refuseAt(x.Pos(), gapChannel, "close: Buzz has no channel")
	case "recover":
		return "", true, refuseAt(x.Pos(), gapPanic, "recover: a Buzz panic cannot be caught")
	}
	return "", true, refuseAt(x.Pos(), gapExpression, "builtin %s as a statement", b.Name())
}

// appendStmt lowers x = append(x, v...) to appends in place. Any other
// append is refused, since Go may copy where Buzz would not.
func (f *fn) appendStmt(lhs ast.Expr, call *ast.CallExpr) error {
	target, err := f.target(lhs)
	if err != nil {
		return err
	}
	base, err := f.deref(call.Args[0])
	if err != nil {
		return err
	}
	if id, ok := lhs.(*ast.Ident); ok && f.info.Defs[id] != nil {
		base = ""
	}
	if base != target {
		return refuseAt(call.Pos(), gapExpression, "append whose result is not assigned back to its first argument: Go may copy, Buzz appends in place")
	}
	rest := call.Args[1:]
	if call.Ellipsis.IsValid() {
		other, err := f.expr(rest[0])
		if err != nil {
			return err
		}
		item := f.temp("item")
		f.line("foreach (%s in %s) {", item, other)
		f.line("    %s.append(%s);", target, item)
		f.line("}")
		return nil
	}
	elem := f.exprType(call.Args[0]).Underlying().(*types.Slice).Elem()
	for _, v := range rest {
		val, err := f.element(v, elem)
		if err != nil {
			return err
		}
		f.line("%s.append(%s);", target, val)
	}
	return nil
}
