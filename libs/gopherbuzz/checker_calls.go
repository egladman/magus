package buzz

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

func (c *checker) inferCall(v *ast.CallExpr) types.Type {
	if target := c.conversionTarget(v.Callee); target != nil {
		return c.inferConversion(v, target)
	}
	if id, ok := v.Callee.(*ast.IdentExpr); ok {
		if _, defined := c.lookup(id.Name); !defined && !c.private[id.Name] {
			c.undefinedCall(id.Pos, id.Name, v.Args)
			c.nameUnlabeled(v, nil)
			c.inferAll(v.Args)
			return types.Unknown
		}
	}
	callee := c.infer(v.Callee)
	if enum, isEnum := c.resolveType(callee).(*types.EnumType); isEnum && len(enum.Cases) > 0 {
		c.inferAll(v.Args)
		if len(v.Args) != 1 {
			c.errorfc(v.Pos, ArgumentError, "%s(value) takes exactly one value, got %d", enum.Name, len(v.Args))
		}
		return enum
	}
	if sig, ok := callee.(*types.FuncType); ok {
		return c.inferTypedCall(v, sig)
	}
	return c.inferUntypedCall(v, callee)
}

// inferUntypedCall checks a call whose callee has no signature. Its labels cannot
// be matched, so the arguments pass in written order.
func (c *checker) inferUntypedCall(v *ast.CallExpr, callee types.Type) types.Type {
	c.nameUnlabeled(v, nil)
	v.ArgNames = nil
	// Only a plain name: a builtin method's callee is typed by its result.
	if _, isName := v.Callee.(*ast.IdentExpr); isName && knownUncallable(callee) {
		c.errorfc(v.Pos, TypeMismatch, "%s is not callable", callee.TypeName())
	}
	for i, arg := range v.Args {
		c.inferBuiltinArg(v, i, arg)
	}
	if v.TypeArg != "" {
		return c.hintedResult(v)
	}
	return types.Unknown
}

func knownUncallable(t types.Type) bool {
	switch t.(type) {
	case *types.PrimitiveType:
		return !dynamicType(t)
	case *types.ListType, *types.MapType:
		return true
	}
	return false
}

func (c *checker) inferTypedCall(v *ast.CallExpr, sig *types.FuncType) types.Type {
	if sig.RetOptional {
		switch callee := v.Callee.(type) {
		case *ast.IdentExpr:
			c.markOptional(v, callee.Name+"()")
		case *ast.MemberExpr:
			c.markOptional(v, memberText(callee)+"()")
		}
	}
	c.checkEffects(v.Pos, sig)
	resolved := c.resolveNamedArgs(v, sig)
	bound := newTypeBinding(sig.TypeParams)
	for i, arg := range v.Args {
		if i < len(sig.Params) {
			bound.bind(sig.Params[i], c.inferArg(sig, i, arg, resolved))
		} else {
			c.inferBuiltinArg(v, i, arg)
		}
	}
	if v.TypeArg != "" {
		if len(sig.TypeParams) > 0 && sig.Ret != nil {
			return c.explicitResult(v, sig)
		}
		return c.hintedResult(v)
	}
	c.checkArgCount(v.Pos, v, sig)
	if len(sig.TypeParams) > 0 && !c.embedded {
		c.errorfc(v.Pos, ArgumentError, "generic call requires explicit type arguments")
	}
	if sig.Ret == nil || sig.Ret == types.Void {
		return types.Void
	}
	if len(sig.TypeParams) > 0 {
		return types.Substitute(sig.Ret, bound.args)
	}
	return sig.Ret
}

// checkEffects reports a raise or a yield the enclosing function does not declare.
// Its callers would have no way to know of either.
func (c *checker) checkEffects(pos ast.Pos, sig *types.FuncType) {
	if sig.Raises && !c.fun.sig.Raises && c.catchDepth == 0 {
		c.errorfc(pos, UnhandledRaise, "call may raise but is neither declared with !> nor caught")
	}
	if sig.Yield == nil {
		return
	}
	declared := c.fun.sig.Yield
	if declared == nil {
		c.errorfc(pos, TypeMismatch, "call to a yielding function must be declared with *> %s or wrapped in a fiber (&call)", sig.Yield.TypeName())
	} else if !c.compat(sig.Yield, declared) {
		c.errorfc(pos, TypeMismatch, "yield type mismatch: callee yields %s, enclosing function declares %s", sig.Yield.TypeName(), declared.TypeName())
	}
}

func (c *checker) checkArgCount(pos ast.Pos, v *ast.CallExpr, sig *types.FuncType) {
	if !sig.Variadic && len(v.Args) != len(sig.Params) {
		c.errorfc(pos, ArgumentError, "wrong argument count: got %d, want %d", len(v.Args), len(sig.Params))
	}
}

