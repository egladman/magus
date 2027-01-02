package buzz

import (
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// funContext is the function whose body is being checked. Outside any function
// its signature is empty.
type funContext struct {
	sig *types.FuncType
	// want is the type expected of a returned value. It keeps the shape of an
	// `obj{ ... }` annotation, which sig.Ret erases.
	want types.Type
	// typeParams are the type parameters in reach.
	typeParams map[string]bool
	// scopeBase is the index of the function's own first scope.
	scopeBase int
}

// enterFunction opens the scope of a function body and returns the enclosing
// function, which leaveFunction takes back.
func (c *checker) enterFunction(sig *types.FuncType, retAnnot string) (outer funContext) {
	outer = c.fun
	c.fun = funContext{
		sig:        sig,
		want:       c.expectAnnot(retAnnot, sig.Ret),
		typeParams: outer.typeParams,
		scopeBase:  len(c.scopes),
	}
	c.pushScope()
	return outer
}

func (c *checker) leaveFunction(outer funContext) {
	c.popScope()
	c.fun = outer
}

// funDeclType is fd's signature. A missing annotation is Unknown, not any: what it
// leaves open is never reported.
func (c *checker) funDeclType(fd *ast.FunDecl) *types.FuncType {
	sig := &types.FuncType{
		Params:        make([]types.Type, len(fd.Params)),
		ParamNames:    fd.Params,
		ParamDefaults: fd.ParamDefaults,
		TypeParams:    fd.TypeParams,
		Ret:           types.Unknown,
		RetOptional:   strings.HasSuffix(fd.RetAnnot, "?"),
		Raises:        fd.ErrAnnot != "",
	}
	for i := range fd.Params {
		sig.Params[i] = types.Unknown
		if i < len(fd.ParamAnnots) && fd.ParamAnnots[i] != "" {
			sig.Params[i] = c.resolveAnnot(fd.ParamAnnots[i])
		}
	}
	if fd.RetAnnot != "" {
		sig.Ret = c.resolveAnnot(fd.RetAnnot)
	}
	if fd.YieldAnnot != "" {
		sig.Yield = c.resolveAnnot(fd.YieldAnnot)
	}
	return sig
}

func (c *checker) checkFunDecl(fd *ast.FunDecl) {
	sig := c.funDeclType(fd)
	// The first pass saw top-level functions only.
	c.define(fd.Name, sig, true)
	c.checkMainSig(fd, sig)
	if !fd.IsExtern {
		c.checkBody(fd, sig, nil)
	}
}

// checkBody checks the body of a function, or of a method when receiver is set. Only a
// function has its parameters' nullability and its missing return checked.
func (c *checker) checkBody(fd *ast.FunDecl, sig *types.FuncType, receiver *types.ObjectType) {
	outer := c.enterFunction(sig, fd.RetAnnot)
	if receiver == nil {
		c.fun.typeParams = nameSet(fd.TypeParams)
		c.define("this", types.Unknown, false)
	} else {
		c.define("this", receiver, false)
	}
	for i, name := range fd.Params {
		annot := ""
		if i < len(fd.ParamAnnots) {
			annot = fd.ParamAnnots[i]
		}
		if i < len(fd.ParamDefaults) && fd.ParamDefaults[i] != nil {
			c.inferExpected(fd.ParamDefaults[i], sig.Params[i])
			c.checkMutableDefault(fd.Pos, "parameter "+name, annot)
		}
		e := scopeEntry{typ: sig.Params[i]}
		if receiver == nil {
			e.optional = strings.HasSuffix(annot, "?")
			e.nonOptional = annot != "" && !e.optional && !dynamicType(e.typ)
		}
		c.bind(name, e)
	}
	c.checkStmts(fd.Body.Stmts)
	c.checkUnreachable(fd.Body)
	if receiver == nil {
		c.checkFunReturns(fd)
	}
	c.leaveFunction(outer)
}

func nameSet(names []string) map[string]bool {
	if len(names) == 0 {
		return nil
	}
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set
}

func (c *checker) inferFunExpr(v *ast.FunExpr) types.Type {
	sig := c.funDeclType(&ast.FunDecl{
		TypeParams: v.TypeParams, Params: v.Params, ParamAnnots: v.ParamAnnots, ParamDefaults: v.ParamDefaults,
		RetAnnot: v.RetAnnot, ErrAnnot: v.ErrAnnot, YieldAnnot: v.YieldAnnot,
	})
	outer := c.enterFunction(sig, v.RetAnnot)
	for i, name := range v.Params {
		c.define(name, sig.Params[i], false)
	}
	c.checkStmts(v.Body.Stmts)
	c.leaveFunction(outer)
	return sig
}

func (c *checker) checkReturn(v *ast.ReturnStmt) {
	if v.Value == nil {
		return
	}
	declared := c.fun.sig.Ret
	if declared == types.Void {
		c.errorf(v.Pos, "void function cannot return a value")
		return
	}
	got := c.inferExpected(v.Value, c.fun.want)
	if declared == nil || declared == types.Any {
		return
	}
	// A fiber's declared return is what it resolves to, not this statement's value.
	_, isFiber := declared.(*types.FibType)
	isFiber = isFiber || declared == types.Fib
	if !c.fun.sig.RetOptional && declared != types.Unknown {
		if name, isNull := c.possiblyNullName(v.Value); isNull {
			c.errorfc(ast.NodePos(v.Value), TypeMismatch, "return value may be null: %q is optional but this function declares a non-optional return", name)
		}
		if returnsNullLiteral(v.Value) && !isFiber && declared != types.Null && !hasErasedType(declared) {
			c.errorfc(ast.NodePos(v.Value), TypeMismatch, "return value is null but this function declares a non-optional > %s; declare > %s? to allow null", declared.TypeName(), declared.TypeName())
		}
	}
	if !isFiber && c.fun.sig.Yield == nil && !c.compat(got, declared) {
		c.errorfc(v.Pos, TypeMismatch, "return type mismatch: got %s, want %s", got.TypeName(), declared.TypeName())
	}
}

// checkFunReturns reports a function that promises a value and can fall off its
// end. A nullable return is met by falling through, which yields null.
func (c *checker) checkFunReturns(fd *ast.FunDecl) {
	if fd.RetAnnot == "" || fd.RetAnnot == "void" || strings.HasSuffix(fd.RetAnnot, "?") {
		return
	}
	if !terminatesForReturn(fd.Body) {
		c.errorf(fd.Pos, "missing return statement: %s declares %s but can fall through without returning", fd.Name, fd.RetAnnot)
	}
}

// checkReservedMethodSig holds the two methods the runtime itself calls to the
// shape it calls them with.
func (c *checker) checkReservedMethodSig(m *ast.FunDecl, sig *types.FuncType) {
	switch m.Name {
	case "collect":
		if len(sig.Params) != 0 || sig.Ret != types.Void {
			c.errorf(m.Pos, "expected `collect` method to be `fun collect() > void`")
		}
	case "toString":
		if len(sig.Params) != 0 || sig.Ret != types.Str {
			c.errorf(m.Pos, "expected `toString` method to be `fun toString() > str`")
		}
	}
}

// checkMainSig holds `main` to upstream's entry-point signature. Any list will do
// for its parameter: upstream's own message disagrees with what its runtime passes.
func (c *checker) checkMainSig(fd *ast.FunDecl, sig *types.FuncType) {
	if fd.Name != "main" {
		return
	}
	takesList := len(sig.Params) == 1
	if takesList {
		_, takesList = c.resolveType(sig.Params[0]).(*types.ListType)
	}
	switch {
	case len(sig.Params) > 0 && !takesList:
		c.errorf(fd.Pos, "expected `main` signature to be `fun main([args: [str]]) > void|int`")
	case sig.Ret != types.Void && sig.Ret != types.Int:
		c.errorf(fd.Pos, "expected `main` to return void or int, got %s", sig.Ret.TypeName())
	}
}

// checkMutableDefault reports a default on a slot of mutable type. A default is
// evaluated once, so every call or instance that omits it would share the value.
func (c *checker) checkMutableDefault(pos ast.Pos, slot, annot string) {
	if strings.HasPrefix(annot, "mut ") {
		c.errorf(pos, "%s declares a mutable type and cannot have a default value: it would be created once and shared", slot)
	}
}
