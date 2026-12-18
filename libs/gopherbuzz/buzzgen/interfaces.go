package buzzgen

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
)

// A Go interface lowers to a protocol, which each pointer implementer a
// conversion names declares. Only method calls go through it.
func interfacesFamily() family {
	return family{name: "interfaces", gaps: []Gap{gapInterfaceType}}
}

// isProtocol reports a type that lowers to a protocol: an interface with
// methods, other than error.
func isProtocol(t types.Type) bool {
	if t == nil || isErrorType(t) {
		return false
	}
	it, ok := t.Underlying().(*types.Interface)
	return ok && !it.Empty()
}

// interfaceDecl renders interface obj as a protocol. Each method is a plain
// fun, which a mut fun still implements. A mut protocol value could not be a
// nullable parameter.
func interfaceDecl(obj *types.TypeName, o TypeOptions) ([]byte, error) {
	it := obj.Type().Underlying().(*types.Interface)
	if it.NumEmbeddeds() > 0 {
		return nil, refusef(gapInterfaceType, "interface %s embeds %s: a protocol lists only its own methods", obj.Name(), it.EmbeddedType(0))
	}
	var b strings.Builder
	keyword := "protocol"
	if obj.Exported() {
		keyword = "export protocol"
	}
	fmt.Fprintf(&b, "%s %s {\n", keyword, obj.Name())
	for i := range it.NumExplicitMethods() {
		m := it.ExplicitMethod(i)
		sig := m.Signature()
		if sig.Variadic() {
			return nil, refusef(gapInterfaceType, "interface %s: method %s is variadic", obj.Name(), m.Name())
		}
		names := paramNames(sig)
		params := make([]string, 0, sig.Params().Len())
		for j := range sig.Params().Len() {
			if isContext(sig.Params().At(j).Type()) {
				continue
			}
			bt, err := LowerParamType(sig.Params().At(j).Type(), o)
			if err != nil {
				return nil, fmt.Errorf("interface %s: method %s: %w", obj.Name(), m.Name(), err)
			}
			params = append(params, names[j]+": "+bt.Name)
		}
		res, err := lowerResults(sig.Results(), o)
		if err != nil {
			return nil, fmt.Errorf("interface %s: method %s: %w", obj.Name(), m.Name(), err)
		}
		fmt.Fprintf(&b, "    fun %s(%s) > %s%s;\n", ident(m.Name()), strings.Join(params, ", "), res.Type, res.raises())
	}
	b.WriteString("}\n")
	return []byte(b.String()), nil
}

func interfaceType(t types.Type, o TypeOptions) (BuzzType, error) {
	n, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return BuzzType{}, refusef(gapInterfaceType, "unnamed interface %s: a protocol needs a name to declare conformance to", t)
	}
	if !o.Protocols {
		return BuzzType{}, refusef(gapInterfaceType, "interface %s: only lowered code declares protocols", t)
	}
	if n.TypeArgs().Len() > 0 {
		return BuzzType{}, refusef(gapInterfaceType, "generic interface %s", t)
	}
	return BuzzType{Name: o.qualified(n.Obj(), n.Obj().Name()) + "?", Zero: "null", Nullable: true}, nil
}