// explicitResult is sig's return with the call's `::<...>` filled in. Passing an
// enclosing function's own type parameter says nothing, so that is Unknown.
func (c *checker) explicitResult(v *ast.CallExpr, sig *types.FuncType) types.Type {
	args := c.literalTypeArgs(v.TypeArg)
	if len(args) != len(sig.TypeParams) {
		c.errorfc(v.Pos, ArgumentError, "wrong type argument count: got %d, want %d", len(args), len(sig.TypeParams))
		return types.Unknown
	}
	subst := make(map[string]types.Type, len(args))
	for i, name := range sig.TypeParams {
		if isUntold(args[i]) {
			return types.Unknown
		}
		subst[name] = args[i]
	}
	return types.Substitute(sig.Ret, subst)
}

// hintedResult types a call by the `::<T>` on a callee that declares no type
// parameters, such as a host function.
func (c *checker) hintedResult(v *ast.CallExpr) types.Type {
	t := c.resolveAnnot(v.TypeArg)
	if isUntold(t) {
		return types.Unknown
	}
	// A collection's map takes the type of an element, not of the result.
	if m, ok := v.Callee.(*ast.MemberExpr); ok && m.Name == "map" {
		switch c.builtinRecv[m].(type) {
		case *types.ListType:
			return &types.ListType{Elem: t}
		case *types.MapType:
			return types.Unknown
		}
	}
	return t
}

// isUntold reports whether a type argument names nothing the checker knows.
func isUntold(t types.Type) bool {
	_, erased := t.(*types.NamedType)
	return erased || t == types.Unknown
}

// typeBinding is what the arguments of a generic call say its type parameters are.
type typeBinding struct {
	params []string
	args   map[string]types.Type
}

func newTypeBinding(params []string) typeBinding {
	if len(params) == 0 {
		return typeBinding{}
	}
	return typeBinding{params: params, args: make(map[string]types.Type, len(params))}
}

// bind matches a parameter's type against its argument's. The first argument to
// settle a type parameter wins.
func (b typeBinding) bind(want, got types.Type) {
	if len(b.params) == 0 {
		return
	}
	switch w := want.(type) {
	case *types.NamedType:
		if len(w.Args) == 0 && slices.Contains(b.params, w.Name) {
			if _, bound := b.args[w.Name]; !bound && !hasErasedType(got) && !dynamicType(got) && got != types.Null {
				b.args[w.Name] = got
			}
			return
		}
		switch g := got.(type) {
		case *types.NamedType:
			b.bindArgs(w.Name, g.Name, w.Args, g.Args)
		case *types.ObjectType:
			b.bindArgs(w.Name, g.Name, w.Args, g.Args)
		}
	case *types.ObjectType:
		if g, ok := got.(*types.ObjectType); ok {
			b.bindArgs(w.Name, g.Name, w.Args, g.Args)
		}
	case *types.ListType:
		if g, ok := got.(*types.ListType); ok {
			b.bind(w.Elem, g.Elem)
		}
	case *types.MapType:
		if g, ok := got.(*types.MapType); ok {
			b.bind(w.Key, g.Key)
			b.bind(w.Val, g.Val)
		}
	}
}

// bindArgs matches the type arguments of two types of one name.
func (b typeBinding) bindArgs(wantName, gotName string, want, got []types.Type) {
	if wantName != gotName {
		return
	}
	for i := range min(len(want), len(got)) {
		b.bind(want[i], got[i])
	}
}

// inferArg infers an argument against its parameter. resolved is false when the
// labels did not match, so that one mistake is not reported twice.
func (c *checker) inferArg(sig *types.FuncType, i int, arg ast.Node, resolved bool) types.Type {
	want := c.resolveType(sig.Params[i])
	got := c.inferExpected(arg, want)
	if resolved {
		c.checkArgType(sig, i, arg, got, want)
	}
	return got
}

// checkArgType reports an argument that does not fit. A default filled in for the
// caller is the declaration's own node, and is checked there.
func (c *checker) checkArgType(sig *types.FuncType, i int, arg ast.Node, got, want types.Type) {
	if def := paramDefault(sig, i); def != nil && def == arg {
		return
	}
	if hasErasedType(want) || hasErasedType(got) || c.compat(got, want) {
		return
	}
	slot := fmt.Sprintf("argument %d", i+1)
	if i < len(sig.ParamNames) && sig.ParamNames[i] != "" {
		slot = fmt.Sprintf("argument %q", sig.ParamNames[i])
	}
	c.errorfc(ast.NodePos(arg), TypeMismatch, "cannot pass %s as %s of type %s", got.TypeName(), slot, want.TypeName())
}

