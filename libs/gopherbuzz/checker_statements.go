package buzz

import (
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

func (c *checker) checkStmts(stmts []ast.Node) {
	for _, s := range stmts {
		c.checkStmt(s)
	}
}

// checkStmt checks one statement. An import, namespace or enum was collected
// before any statement was checked.
func (c *checker) checkStmt(n ast.Node) {
	switch v := n.(type) {
	case *ast.DeclStmt:
		c.checkDecl(v)
	case *ast.AssignStmt:
		c.checkAssign(v)
	case *ast.ExprStmt:
		c.flagDiscardedValue(v, c.infer(v.Expr))
	case *ast.ReturnStmt:
		c.checkReturn(v)
	case *ast.BlockStmt:
		c.pushScope()
		c.checkStmts(v.Stmts)
		c.popScope()
	case *ast.IfStmt:
		c.checkIf(v)
	case *ast.WhileStmt:
		c.checkCondition("while", v.Cond, c.infer(v.Cond))
		c.checkLoopBody(v.Body)
	case *ast.DoStmt:
		c.checkLoopBody(v.Body)
		c.checkCondition("do-until", v.Cond, c.infer(v.Cond))
	case *ast.ForStmt:
		c.checkForLoop(v)
	case *ast.ForEachStmt:
		c.checkForEach(v)
	case *ast.FunDecl:
		c.checkFunDecl(v)
	case *ast.TestDecl:
		// The runner reports what a test raises, so a test needs no catch of its own.
		c.checkCaught(v.Body)
	case *ast.ObjectDecl:
		c.checkObjectDecl(v)
	case *ast.TryStmt:
		c.checkTry(v)
	case *ast.ThrowStmt:
		// Upstream also wants the enclosing function to declare the throw. Spells and
		// scripts throw without it, so only a call to a raising function is held to that.
		c.infer(v.Value)
	case *ast.OutStmt:
		c.infer(v.Value)
	}
}

// checkBlock checks b in a scope of its own.
func (c *checker) checkBlock(b *ast.BlockStmt) {
	c.pushScope()
	c.checkStmts(b.Stmts)
	c.checkUnreachable(b)
	c.popScope()
}

// checkCaught checks a block whose raises are handled.
func (c *checker) checkCaught(b *ast.BlockStmt) {
	c.catchDepth++
	c.checkBlock(b)
	c.catchDepth--
}

func (c *checker) checkLoopBody(b *ast.BlockStmt) {
	c.enterLoop()
	c.checkBlock(b)
	c.leaveLoop()
}

// checkCondition reports the condition of form, already typed got, when it is not
// a bool.
func (c *checker) checkCondition(form string, cond ast.Node, got types.Type) {
	if got != types.Bool && !dynamicType(got) {
		c.errorfc(ast.NodePos(cond), NonBoolCondition, "%s condition must be bool, got %s", form, got.TypeName())
	}
}

func (c *checker) checkIf(v *ast.IfStmt) {
	cond := c.infer(v.Cond)
	if v.BindName == "" {
		c.checkCondition("if", v.Cond, cond)
		c.checkBlock(v.Then)
	} else {
		// `if (opt -> name)` binds opt's value. Types erase optionality, so the
		// condition's type is the name's.
		c.pushScope()
		c.define(v.BindName, cond, false)
		c.checkStmts(v.Then.Stmts)
		c.popScope()
	}
	if v.Else != nil {
		c.checkStmt(v.Else)
	}
}

func (c *checker) checkForLoop(v *ast.ForStmt) {
	c.pushScope()
	c.checkStmts(v.Init)
	if v.Cond != nil {
		c.checkCondition("for", v.Cond, c.infer(v.Cond))
	}
	// Post runs every pass, so it is checked inside the loop.
	c.enterForLoop()
	c.checkStmts(v.Post)
	c.checkStmts(v.Body.Stmts)
	c.leaveLoop()
	c.popScope()
}

func (c *checker) checkForEach(v *ast.ForEachStmt) {
	c.enterLoop()
	key, val := iterated(c.infer(v.Iter))
	c.pushScope()
	c.define(v.ValName, val, false)
	if v.KeyName != "" {
		c.define(v.KeyName, key, false)
	}
	c.checkStmts(v.Body.Stmts)
	c.popScope()
	c.leaveLoop()
}

// iterated is what a foreach over t binds. A fiber gives each value it yields.
func iterated(t types.Type) (key, val types.Type) {
	switch it := t.(type) {
	case *types.ListType:
		return types.Int, it.Elem
	case *types.MapType:
		return it.Key, it.Val
	case *types.FibType:
		return types.Int, it.Yield
	}
	if t == types.Rng {
		return types.Int, types.Int
	}
	return types.Unknown, types.Unknown
}

func (c *checker) checkTry(v *ast.TryStmt) {
	c.checkCaught(v.Body)
	for _, clause := range v.Catches {
		caught := types.Any
		if clause.TypeName != "" {
			caught = c.resolveAnnot(clause.TypeName)
		}
		c.pushScope()
		c.define(clause.ErrName, caught, false)
		c.checkStmts(clause.Body.Stmts)
		c.popScope()
	}
}

func (c *checker) checkDecl(v *ast.DeclStmt) {
	// The annotation comes first: it tells `final c: Suit = .one` which enum `.one` is.
	var declared types.Type
	if v.TypeAnnot != "" {
		declared = c.resolveAnnot(v.TypeAnnot)
	}
	typ := c.inferExpected(v.Value, c.expectAnnot(v.TypeAnnot, declared))
	if declared != nil {
		c.checkDeclValue(v, typ, declared)
		typ = declared
	}
	v.Sized = c.sizedKind(typ)
	c.checkShadowing(v)
	c.bind(v.Name, c.declEntry(v, typ))
}

func (c *checker) checkDeclValue(v *ast.DeclStmt, got, declared types.Type) {
	if !c.compat(got, declared) {
		c.errorfc(v.Pos, TypeMismatch, "cannot assign %s to %s variable %q%s",
			got.TypeName(), declared.TypeName(), v.Name, c.convertHint(got, declared))
		return
	}
	if isNullable(v.TypeAnnot) || dynamicType(declared) {
		return
	}
	if what, isNull := c.possiblyNullName(v.Value); isNull {
		c.errorfc(v.Pos, TypeMismatch, "cannot assign optional %s to non-optional %s variable %q", what, declared.TypeName(), v.Name)
	}
}

// declEntry is the scope entry v makes. Only a local's use is tracked, since a
// function body may use a global at any time.
func (c *checker) declEntry(v *ast.DeclStmt, typ types.Type) scopeEntry {
	local, nullable := !c.atTopLevel(), strings.HasSuffix(v.TypeAnnot, "?")
	e := scopeEntry{
		typ: typ, isConst: v.IsConst, pos: v.Pos, name: v.Name,
		tracked:  local && !strings.HasPrefix(v.Name, "_"),
		optional: local && nullable,
	}
	if v.Name == "_" {
		return e // the discard name, which nothing can read or assign
	}
	e.varDecl = local && !v.IsConst
	e.nonOptional = isScalarLiteral(v.Value) || v.TypeAnnot != "" && !nullable && !dynamicType(typ)
	if lit, ok := v.Value.(*ast.ObjectLit); ok {
		e.immutableObj = v.IsConst && !lit.Mut && v.TypeAnnot == "" && !c.foreignStructs[lit.TypeName]
	}
	return e
}

func isScalarLiteral(n ast.Node) bool {
	switch n.(type) {
	case *ast.IntLit, *ast.FloatLit, *ast.StringLit, *ast.BoolLit:
		return true
	}
	return false
}

func (c *checker) checkAssign(v *ast.AssignStmt) {
	c.flagLoopAccumulation(v)
	id, isName := v.Target.(*ast.IdentExpr)
	if !isName {
		c.checkSlotAssign(v)
		return
	}
	if id.Name == "_" {
		c.infer(v.Value)
		return
	}
	e, found := c.lookup(id.Name)
	if found && !e.isConst {
		c.checkVarAssign(v, id.Name, e)
		return
	}
	if found {
		c.errorf(id.Pos, "cannot assign to final %q", id.Name)
	}
	c.checkSlotAssign(v)
}

func (c *checker) checkVarAssign(v *ast.AssignStmt, name string, e scopeEntry) {
	c.mark(name, useAssigned)
	got := c.inferExpected(v.Value, e.typ)
	if !c.compat(got, e.typ) {
		c.errorfc(v.Pos, TypeMismatch, "cannot assign %s to %s%s", got.TypeName(), e.typ.TypeName(), c.convertHint(got, e.typ))
		return
	}
	if !e.nonOptional || e.optional {
		return
	}
	if what, isNull := c.possiblyNullName(v.Value); isNull {
		c.errorfc(v.Pos, TypeMismatch, "cannot assign optional %s to non-optional %q", what, name)
	}
}

// checkSlotAssign checks a write to a field or an element. Writing through a name
// is a use that justifies its `var`, as upstream has it.
func (c *checker) checkSlotAssign(v *ast.AssignStmt) {
	if root := rootIdentName(v.Target); root != "" {
		c.mark(root, useAssigned)
	}
	var container, want types.Type
	if index, ok := v.Target.(*ast.IndexExpr); ok {
		var key types.Type
		container, key, want = c.inferIndexParts(index)
		c.checkMapKeyWrite(index, container, key)
	} else {
		want = c.infer(v.Target)
	}
	want = c.resolveType(want)
	got := c.inferExpected(v.Value, want)
	c.checkImmutableWrite(v.Target)
	if elemFits(got, want) {
		return
	}
	switch t := v.Target.(type) {
	case *ast.MemberExpr:
		c.errorfc(v.Pos, TypeMismatch, "cannot assign %s to field %q of type %s", got.TypeName(), t.Name, want.TypeName())
	case *ast.IndexExpr:
		slot := "an element"
		if _, isMap := container.(*types.MapType); isMap {
			slot = "a value"
		}
		c.errorfc(v.Pos, TypeMismatch, "cannot assign %s to %s of %s", got.TypeName(), slot, container.TypeName())
	}
}

func (c *checker) checkMapKeyWrite(v *ast.IndexExpr, container, key types.Type) {
	m, isMap := container.(*types.MapType)
	if isMap && !elemFits(key, c.resolveType(m.Key)) {
		c.errorfc(ast.NodePos(v.Index), TypeMismatch, "cannot use %s as a key of %s", key.TypeName(), m.TypeName())
	}
}

// checkImmutableWrite reports a write through a name whose map or object was
// declared without `mut`.
func (c *checker) checkImmutableWrite(target ast.Node) {
	switch t := target.(type) {
	case *ast.IndexExpr:
		name, e := c.namedEntry(t.Object)
		if m, isMap := e.typ.(*types.MapType); isMap && !m.Mut {
			c.errorfc(t.Pos, ImmutableWrite, "cannot mutate immutable map %q: declare it with `mut` to write a key", name)
		}
	case *ast.MemberExpr:
		if name, e := c.namedEntry(t.Object); e.immutableObj {
			c.errorfc(t.Pos, ImmutableWrite, "cannot mutate immutable object %q: declare it with `mut` to write field %q", name, t.Name)
		}
	}
}

// namedEntry is the scope entry n names, or the zero entry when n is not a name
// in scope.
func (c *checker) namedEntry(n ast.Node) (string, scopeEntry) {
	id, ok := n.(*ast.IdentExpr)
	if !ok {
		return "", scopeEntry{}
	}
	e, _ := c.lookup(id.Name)
	return id.Name, e
}

// rootIdentName is the name a chain of members and indexes starts from, or "".
func rootIdentName(target ast.Node) string {
	for {
		switch t := target.(type) {
		case *ast.IdentExpr:
			return t.Name
		case *ast.MemberExpr:
			target = t.Object
		case *ast.IndexExpr:
			target = t.Object
		default:
			return ""
		}
	}
}

// flagDiscardedValue warns on a statement whose value nothing reads.
func (c *checker) flagDiscardedValue(v *ast.ExprStmt, t types.Type) {
	switch t {
	case nil, types.Void, types.Null, types.Unknown:
		return
	}
	c.warnfc(v.Pos, DiscardedValue, "discarded value of type `%s`", t.TypeName())
}