// interfaceCall is a call of m on a value of interface type recvT. A nil
// interface panics in Go, and the unwrap throws in Buzz.
func (f *fn) interfaceCall(x *ast.CallExpr, m *types.Func, recvT types.Type) (callText, error) {
	sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr)
	if !ok {
		return callText{}, refuseAt(x.Pos(), gapInterfaceType, "call of %s through interface %s has no receiver to unwrap", m.Name(), recvT)
	}
	rt, err := f.buzzType(recvT)
	if err != nil {
		return callText{}, err
	}
	recv, err := f.expr(sel.X)
	if err != nil {
		return callText{}, err
	}
	sig := m.Signature()
	names := paramNames(sig)
	if !slices.ContainsFunc(x.Args, f.mayAct) {
		return f.finishCall(x, sig, paren(recv)+"!."+ident(m.Name()), names)
	}
	// Go panics on a nil interface after it evaluates the arguments. A
	// function taking the receiver and arguments unwraps after them too.
	call, err := f.finishCall(x, sig, "", names)
	if err != nil {
		return callText{}, err
	}
	r := f.temp("recv")
	params := []string{r + ": " + rt.Name}
	for i := range sig.Params().Len() {
		bt, err := LowerParamType(sig.Params().At(i).Type(), f.typeOptions())
		if err != nil {
			return callText{}, err
		}
		params = append(params, names[i]+": "+bt.Name)
	}
	body := r + "!." + ident(m.Name()) + "(" + strings.Join(names, ", ") + ");"
	if call.rule.Type != "void" {
		body = "return " + body
	}
	args := names[0] + ": " + strings.TrimSuffix(strings.TrimPrefix(call.code, "("), ")")
	call.code = fmt.Sprintf("fun (%s) > %s%s { %s }(%s, %s)", strings.Join(params, ", "), call.rule.Type, call.rule.raises(), body, paren(recv), args)
	return call, nil
}

// mayAct reports whether evaluating e may have an effect another statement
// sees: a call other than a conversion, or a receive.
func (f *fn) mayAct(e ast.Expr) bool {
	acts := false
	ast.Inspect(e, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if tv, ok := f.info.Types[x.Fun]; !ok || !tv.IsType() {
				acts = true
			}
		case *ast.UnaryExpr:
			if x.Op == token.ARROW {
				acts = true
			}
		}
		return !acts
	})
	return acts
}

// conformancePair is an implementer and an interface a conversion gives it.
type conformancePair struct {
	impl, iface *types.TypeName
}

// conformances finds every pointer implementer pkgs convert to an interface.
// A pair across packages adds an import of the protocol, kept in extra. A
// pair whose import would close a cycle goes in cyclic.
func conformances(pkgs map[string]*packages.Package) (impls map[*types.TypeName][]*types.Named, extra map[string][]string, cyclic map[conformancePair]bool) {
	found := map[conformancePair]*types.Named{}
	for _, path := range slices.Sorted(maps.Keys(pkgs)) {
		pkg := pkgs[path]
		collect := func(_ token.Pos, _ ast.Expr, from, to types.Type) {
			iface, ok := types.Unalias(to).(*types.Named)
			if !ok || !isProtocol(to) {
				return
			}
			if impl := pointerStruct(from); impl != nil {
				found[conformancePair{impl.Origin().Obj(), iface.Obj()}] = iface
			}
		}
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					if fn, ok := pkg.TypesInfo.Defs[d.Name].(*types.Func); ok && d.Body != nil {
						conversionSites(pkg.TypesInfo, d.Body, fn.Signature(), collect)
					}
				case *ast.GenDecl:
					conversionSites(pkg.TypesInfo, d, nil, collect)
				}
			}
		}
	}
	pairs := slices.SortedFunc(maps.Keys(found), func(a, b conformancePair) int {
		return strings.Compare(pairKey(a), pairKey(b))
	})
	impls = map[*types.TypeName][]*types.Named{}
	extra = map[string][]string{}
	cyclic = map[conformancePair]bool{}
	reaches := func(from, to string) bool {
		seen := map[string]bool{}
		var walk func(string) bool
		walk = func(p string) bool {
			if p == to {
				return true
			}
			if seen[p] {
				return false
			}
			seen[p] = true
			if pkg, ok := pkgs[p]; ok {
				for dep := range pkg.Imports {
					if _, wanted := pkgs[dep]; wanted && walk(dep) {
						return true
					}
				}
			}
			return slices.ContainsFunc(extra[p], walk)
		}
		return walk(from)
	}
	for _, pair := range pairs {
		implPkg, ifacePkg := pair.impl.Pkg().Path(), pair.iface.Pkg().Path()
		_, implWanted := pkgs[implPkg]
		_, ifaceWanted := pkgs[ifacePkg]
		if implPkg != ifacePkg && implWanted && ifaceWanted {
			if reaches(ifacePkg, implPkg) {
				cyclic[pair] = true
				continue
			}
			if !slices.Contains(extra[implPkg], ifacePkg) {
				extra[implPkg] = append(extra[implPkg], ifacePkg)
			}
		}
		impls[pair.impl] = append(impls[pair.impl], found[pair])
	}
	return impls, extra, cyclic
}