// inferBuiltinArg infers an argument no signature covers. A builtin collection or
// string method may still say what it takes.
func (c *checker) inferBuiltinArg(v *ast.CallExpr, i int, arg ast.Node) {
	m, ok := v.Callee.(*ast.MemberExpr)
	if !ok {
		c.infer(arg)
		return
	}
	receiver := c.builtinRecv[m]
	want := builtinArgType(receiver, m.Name, i)
	if want == nil {
		got := c.infer(arg)
		// indexOf matches by ==, so a plain value never finds an enum.
		if list, isList := receiver.(*types.ListType); isList && m.Name == "indexOf" && i == 0 {
			c.checkEnumEquality(v.Pos, "indexOf", c.resolveType(list.Elem), got)
		}
		return
	}
	want = c.resolveType(want)
	got := c.inferExpected(arg, want)
	if m.Name != "append" && m.Name != "insert" {
		c.checkEnumForString(arg, i, got, want)
		return
	}
	if !elemFits(got, want) {
		c.errorfc(ast.NodePos(arg), TypeMismatch, "cannot pass %s as argument %d of %s on %s, which takes %s",
			got.TypeName(), i+1, m.Name, receiver.TypeName(), want.TypeName())
	}
}

// resolveNamedArgs puts v's arguments in declaration order and fills in defaults.
// It reports whether every argument found its parameter.
func (c *checker) resolveNamedArgs(v *ast.CallExpr, sig *types.FuncType) bool {
	before := len(c.errors)
	c.nameUnlabeled(v, sig)
	bindTypeArgToName(v, sig)
	hasDefault := slices.ContainsFunc(sig.ParamDefaults, func(n ast.Node) bool { return n != nil })
	// With no names to match, as in a builtin or a variadic, written order stands.
	if (v.ArgNames != nil || hasDefault) && len(sig.ParamNames) > 0 && !sig.Variadic {
		c.fillSlots(v, sig)
	}
	v.ArgNames = nil
	return len(c.errors) == before
}

// fillSlots places each argument in its parameter's slot, and a default in each
// slot left over. It leaves v alone after an error.
func (c *checker) fillSlots(v *ast.CallExpr, sig *types.FuncType) {
	slots := make([]ast.Node, len(sig.ParamNames))
	positional := 0
	for i, arg := range v.Args {
		name := ""
		if i < len(v.ArgNames) {
			name = v.ArgNames[i]
		}
		slot := positional
		switch {
		case name != "":
			slot = slices.Index(sig.ParamNames, name)
			if slot < 0 {
				c.errorfc(v.Pos, ArgumentError, "unknown argument name %q (parameters are %s)", name, strings.Join(sig.ParamNames, ", "))
				return
			}
			if slots[slot] != nil {
				c.errorfc(v.Pos, ArgumentError, "argument %q given more than once", name)
				return
			}
		case positional < i:
			c.errorfc(v.Pos, ArgumentError, "positional argument after named argument")
			return
		case positional >= len(slots):
			c.errorfc(v.Pos, ArgumentError, "wrong argument count: got %d, want %d", len(v.Args), len(slots))
			return
		default:
			positional++
		}
		slots[slot] = arg
	}
	for i, filled := range slots {
		if filled != nil {
			continue
		}
		if slots[i] = paramDefault(sig, i); slots[i] == nil {
			c.errorfc(v.Pos, ArgumentError, "missing argument %q", sig.ParamNames[i])
			return
		}
	}
	v.Args = slots
}

// paramDefault is the default of sig's parameter i, or nil.
func paramDefault(sig *types.FuncType, i int) ast.Node {
	if i < len(sig.ParamDefaults) {
		return sig.ParamDefaults[i]
	}
	return nil
}

// bindTypeArgToName passes `f::<T>()` as f's `typeName: str` parameter, which is
// how a host function learns T. A caller that wrote the argument wins.
func bindTypeArgToName(v *ast.CallExpr, sig *types.FuncType) {
	const param = "typeName"
	slot := slices.Index(sig.ParamNames, param)
	if v.TypeArg == "" || slot < 0 || slot >= len(sig.Params) || sig.Params[slot] != types.Str {
		return
	}
	if slices.Contains(v.ArgNames, param) || v.ArgNames == nil && slot < len(v.Args) {
		return
	}
	if v.ArgNames == nil {
		v.ArgNames = make([]string, len(v.Args))
	}
	v.Args = append(v.Args, &ast.StringLit{Pos: v.Pos, Val: v.TypeArg})
	v.ArgNames = append(v.ArgNames, param)
}