func pairKey(p conformancePair) string {
	return p.impl.Pkg().Path() + "." + p.impl.Name() + " " + p.iface.Pkg().Path() + "." + p.iface.Name()
}

// pointerStruct is the named struct t points to, or nil.
func pointerStruct(t types.Type) *types.Named {
	p, ok := types.Unalias(t).(*types.Pointer)
	if !ok {
		return nil
	}
	n, ok := types.Unalias(p.Elem()).(*types.Named)
	if !ok || !isStructValue(n) {
		return nil
	}
	return n
}

// conformance says why impl cannot declare conformance to iface, or returns
// "" when it can.
func (g *generator) conformance(impl *types.TypeName, iface *types.Named) string {
	pobj := iface.Obj()
	if err := g.refusedErr(pobj); err != nil {
		return err.Error()
	}
	if err := g.refusedErr(impl); err != nil {
		return err.Error()
	}
	if g.cyclic[conformancePair{impl, pobj}] {
		return fmt.Sprintf("%s's module would import %s's, which already reaches it", impl.Pkg().Name(), pobj.Pkg().Name())
	}
	it := iface.Underlying().(*types.Interface)
	ptr := types.NewPointer(impl.Type())
	for i := range it.NumMethods() {
		m := it.Method(i)
		obj, _, _ := types.LookupFieldOrMethod(ptr, false, m.Pkg(), m.Name())
		fn, ok := obj.(*types.Func)
		if !ok || fn.Pkg() != impl.Pkg() || recvTypeName(fn.Signature().Recv().Type()) != impl.Name() {
			return fmt.Sprintf("*%s gets %s from an embedded field, and a Buzz object carries only its own methods", impl.Name(), m.Name())
		}
		if err := g.refusedErr(fn); err != nil {
			return err.Error()
		}
	}
	return ""
}

// declaredProtocols lists the protocols impl declares, spelled through o.
func (g *generator) declaredProtocols(impl *types.TypeName, o TypeOptions) []string {
	var out []string
	for _, iface := range g.impls[impl] {
		if g.conformance(impl, iface) == "" {
			out = append(out, o.qualified(iface.Obj(), iface.Obj().Name()))
		}
	}
	return out
}

// conversionSites yields each value root stores where Go converts it,
// explicitly or not. e is nil for one result of a multi-value call. sig is
// the enclosing function's, nil at package level.
func conversionSites(info *types.Info, root ast.Node, sig *types.Signature, yield func(pos token.Pos, e ast.Expr, from, to types.Type)) {
	values := func(pos token.Pos, targets []types.Type, exprs []ast.Expr) {
		if len(exprs) == 1 && len(targets) > 1 {
			if tup, ok := info.TypeOf(exprs[0]).(*types.Tuple); ok {
				for i := range min(tup.Len(), len(targets)) {
					if targets[i] != nil {
						yield(pos, nil, tup.At(i).Type(), targets[i])
					}
				}
			}
			return
		}
		for i, e := range exprs {
			if i < len(targets) && targets[i] != nil {
				yield(e.Pos(), e, info.TypeOf(e), targets[i])
			}
		}
	}
	ast.Inspect(root, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			if s, ok := info.TypeOf(x).(*types.Signature); ok {
				conversionSites(info, x.Body, s, yield)
			}
			return false
		case *ast.CallExpr:
			values(x.Pos(), callTargets(info, x), x.Args)
		case *ast.ReturnStmt:
			if sig != nil {
				values(x.Pos(), tupleTypes(sig.Results()), x.Results)
			}
		case *ast.AssignStmt:
			if x.Tok != token.ASSIGN && x.Tok != token.DEFINE {
				return true
			}
			targets := make([]types.Type, len(x.Lhs))
			for i, lhs := range x.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && (id.Name == "_" || info.Defs[id] != nil) {
					continue
				}
				targets[i] = info.TypeOf(lhs)
			}
			values(x.Pos(), targets, x.Rhs)
		case *ast.ValueSpec:
			if x.Type != nil {
				t := info.TypeOf(x.Type)
				targets := make([]types.Type, len(x.Names))
				for i := range targets {
					targets[i] = t
				}
				values(x.Pos(), targets, x.Values)
			}
		case *ast.CompositeLit:
			compositeSites(info, x, yield)
		case *ast.SendStmt:
			if ch, ok := info.TypeOf(x.Chan).Underlying().(*types.Chan); ok {
				yield(x.Value.Pos(), x.Value, info.TypeOf(x.Value), ch.Elem())
			}
		}
		return true
	})
}

// callTargets is the type each argument of x is stored as, or the one type
// a conversion converts to.
func callTargets(info *types.Info, x *ast.CallExpr) []types.Type {
	// Buffered HTTP calls lower their readers directly, without a Buzz protocol.
	if obj := calleeObj(info, x); obj != nil {
		switch GoName(obj) {
		case "net/http.NewRequest", "net/http.NewRequestWithContext", "net/http.Post", "net/http.Client.Post", "io.ReadAll":
			return nil
		}
	}
	if tv := info.Types[x.Fun]; tv.IsType() {
		return []types.Type{tv.Type}
	}
	ft := info.TypeOf(x.Fun)
	if ft == nil {
		return nil
	}
	sig, ok := ft.Underlying().(*types.Signature)
	if !ok {
		return nil
	}
	n := len(x.Args)
	if n == 1 {
		if tup, ok := info.TypeOf(x.Args[0]).(*types.Tuple); ok {
			n = tup.Len()
		}
	}
	params := sig.Params()
	targets := make([]types.Type, n)
	for i := range targets {
		switch {
		case sig.Variadic() && i >= params.Len()-1:
			last := params.At(params.Len() - 1).Type()
			if x.Ellipsis.IsValid() {
				targets[i] = last
			} else if s, ok := last.Underlying().(*types.Slice); ok {
				targets[i] = s.Elem()
			}
		case i < params.Len():
			targets[i] = params.At(i).Type()
		}
	}
	return targets
}

func tupleTypes(t *types.Tuple) []types.Type {
	out := make([]types.Type, t.Len())
	for i := range out {
		out[i] = t.At(i).Type()
	}
	return out
}

func compositeSites(info *types.Info, x *ast.CompositeLit, yield func(pos token.Pos, e ast.Expr, from, to types.Type)) {
	t := info.TypeOf(x)
	if t == nil {
		return
	}
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	at := func(e ast.Expr, to types.Type) {
		// An elided literal has the element's own type: nothing converts.
		if lit, ok := e.(*ast.CompositeLit); ok && lit.Type == nil {
			return
		}
		yield(e.Pos(), e, info.TypeOf(e), to)
	}
	switch u := t.Underlying().(type) {
	case *types.Struct:
		for i, elt := range x.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if key, ok := kv.Key.(*ast.Ident); ok {
					if v, ok := info.Uses[key].(*types.Var); ok {
						at(kv.Value, v.Type())
					}
				}
				continue
			}
			if i < u.NumFields() {
				at(elt, u.Field(i).Type())
			}
		}
	case *types.Slice, *types.Array:
		elem := u.(interface{ Elem() types.Type }).Elem()
		for _, elt := range x.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				elt = kv.Value
			}
			at(elt, elem)
		}
	case *types.Map:
		for _, elt := range x.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				at(kv.Key, u.Key())
				at(kv.Value, u.Elem())
			}
		}
	}
}

// interfaceUses refuses what root does with an interface that the protocol
// lowering does not carry. sig is root's function's, nil at package level.
func (u *unit) interfaceUses(root ast.Node, sig *types.Signature) error {
	if root == nil {
		return nil
	}
	c := &interfaceCheck{u: u, info: u.pkg.TypesInfo, defs: map[*types.Var]ast.Expr{}, assigned: map[*types.Var]bool{}, seen: map[*types.Var]bool{}}
	c.scanLocals(root)
	var err error
	conversionSites(c.info, root, sig, func(pos token.Pos, e ast.Expr, from, to types.Type) {
		if err == nil {
			err = c.conversion(pos, e, from, to)
		}
	})
	if err != nil {
		return err
	}
	callees := map[ast.Expr]bool{}
	ast.Inspect(root, func(n ast.Node) bool {
		if err != nil {
			return false
		}
		err = c.use(n, callees)
		return true
	})
	return err
}

const callsOnly = "only method calls go through the protocol"

// use refuses n when it compares, asserts on or takes a method value of an
// interface. callees holds the Fun of every call seen so far.
func (c *interfaceCheck) use(n ast.Node, callees map[ast.Expr]bool) error {
	switch x := n.(type) {
	case *ast.CallExpr:
		callees[ast.Unparen(x.Fun)] = true
	case *ast.BinaryExpr:
		if x.Op != token.EQL && x.Op != token.NEQ {
			return nil
		}
		for _, side := range []ast.Expr{x.X, x.Y} {
			if t := c.info.TypeOf(side); isProtocol(t) {
				return c.refuseUse(x.Pos(), t, "interface %s: comparing one is not lowered; %s", t, callsOnly)
			}
		}
	case *ast.SwitchStmt:
		if t := c.info.TypeOf(x.Tag); x.Tag != nil && isProtocol(t) {
			return c.refuseUse(x.Pos(), t, "interface %s: a switch comparing one is not lowered; %s", t, callsOnly)
		}
	case *ast.TypeAssertExpr:
		if t := c.info.TypeOf(x.X); isProtocol(t) {
			what := "a type assertion"
			if x.Type == nil {
				what = "a type switch"
			}
			return c.refuseUse(x.Pos(), t, "interface %s: %s on one is not lowered; %s", t, what, callsOnly)
		}
	case *ast.SelectorExpr:
		sel := c.info.Selections[x]
		if sel == nil || !isProtocol(sel.Recv()) {
			return nil
		}
		switch {
		case sel.Kind() == types.MethodExpr:
			return c.refuseUse(x.Pos(), sel.Recv(), "interface %s: method expression %s is not lowered; %s", sel.Recv(), sel.Obj().Name(), callsOnly)
		case sel.Kind() == types.MethodVal && !callees[x]:
			return c.refuseUse(x.Pos(), sel.Recv(), "interface %s: method value %s is not lowered; %s", sel.Recv(), sel.Obj().Name(), callsOnly)
		}
	}
	return nil
}

// foreignType refuses t, or the type it points to, with its package's own
// gap when that package is not being lowered.
func (c *interfaceCheck) foreignType(pos token.Pos, t types.Type) error {
	n, ok := types.Unalias(derefType(t)).(*types.Named)
	if !ok || n.Obj().Pkg() == nil {
		return nil
	}
	if _, generated := c.u.g.paths[n.Obj().Pkg()]; generated {
		return nil
	}
	return foreign(pos, n.Obj().Pkg().Path(), n.Obj().Name())
}

// refuseUse refuses a use of interface t that the lowering does not carry,
// or t's package gap when t is not being lowered.
func (c *interfaceCheck) refuseUse(pos token.Pos, t types.Type, format string, args ...any) error {
	if err := c.foreignType(pos, t); err != nil {
		return err
	}
	return refuseAt(pos, gapInterfaceType, format, args...)
}

type interfaceCheck struct {
	u    *unit
	info *types.Info
	// defs holds each local's one defining value.
	defs map[*types.Var]ast.Expr
	// assigned holds locals written after their definition.
	assigned map[*types.Var]bool
	// seen guards mayBeNil against a definition cycle.
	seen map[*types.Var]bool
}

func (c *interfaceCheck) scanLocals(root ast.Node) {
	local := func(e ast.Expr) *types.Var {
		if e == nil {
			return nil
		}
		id, ok := ast.Unparen(e).(*ast.Ident)
		if !ok {
			return nil
		}
		v, _ := c.info.ObjectOf(id).(*types.Var)
		return v
	}
	ast.Inspect(root, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range x.Lhs {
				v := local(lhs)
				if v == nil {
					continue
				}
				if x.Tok == token.DEFINE && c.info.Defs[ast.Unparen(lhs).(*ast.Ident)] != nil && len(x.Lhs) == len(x.Rhs) {
					c.defs[v] = x.Rhs[i]
					continue
				}
				c.assigned[v] = true
			}
		case *ast.ValueSpec:
			for i, name := range x.Names {
				if v, ok := c.info.Defs[name].(*types.Var); ok && len(x.Values) == len(x.Names) {
					c.defs[v] = x.Values[i]
				}
			}
		case *ast.IncDecStmt:
			if v := local(x.X); v != nil {
				c.assigned[v] = true
			}
		case *ast.RangeStmt:
			if x.Tok == token.ASSIGN {
				for _, e := range []ast.Expr{x.Key, x.Value} {
					if v := local(e); v != nil {
						c.assigned[v] = true
					}
				}
			}
		case *ast.UnaryExpr:
			if v := local(x.X); v != nil && x.Op == token.AND {
				c.assigned[v] = true
			}
		}
		return true
	})
}

// mayBeNil reports whether pointer e may be nil. A receiver and a pointer
// parameter are never null in Buzz: a call site unwraps or refuses a nil one.
func (c *interfaceCheck) mayBeNil(e ast.Expr) bool {
	if e == nil {
		return true
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.UnaryExpr:
		_, lit := ast.Unparen(x.X).(*ast.CompositeLit)
		return x.Op != token.AND || !lit
	case *ast.CallExpr:
		return !isBuiltin(c.info, x, "new")
	case *ast.Ident:
		v, ok := c.info.ObjectOf(x).(*types.Var)
		if !ok {
			return true
		}
		switch v.Kind() {
		case types.RecvVar, types.ParamVar:
			return false
		case types.LocalVar:
			def, ok := c.defs[v]
			if !ok || c.assigned[v] || c.seen[v] {
				return true
			}
			c.seen[v] = true
			defer delete(c.seen, v)
			return c.mayBeNil(def)
		}
	}
	return true
}

func (c *interfaceCheck) conversion(pos token.Pos, e ast.Expr, from, to types.Type) error {
	iface, ok := types.Unalias(to).(*types.Named)
	if !ok || !isProtocol(to) {
		return nil
	}
	name := iface.Obj().Name()
	from = types.Unalias(from)
	if b, ok := from.(*types.Basic); ok && b.Kind() == types.UntypedNil {
		return nil
	}
	if types.IsInterface(from) {
		if types.Identical(from, to) {
			return nil
		}
		if err := c.foreignType(pos, from); err != nil {
			return err
		}
		if err := c.foreignType(pos, iface); err != nil {
			return err
		}
		return refuseAt(pos, gapInterfaceType, "interface %s: converting a %s to it checks conformance at run time, and a protocol's conformance is declared", name, from)
	}
	if err := c.foreignType(pos, iface); err != nil {
		return err
	}
	if err := c.foreignType(pos, from); err != nil {
		return err
	}
	impl := pointerStruct(from)
	if impl == nil {
		if n, ok := types.Unalias(derefType(from)).(*types.Named); ok && !isStructValue(n) {
			return refuseAt(pos, gapNamedMethods, "interface %s: %s implements it with methods on a non-struct type, and only a struct lowers to an object", name, n.Obj().Name())
		}
		return refuseAt(pos, gapInterfaceType, "interface %s: a %s implements it by value; Go copies the value in and a Buzz object is shared, so only a pointer to a struct implements a protocol", name, from)
	}
	if c.mayBeNil(e) {
		return refuseAt(pos, gapInterfaceType, "interface %s: a *%s that may be nil makes a non-nil %s holding a nil pointer in Go, and Buzz has no typed nil", name, impl.Obj().Name(), name)
	}
	if why := c.u.g.conformance(impl.Origin().Obj(), iface); why != "" {
		return refuseAt(pos, gapInterfaceType, "interface %s: *%s cannot declare conformance: %s", name, impl.Obj().Name(), why)
	}
	return nil
}
