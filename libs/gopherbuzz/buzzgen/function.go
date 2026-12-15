package buzzgen

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	bztoken "github.com/egladman/magus/libs/gopherbuzz/token"
)

// resultRule is how a Go result list becomes Buzz's one result. A last
// error result becomes !> any and is thrown; (T, bool) becomes T?, with
// false as null. Any other two or more values return as one anonymous object.
type resultRule struct {
	// Tuple is the fields of the object two or more values return as.
	Tuple []tupleField
	// Type is the Buzz result type.
	Type string
	// Raises marks a Go error result, thrown instead of returned.
	Raises bool
	// Optional marks (T, bool): the bool is folded into T?.
	Optional bool
	// Value is the one result returned, nil for void.
	Value *types.Var
	// Zero is Value's zero.
	Zero string
}

func (r resultRule) raises() string {
	if r.Raises {
		return " !> any"
	}
	return ""
}

func lowerResults(t *types.Tuple, o TypeOptions) (resultRule, error) {
	n := t.Len()
	if n == 0 {
		return resultRule{Type: "void"}, nil
	}
	last := t.At(n - 1)
	rule := resultRule{}
	values := n
	switch {
	case isErrorType(last.Type()):
		rule.Raises = true
		values--
	case n == 2 && isBool(last.Type()):
		rule.Optional = true
		values--
	}
	switch values {
	case 0:
		rule.Type = "void"
		return rule, nil
	case 1:
	default:
		return tupleRule(t, values, rule, o)
	}
	v := t.At(0)
	bt, err := LowerType(v.Type(), o)
	if err != nil {
		return resultRule{}, err
	}
	rule.Value, rule.Type, rule.Zero = v, bt.Name, bt.Zero
	if rule.Optional {
		if bt.Nullable {
			return optionalOfNullable(v, bt)
		}
		rule.Type += "?"
	}
	return rule, nil
}

// tupleField is one value of a multi-value result.
type tupleField struct {
	// Name is the object field: the result's own name, or r0, r1 by position.
	Name string
	Var  *types.Var
}

// tupleRule fills rule for the first values results of t. Buzz returns one
// value, so they travel as the fields of an anonymous object.
func tupleRule(t *types.Tuple, values int, rule resultRule, o TypeOptions) (resultRule, error) {
	fields := make([]string, 0, values)
	for i := range values {
		v := t.At(i)
		bt, err := LowerType(v.Type(), o)
		if err != nil {
			return resultRule{}, err
		}
		name := fmt.Sprintf("r%d", i)
		if v.Name() != "" && v.Name() != "_" {
			name = ident(v.Name())
		}
		rule.Tuple = append(rule.Tuple, tupleField{Name: name, Var: v})
		fields = append(fields, name+": "+bt.Name)
	}
	rule.Type = "obj{ " + strings.Join(fields, ", ") + " }"
	return rule, nil
}

func isBool(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Kind() == types.Bool
}

// ident escapes a Go identifier that Buzz reserves.
func ident(name string) string {
	if reservedName(name) {
		return `@"` + name + `"`
	}
	return name
}

func reservedName(name string) bool {
	return buzz.IsReservedIdent(name) || bztoken.IsKeyword(name) || name == "this"
}

// paramNames names a signature's parameters as Buzz declares and labels
// them. A blank or unnamed parameter is p0, p1, ...
func paramNames(sig *types.Signature) []string {
	names := make([]string, sig.Params().Len())
	for i := range names {
		name := sig.Params().At(i).Name()
		if name == "" || name == "_" {
			name = fmt.Sprintf("p%d", i)
		}
		names[i] = ident(name)
	}
	return names
}

// fn is one function body being lowered.
type fn struct {
	u     *unit
	info  *types.Info
	b     strings.Builder
	depth int
	res   resultRule
	// recv is the Go receiver, written as this.
	recv types.Object
	// ptrRecv marks a pointer receiver.
	ptrRecv bool
	// nonNull holds pointer parameters, which Buzz declares non-null.
	nonNull map[types.Object]bool
	// assigned holds locals assigned after their definition.
	assigned map[types.Object]bool
	// fresh holds struct locals that only ever hold a new value, so a write
	// through one changes no other variable's object.
	fresh         map[types.Object]bool
	privateSlices map[types.Object]bool
	views         map[types.Object]bool
	named         []*types.Var
	// taken includes source identifiers and temporaries in nested functions.
	taken map[string]bool
}

func (u *unit) newFunction() *fn {
	return &fn{
		u:        u,
		info:     u.pkg.TypesInfo,
		nonNull:  map[types.Object]bool{},
		assigned: map[types.Object]bool{},
		fresh:    map[types.Object]bool{},
		taken:    map[string]bool{},
	}
}

func (f *fn) line(format string, args ...any) {
	f.b.WriteString(strings.Repeat("    ", f.depth))
	fmt.Fprintf(&f.b, format, args...)
	f.b.WriteString("\n")
}

func (f *fn) temp(stem string) string {
	name := stem
	for i := 2; f.taken[name] || f.u.aliases[name] || reservedName(name); i++ {
		name = fmt.Sprintf("%s%d", stem, i)
	}
	f.taken[name] = true
	return name
}

func (f *fn) typeOptions() TypeOptions { return f.u.typeOptions() }

func (f *fn) exprType(e ast.Expr) types.Type { return f.info.TypeOf(e) }

func (f *fn) buzzType(t types.Type) (BuzzType, error) { return LowerType(t, f.typeOptions()) }

func (u *unit) lowerFunc(fd *ast.FuncDecl, obj *types.Func) (string, error) {
	sig := obj.Signature()
	if fd.Body == nil {
		return "", refuseAt(fd.Pos(), gapSignature, "%s has no body: it is implemented outside Go", fd.Name.Name)
	}
	if fd.Type.TypeParams != nil {
		return genericFunc(fd)
	}
	if fd.Recv == nil && fd.Name.Name == "init" {
		return initFunc(fd)
	}
	f := u.newFunction()
	if sig.Variadic() {
		return variadicFunc(fd)
	}
	head := "fun"
	name := ident(fd.Name.Name)
	// free is the receiver of a method lowered as a function.
	var free *types.Var
	if recv := sig.Recv(); recv != nil {
		owner := receiverObj(u.pkg, fd)
		if owner == nil {
			return "", refuseAt(fd.Pos(), gapNamedMethods, "receiver %s has no named type", recv.Type())
		}
		if err := u.g.refusedErr(owner); err != nil {
			return "", err
		}
		_, ptr := recv.Type().(*types.Pointer)
		if _, ok := owner.Type().Underlying().(*types.Struct); ok {
			f.recv = recv
			f.ptrRecv = ptr
			if f.ptrRecv {
				head = "mut fun"
			}
		} else {
			// Buzz attaches methods only to objects, so a method on a named
			// scalar or an enum is a function that takes its receiver first.
			if ptr {
				return scalarPointerMethod(fd, owner)
			}
			free = recv
			if owner.Exported() && fd.Name.IsExported() {
				head = "export fun"
			}
		}
	} else if fd.Name.IsExported() {
		head = "export fun"
	}
	res, err := lowerResults(sig.Results(), f.typeOptions())
	if err != nil {
		return "", err
	}
	if u.g.slices.views[res.Value] {
		res.Type, err = f.headerType(res.Value.Type())
		if err != nil {
			return "", err
		}
	}
	f.res = res
	names := paramNames(sig)
	var params []string
	if fd.Recv == nil && fd.Name.Name == "main" && u.pkg.Name == "main" {
		params = append(params, "args: [str]")
	}
	if free != nil {
		name = freeMethodName(obj)
		bt, err := LowerParamType(free.Type(), f.typeOptions())
		if err != nil {
			return "", fmt.Errorf("receiver: %w", err)
		}
		params = append(params, receiverName(free)+": "+bt.Name)
	}
	for i := range sig.Params().Len() {
		p := sig.Params().At(i)
		if isContext(p.Type()) {
			continue
		}
		bt, err := LowerParamType(p.Type(), f.typeOptions())
		if err != nil {
			return "", fmt.Errorf("parameter %s: %w", p.Name(), err)
		}
		if _, ptr := types.Unalias(p.Type()).(*types.Pointer); ptr {
			f.nonNull[p] = true
		}
		if u.g.slices.views[p] {
			bt.Name, err = f.headerType(p.Type())
			if err != nil {
				return "", err
			}
		}
		params = append(params, names[i]+": "+bt.Name)
	}
	f.scan(fd)
	if f.recv != nil && !f.ptrRecv {
		if err := f.refuseValueReceiverWrites(fd.Body); err != nil {
			return "", err
		}
	}
	signature := fmt.Sprintf("%s %s(%s) > %s%s", head, name, strings.Join(params, ", "), res.Type, res.raises())
	f.depth++
	for i := range sig.Results().Len() {
		v := sig.Results().At(i)
		if v.Name() == "" || v.Name() == "_" {
			continue
		}
		f.named = append(f.named, v)
		// Buzz refuses a local nothing reads.
		if !f.used(v, fd.Body.List) && !bareReturn(fd.Body) {
			continue
		}
		bt, err := f.buzzType(v.Type())
		if err != nil {
			return "", err
		}
		f.line("%s %s: %s = %s;", f.binding(v), ident(v.Name()), bt.Name, bt.Zero)
	}
	if err := f.stmts(fd.Body.List); err != nil {
		return "", err
	}
	return functionText(signature, f.b.String()), nil
}

// bareReturn reports whether body returns its named results by a plain
// return.
func bareReturn(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			found = found || len(s.Results) == 0
		}
		return !found
	})
	return found
}

// freeMethodName names the function a method on a named scalar or an enum
// lowers to: Cents.Share is CentsShare.
func freeMethodName(m *types.Func) string {
	return recvTypeName(m.Signature().Recv().Type()) + m.Name()
}

// receiverName names a free method's receiver parameter.
func receiverName(recv *types.Var) string {
	if recv.Name() == "" || recv.Name() == "_" {
		return "self"
	}
	return ident(recv.Name())
}

// scan records which locals are reassigned and which struct locals are
// fresh, before any statement is written.
func (f *fn) scan(body ast.Node) {
	f.views = f.u.g.slices.views
	f.privateSlices = f.u.g.slices.private
	defs := map[types.Object][]ast.Expr{}
	ast.Inspect(body, func(n ast.Node) bool {
		for _, lhs := range assignedExprs(n) {
			if id, ok := ast.Unparen(lhs).(*ast.Ident); ok {
				if obj := f.info.ObjectOf(id); obj != nil {
					f.assigned[obj] = true
				}
			}
		}
		switch s := n.(type) {
		case *ast.Ident:
			f.taken[s.Name] = true
		case *ast.CallExpr:
			// A strings.Builder write lowers to an assignment of its str.
			sel, ok := ast.Unparen(s.Fun).(*ast.SelectorExpr)
			if m, isFunc := calleeObj(f.info, s).(*types.Func); ok && isFunc && builderWrites[m.Name()] && GoName(m) == "strings.Builder."+m.Name() {
				if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok {
					f.assigned[f.info.ObjectOf(id)] = true
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range s.Lhs {
				id, ok := lhs.(*ast.Ident)
				obj := f.info.ObjectOf(id)
				if !ok || obj == nil {
					continue
				}
				var rhs ast.Expr
				if len(s.Lhs) == len(s.Rhs) {
					rhs = s.Rhs[i]
				}
				defs[obj] = append(defs[obj], rhs)
			}
		case *ast.ValueSpec:
			for i, id := range s.Names {
				obj := f.info.Defs[id]
				switch {
				case len(s.Values) == 0:
					defs[obj] = append(defs[obj], &ast.CompositeLit{})
				case len(s.Values) == len(s.Names):
					defs[obj] = append(defs[obj], s.Values[i])
				default:
					defs[obj] = append(defs[obj], nil)
				}
			}
		}
		return true
	})
	for obj, rhs := range defs {
		if f.views[obj] && f.u.g.slices.rebound[obj] {
			f.assigned[obj] = true
		}
		if _, local := obj.(*types.Var); !local || !isStructValue(obj.Type()) {
			continue
		}
		fresh := true
		for _, e := range rhs {
			switch e := ast.Unparen(e).(type) {
			case *ast.CompositeLit:
			case *ast.CallExpr:
				if f.info.Types[e.Fun].IsType() {
					fresh = false
				}
			default:
				fresh = false
			}
		}
		f.fresh[obj] = fresh
	}
}

func isStructValue(t types.Type) bool {
	_, ok := types.Unalias(t).Underlying().(*types.Struct)
	return ok
}

func (f *fn) refuseValueReceiverWrites(body ast.Node) error {
	var err error
	ast.Inspect(body, func(n ast.Node) bool {
		for _, lhs := range assignedExprs(n) {
			if f.rootsAtReceiver(lhs) && err == nil {
				err = valueReceiverWrite(lhs)
			}
		}
		return err == nil
	})
	return err
}

func (f *fn) rootsAtReceiver(e ast.Expr) bool {
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.Ident:
			return f.recv != nil && f.info.ObjectOf(x) == f.recv
		case *ast.SelectorExpr:
			if _, ptr := types.Unalias(f.exprType(x.X)).(*types.Pointer); ptr {
				return false
			}
			e = x.X
		case *ast.IndexExpr:
			if _, slice := f.exprType(x.X).Underlying().(*types.Slice); slice {
				return false
			}
			e = x.X
		default:
			return false
		}
	}
}

func (f *fn) stmts(list []ast.Stmt) error {
	for _, s := range list {
		if err := f.stmt(s); err != nil {
			return err
		}
	}
	return nil
}

func (f *fn) block(list []ast.Stmt) error {
	f.depth++
	err := f.stmts(list)
	f.depth--
	return err
}

func (f *fn) stmt(s ast.Stmt) error {
	switch s := s.(type) {
	case *ast.EmptyStmt:
		return nil
	case *ast.ExprStmt:
		return f.exprStmt(s)
	case *ast.AssignStmt:
		return f.assign(s)
	case *ast.IncDecStmt:
		op := "+"
		if s.Tok == token.DEC {
			op = "-"
		}
		return f.compound(s.X, op, "1")
	case *ast.DeclStmt:
		return f.declStmt(s)
	case *ast.ReturnStmt:
		return f.ret(s)
	case *ast.IfStmt:
		return f.ifStmt(s)
	case *ast.BlockStmt:
		f.line("{")
		if err := f.block(s.List); err != nil {
			return err
		}
		f.line("}")
		return nil
	case *ast.ForStmt:
		return f.forStmt(s)
	case *ast.RangeStmt:
		return f.rangeStmt(s)
	case *ast.SwitchStmt:
		return f.switchStmt(s)
	case *ast.TypeSwitchStmt:
		return f.typeSwitch(s)
	case *ast.BranchStmt:
		if s.Label != nil {
			return f.labeledJump(s)
		}
		switch s.Tok {
		case token.BREAK, token.CONTINUE:
			f.line("%s;", s.Tok)
			return nil
		}
		return f.jump(s)
	case *ast.LabeledStmt:
		return f.labeled(s)
	case *ast.DeferStmt:
		return f.deferStmt(s)
	case *ast.GoStmt:
		return f.goStmt(s)
	case *ast.SelectStmt:
		return f.selectStmt(s)
	case *ast.SendStmt:
		return f.sendStmt(s)
	}
	return refuseAt(s.Pos(), gapStatement, "unsupported statement %T", s)
}

func (f *fn) exprStmt(s *ast.ExprStmt) error {
	call, ok := ast.Unparen(s.X).(*ast.CallExpr)
	if !ok {
		if u, ok := s.X.(*ast.UnaryExpr); ok && u.Op == token.ARROW {
			return f.receiveStmt(s)
		}
		return refuseAt(s.Pos(), gapStatement, "expression statement %T", s.X)
	}
	if text, ok, err := f.builtinStmt(call); ok || err != nil {
		if err != nil {
			return err
		}
		f.line("%s", text)
		return nil
	}
	c, err := f.call(call)
	if err != nil {
		return err
	}
	if c.rule.Raises {
		// Go drops an error nobody reads; Buzz would raise it.
		if c.pair != "" {
			f.line("_ = %s;", c.pair)
		} else {
			f.beginCapture("")
			f.line("%s;", c.code)
			f.endCapture()
		}
		return nil
	}
	f.line("%s;", c.code)
	return nil
}

func (f *fn) declStmt(s *ast.DeclStmt) error {
	gd, ok := s.Decl.(*ast.GenDecl)
	if !ok {
		return refuseAt(s.Pos(), gapStatement, "declaration %T", s.Decl)
	}
	switch gd.Tok {
	case token.TYPE:
		return f.localType(s)
	case token.CONST:
		for _, spec := range gd.Specs {
			for _, name := range spec.(*ast.ValueSpec).Names {
				c, ok := f.info.Defs[name].(*types.Const)
				if !ok || name.Name == "_" {
					continue
				}
				bt, err := f.buzzType(c.Type())
				if err != nil {
					return err
				}
				val, err := f.constant(c.Val(), c.Type(), name.Pos())
				if err != nil {
					return err
				}
				f.line("final %s: %s = %s;", ident(name.Name), bt.Name, val)
			}
		}
		return nil
	}
	for _, spec := range gd.Specs {
		vs := spec.(*ast.ValueSpec)
		if len(vs.Names) == 1 && f.isView(vs.Names[0]) {
			var value ast.Expr
			if len(vs.Values) == 1 {
				value = vs.Values[0]
			}
			if err := f.assignView(vs.Names[0], value, true); err != nil {
				return err
			}
			continue
		}
		if len(vs.Values) != 0 && len(vs.Values) != len(vs.Names) {
			if err := f.assignMulti(identExprs(vs.Names), vs.Values[0], true); err != nil {
				return err
			}
			continue
		}
		for i, name := range vs.Names {
			obj := f.info.Defs[name]
			if name.Name == "_" {
				if len(vs.Values) > 0 {
					if err := f.discard(vs.Values[i]); err != nil {
						return err
					}
				}
				continue
			}
			bt, err := f.buzzType(obj.Type())
			if err != nil {
				return err
			}
			val := bt.Zero
			if len(vs.Values) > 0 {
				if val, err = f.value(vs.Values[i], obj.Type()); err != nil {
					return err
				}
			} else if val == "" {
				return refuseAt(name.Pos(), gapSignature, "var %s: %s has no zero value", name.Name, bt.Name)
			}
			f.line("%s %s: %s = %s;", f.binding(obj), ident(name.Name), bt.Name, val)
		}
	}
	return nil
}

func identExprs(ids []*ast.Ident) []ast.Expr {
	out := make([]ast.Expr, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

func (f *fn) binding(obj types.Object) string {
	if f.assigned[obj] && !f.privateSlices[obj] {
		return "var"
	}
	return "final"
}

func (f *fn) discard(e ast.Expr) error {
	if call, ok := ast.Unparen(e).(*ast.CallExpr); ok {
		return f.exprStmt(&ast.ExprStmt{X: call})
	}
	_, err := f.expr(e)
	return err
}

func (f *fn) assign(s *ast.AssignStmt) error {
	if s.Tok != token.ASSIGN && s.Tok != token.DEFINE {
		op := strings.TrimSuffix(s.Tok.String(), "=")
		if op == "&^" {
			return f.andNotAssign(s)
		}
		rhs, err := f.expr(s.Rhs[0])
		if err != nil {
			return err
		}
		if name := f.intSupport(op, f.exprType(s.Lhs[0]), s.Rhs[0]); name != "" {
			return f.compoundCall(s.Lhs[0], name, rhs)
		}
		return f.compound(s.Lhs[0], op, rhs)
	}
	if len(s.Lhs) != len(s.Rhs) {
		return f.assignMulti(s.Lhs, s.Rhs[0], s.Tok == token.DEFINE)
	}
	if len(s.Lhs) == 1 {
		return f.assignOne(s.Lhs[0], s.Rhs[0], s.Tok == token.DEFINE)
	}
	// Go assigns in parallel, so every value is read before any is written.
	var temps []string
	for _, rhs := range s.Rhs {
		val, err := f.value(rhs, f.exprType(rhs))
		if err != nil {
			return err
		}
		t := f.temp("parallel")
		f.line("final %s = %s;", t, val)
		temps = append(temps, t)
	}
	for i, lhs := range s.Lhs {
		if err := f.store(lhs, temps[i], s.Tok == token.DEFINE); err != nil {
			return err
		}
	}
	return nil
}

func (f *fn) assignOne(lhs, rhs ast.Expr, define bool) error {
	if id, ok := lhs.(*ast.Ident); ok && id.Name == "_" {
		return f.discard(rhs)
	}
	if f.isView(lhs) {
		return f.assignView(lhs.(*ast.Ident), rhs, define)
	}
	if id, ok := lhs.(*ast.Ident); ok && f.privateSlices[f.info.Uses[id]] {
		if slice, ok := rhs.(*ast.SliceExpr); ok && f.dropsLast(slice, f.info.Uses[id]) {
			elem, err := f.buzzType(f.exprType(slice).Underlying().(*types.Slice).Elem())
			if err != nil {
				return err
			}
			f.u.helper("slices")
			f.line(`%s\popSlice::<%s>(%s);`, f.u.shim, elem.Name, ident(id.Name))
			return nil
		}
	}
	if isContext(f.exprType(lhs)) && f.passesContext(rhs) {
		return nil
	}
	if call, ok := ast.Unparen(rhs).(*ast.CallExpr); ok {
		if isBuiltin(f.info, call, "append") {
			return f.appendStmt(lhs, call)
		}
		c, ok, err := f.raisingCall(call)
		if err != nil {
			return err
		}
		if ok && c.rule.Raises && c.rule.Type == "void" {
			return f.capture(c, nil, lhs, define)
		}
	}
	val, err := f.value(rhs, f.exprType(lhs))
	if err != nil {
		return err
	}
	return f.store(lhs, val, define)
}

// store writes val to lhs, declaring lhs when define makes it new.
func (f *fn) store(lhs ast.Expr, val string, define bool) error {
	if id, ok := lhs.(*ast.Ident); ok {
		if id.Name == "_" {
			return nil
		}
		if obj := f.info.Defs[id]; define && obj != nil {
			bt, err := f.buzzType(obj.Type())
			if err != nil {
				return err
			}
			f.line("%s %s: %s = %s;", f.binding(obj), ident(id.Name), bt.Name, val)
			return nil
		}
	}
	target, err := f.target(lhs)
	if err != nil {
		return err
	}
	f.line("%s = %s;", target, val)
	return nil
}

func (f *fn) compound(lhs ast.Expr, op, rhs string) error {
	target, cur, err := f.compoundTarget(lhs)
	if err != nil {
		return err
	}
	switch op {
	case "+", "-", "*", "/", "%":
		if cur == target {
			f.line("%s %s= %s;", target, op, rhs)
			return nil
		}
	}
	f.line("%s = %s %s %s;", target, paren(cur), op, paren(rhs))
	return nil
}

// compoundCall assigns lhs the integers support function name of lhs and rhs.
func (f *fn) compoundCall(lhs ast.Expr, name, rhs string) error {
	target, cur, err := f.compoundTarget(lhs)
	if err != nil {
		return err
	}
	f.line("%s = %s;", target, f.supportCall(name, cur, rhs))
	return nil
}

// compoundTarget is what a compound assignment to lhs writes and what it
// reads: a map entry is read as an expression.
func (f *fn) compoundTarget(lhs ast.Expr) (target, cur string, err error) {
	if target, err = f.target(lhs); err != nil {
		return "", "", err
	}
	cur = target
	if ix, ok := ast.Unparen(lhs).(*ast.IndexExpr); ok {
		if _, isMap := f.exprType(ix.X).Underlying().(*types.Map); isMap {
			if cur, err = f.expr(lhs); err != nil {
				return "", "", err
			}
		}
	}
	return target, cur, nil
}

// target lowers an expression assigned to.
func (f *fn) target(e ast.Expr) (string, error) {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		obj := f.info.ObjectOf(x)
		if obj == f.recv && f.recv != nil {
			return f.assignReceiver(x)
		}
		return f.expr(x)
	case *ast.SelectorExpr:
		if !f.place(x.X) {
			return f.fieldOfCopy(x)
		}
		return f.expr(x)
	case *ast.IndexExpr:
		if f.isView(x.X) {
			return f.viewIndex(x, true)
		}
		if b, ok := f.exprType(x.X).Underlying().(*types.Basic); ok && b.Info()&types.IsString != 0 {
			return "", refuseAt(x.Pos(), gapExpression, "assigning into a string: strings are immutable")
		}
		base, err := f.deref(x.X)
		if err != nil {
			return "", err
		}
		idx, err := f.expr(x.Index)
		if err != nil {
			return "", err
		}
		return base + "[" + idx + "]", nil
	case *ast.StarExpr:
		return f.assignThroughPointer(x)
	}
	return "", refuseAt(e.Pos(), gapStatement, "assignment to %T", e)
}

// place reports whether e names storage Go shares by address, so a Buzz
// object written through it changes what Go would change.
func (f *fn) place(e ast.Expr) bool {
	if _, ptr := types.Unalias(f.exprType(e)).(*types.Pointer); ptr {
		return true
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		obj := f.info.ObjectOf(x)
		if obj == f.recv && f.recv != nil {
			return f.ptrRecv
		}
		if obj != nil && obj.Parent() == f.u.pkg.Types.Scope() {
			return true
		}
		return f.fresh[obj]
	case *ast.SelectorExpr:
		return f.place(x.X)
	case *ast.IndexExpr:
		switch f.exprType(x.X).Underlying().(type) {
		case *types.Slice:
			return true
		case *types.Array:
			return f.place(x.X)
		}
	case *ast.CompositeLit:
		return true
	}
	return false
}

// raisingCall lowers call when its callee returns an error or (T, bool),
// which need more than an expression.
func (f *fn) raisingCall(call *ast.CallExpr) (callText, bool, error) {
	if isBuiltinCall(f.info, call) || f.info.Types[call.Fun].IsType() {
		return callText{}, false, nil
	}
	c, err := f.call(call)
	if err != nil {
		return callText{}, false, err
	}
	return c, c.rule.Raises || c.rule.Optional, nil
}

func (f *fn) assignMulti(lhs []ast.Expr, rhs ast.Expr, define bool) error {
	if call, ok := ast.Unparen(rhs).(*ast.CallExpr); ok {
		if fun, ok := calleeObj(f.info, call).(*types.Func); ok {
			if rule, ok := findMultiRule(GoName(fun)); ok {
				return rule(f, lhs, call, define)
			}
		}
	}
	if call, ok := ast.Unparen(rhs).(*ast.CallExpr); ok {
		c, err := f.call(call)
		if err != nil {
			return err
		}
		switch {
		case len(c.rule.Tuple) > 0:
			return f.spread(c, lhs, define)
		case len(lhs) != 2:
		case c.rule.Raises:
			return f.capture(c, lhs[0], lhs[1], define)
		case c.rule.Optional:
			return f.optional(c.code, c.rule.Zero, lhs, define)
		}
		return refuseAt(rhs.Pos(), gapMultiResult, "%d values from a call with one result", len(lhs))
	}
	if len(lhs) != 2 {
		return refuseAt(rhs.Pos(), gapMultiResult, "%d values from one expression: Buzz returns one value", len(lhs))
	}
	switch x := ast.Unparen(rhs).(type) {
	case *ast.IndexExpr:
		mt, ok := f.exprType(x.X).Underlying().(*types.Map)
		if !ok {
			break
		}
		base, err := f.deref(x.X)
		if err != nil {
			return err
		}
		key, err := f.expr(x.Index)
		if err != nil {
			return err
		}
		vt, err := f.buzzType(mt.Elem())
		if err != nil {
			return err
		}
		return f.optional(base+"["+key+"]", vt.Zero, lhs, define)
	case *ast.TypeAssertExpr:
		bt, err := f.buzzType(f.exprType(x))
		if err != nil {
			return err
		}
		val, err := f.expr(x.X)
		if err != nil {
			return err
		}
		return f.optional(val+" as? "+bareType(bt.Name), bt.Zero, lhs, define)
	case *ast.UnaryExpr:
		if x.Op == token.ARROW {
			return f.receiveOk(lhs, x, define)
		}
	}
	return refuseAt(rhs.Pos(), gapMultiResult, "two values from %T", rhs)
}

// optional lowers v, ok := <T? expression>.
func (f *fn) optional(code, zero string, lhs []ast.Expr, define bool) error {
	value, _ := lhs[0].(*ast.Ident)
	ok, _ := lhs[1].(*ast.Ident)
	if value != nil && value.Name == "_" && ok != nil {
		if ok.Name == "_" {
			f.line("_ = %s;", code)
			return nil
		}
		return f.store(ok, paren(code)+" != null", define)
	}
	// Keep the lookup ahead of any assignment to a field or index, and
	// evaluate it just once when both results are used.
	if ok == nil || ok.Name != "_" || value == nil {
		t := f.temp("found")
		f.line("final %s = %s;", t, code)
		if err := f.store(lhs[1], t+" != null", define); err != nil {
			return err
		}
		if value != nil && value.Name == "_" {
			return nil
		}
		code = t
	}
	if zero == "" {
		return refuseAt(lhs[0].Pos(), gapSignature, "the value has no zero to stand for a miss")
	}
	if zero != "null" {
		code = paren(code) + " ?? " + zero
	}
	return f.store(lhs[0], code, define)
}

// spread lowers a, b := f() for an f that returns an object of its values.
// A last error value comes back from the throw, as in capture.
func (f *fn) spread(c callText, lhs []ast.Expr, define bool) error {
	n := len(c.rule.Tuple)
	got := f.temp("got")
	if !c.rule.Raises {
		f.line("final %s = %s;", got, c.code)
		for i, field := range c.rule.Tuple {
			if err := f.store(lhs[i], got+"."+field.Name, define); err != nil {
				return err
			}
		}
		return nil
	}
	targets := make([]string, n)
	for i, field := range c.rule.Tuple {
		bt, err := f.buzzType(field.Var.Type())
		if err != nil {
			return err
		}
		if targets[i], err = f.declare(lhs[i], bt.Name, bt.Zero, define); err != nil {
			return err
		}
	}
	errTarget, err := f.declare(lhs[n], "any?", "null", define)
	if err != nil {
		return err
	}
	f.beginCapture(errTarget)
	f.line("final %s = %s;", got, c.code)
	for i, field := range c.rule.Tuple {
		if targets[i] != "" {
			f.line("%s = %s.%s;", targets[i], got, field.Name)
		}
	}
	f.endCapture()
	return nil
}

// declare names what a captured value is assigned to. A new name is declared
// as a var at zero; the blank name is "".
func (f *fn) declare(e ast.Expr, typ, zero string, define bool) (string, error) {
	id, ok := e.(*ast.Ident)
	if ok && id.Name == "_" {
		return "", nil
	}
	if ok && define && f.info.Defs[id] != nil {
		f.line("var %s: %s = %s;", ident(id.Name), typ, zero)
		return ident(id.Name), nil
	}
	return f.target(e)
}

// A Go error can hold the original host value. Converting it to a diagnostic
// here would lose its identity before the caller can inspect it.
func (f *fn) beginCapture(target string) {
	f.u.helper("results")
	if target == "" {
		target = "_"
	}
	f.line("%s = %s\\capture(fun () > void !> any {", target, f.u.shim)
	f.depth++
}

func (f *fn) endCapture() {
	f.depth--
	f.line("});")
}

// capture lowers v, err := f() for an f declared !> any: Go's error value
// comes back from the throw.
func (f *fn) capture(c callText, value, errExpr ast.Expr, define bool) error {
	var valTarget string
	if value != nil {
		bt, err := f.buzzType(f.exprType(value))
		if err != nil {
			return err
		}
		if valTarget, err = f.declare(value, bt.Name, bt.Zero, define); err != nil {
			return err
		}
	}
	errTarget, err := f.declare(errExpr, "any?", "null", define)
	if err != nil {
		return err
	}
	if c.pair != "" {
		if valTarget == "" && errTarget == "" {
			f.line("_ = %s;", c.pair)
			return nil
		}
		pair := f.temp("pair")
		f.line("final %s = %s;", pair, c.pair)
		if valTarget != "" {
			f.line("%s = %s.value;", valTarget, pair)
		}
		if errTarget != "" {
			f.line("%s = %s.error;", errTarget, pair)
		}
		return nil
	}
	f.beginCapture(errTarget)
	if valTarget != "" {
		f.line("%s = %s;", valTarget, c.code)
	} else {
		f.line("%s;", c.code)
	}
	f.endCapture()
	return nil
}

// retTuple lowers a return of two or more values as one object.
func (f *fn) retTuple(s *ast.ReturnStmt, results []ast.Expr) error {
	n := len(f.res.Tuple)
	if len(results) == 1 {
		// return g() where g returns the same object: Buzz passes it on.
		call, ok := ast.Unparen(results[0]).(*ast.CallExpr)
		if !ok {
			return refuseAt(s.Pos(), gapMultiResult, "returning one value for %d results", n)
		}
		c, err := f.call(call)
		if err != nil {
			return err
		}
		if len(c.rule.Tuple) != n || c.rule.Raises != f.res.Raises {
			return refuseAt(s.Pos(), gapMultiResult, "the call's results do not match the function's")
		}
		if c.rule.Type == f.res.Type {
			f.line("return %s;", c.code)
			return nil
		}
		// The callee names its results differently, so the object is rebuilt.
		got := f.temp("got")
		f.line("final %s = %s;", got, c.code)
		fields := make([]string, 0, n)
		for i, field := range f.res.Tuple {
			fields = append(fields, field.Name+" = "+got+"."+c.rule.Tuple[i].Name)
		}
		f.line("return .{ %s };", strings.Join(fields, ", "))
		return nil
	}
	fields := make([]string, 0, n)
	for i, field := range f.res.Tuple {
		val, err := f.value(results[i], field.Var.Type())
		if err != nil {
			return err
		}
		fields = append(fields, field.Name+" = "+val)
	}
	object := ".{ " + strings.Join(fields, ", ") + " }"
	if f.res.Raises {
		return f.retError(results[n], object)
	}
	f.line("return %s;", object)
	return nil
}

func (f *fn) ret(s *ast.ReturnStmt) error {
	results := s.Results
	if f.views[f.res.Value] && len(results) == 1 {
		value, err := f.headerValue(results[0], f.res.Value.Type())
		if err != nil {
			return err
		}
		f.line("return %s;", value)
		return nil
	}
	if len(results) == 0 && len(f.named) > 0 {
		for _, v := range f.named {
			id := ast.NewIdent(v.Name())
			f.info.Uses[id] = v
			f.info.Types[id] = types.TypeAndValue{Type: v.Type()}
			results = append(results, id)
		}
	}
	if len(f.res.Tuple) > 0 {
		return f.retTuple(s, results)
	}
	if len(results) == 1 && (f.res.Optional || (f.res.Raises && f.res.Value != nil)) {
		// return g() where g has the same result shape: Buzz passes it on.
		call, ok := ast.Unparen(results[0]).(*ast.CallExpr)
		if !ok {
			return refuseAt(s.Pos(), gapMultiResult, "returning one value for two results")
		}
		c, err := f.call(call)
		if err != nil {
			return err
		}
		if c.rule.Raises != f.res.Raises || c.rule.Optional != f.res.Optional {
			return refuseAt(s.Pos(), gapMultiResult, "the call's results do not match the function's")
		}
		f.line("return %s;", c.code)
		return nil
	}
	switch {
	case f.res.Value == nil && !f.res.Raises:
		f.line("return;")
		return nil
	case f.res.Value == nil:
		return f.retError(results[0], "")
	case f.res.Raises:
		val, err := f.value(results[0], f.res.Value.Type())
		if err != nil {
			return err
		}
		return f.retError(results[1], val)
	case f.res.Optional:
		val, err := f.value(results[0], f.res.Value.Type())
		if err != nil {
			return err
		}
		ok := results[1]
		if tv := f.info.Types[ok]; tv.Value != nil {
			if constant.BoolVal(tv.Value) {
				f.line("return %s;", val)
			} else {
				f.line("return null;")
			}
			return nil
		}
		cond, err := f.expr(ok)
		if err != nil {
			return err
		}
		f.line("return if (%s) %s else null;", cond, val)
		return nil
	}
	val, err := f.value(results[0], f.res.Value.Type())
	if err != nil {
		return err
	}
	f.line("return %s;", val)
	return nil
}

// retError lowers returning an error beside val: nil returns val, a
// certain error throws it, anything else checks first.
func (f *fn) retError(errExpr ast.Expr, val string) error {
	plain := "return;"
	if val != "" {
		plain = "return " + val + ";"
	}
	if isNil(f.info, errExpr) {
		f.line("%s", plain)
		return nil
	}
	if call, ok := ast.Unparen(errExpr).(*ast.CallExpr); ok && val == "" {
		c, ok, err := f.raisingCall(call)
		if err != nil {
			return err
		}
		if ok && c.rule.Raises && c.rule.Type == "void" {
			f.line("%s;", c.code)
			f.line("return;")
			return nil
		}
	}
	e, err := f.expr(errExpr)
	if err != nil {
		return err
	}
	if f.certainError(errExpr) {
		if _, isCall := ast.Unparen(errExpr).(*ast.CallExpr); !isCall {
			e = paren(e) + "!"
		}
		f.line("throw %s;", e)
		return nil
	}
	if _, isIdent := ast.Unparen(errExpr).(*ast.Ident); !isIdent {
		t := f.temp("failure")
		f.line("final %s = %s;", t, e)
		e = t
	}
	thrown := f.temp("thrown")
	f.line("if (%s -> %s) {", e, thrown)
	f.depth++
	f.line("throw %s;", thrown)
	f.depth--
	f.line("}")
	f.line("%s", plain)
	return nil
}

// certainError reports whether e cannot be nil.
func (f *fn) certainError(e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		if obj := calleeObj(f.info, x); obj != nil && obj.Pkg() != nil {
			switch obj.Pkg().Path() + "." + obj.Name() {
			case "errors.New", "fmt.Errorf":
				return true
			}
		}
	case *ast.UnaryExpr:
		return x.Op == token.AND
	case *ast.CompositeLit:
		return true
	case *ast.Ident, *ast.SelectorExpr:
		v, ok := f.info.ObjectOf(selIdent(x)).(*types.Var)
		return ok && v.Pkg() != nil && v.Parent() == v.Pkg().Scope() && strings.HasPrefix(v.Name(), "Err")
	}
	return false
}

func selIdent(e ast.Expr) *ast.Ident {
	switch x := e.(type) {
	case *ast.Ident:
		return x
	case *ast.SelectorExpr:
		return x.Sel
	}
	return nil
}

func isNil(info *types.Info, e ast.Expr) bool {
	return info.Types[ast.Unparen(e)].IsNil()
}

func (f *fn) ifStmt(s *ast.IfStmt) error {
	if s.Init != nil {
		f.line("{")
		f.depth++
		if err := f.stmt(s.Init); err != nil {
			return err
		}
	}
	cond, err := f.expr(s.Cond)
	if err != nil {
		return err
	}
	f.line("if (%s) {", cond)
	if err := f.block(s.Body.List); err != nil {
		return err
	}
	if err := f.elseChain(s.Else); err != nil {
		return err
	}
	if s.Init != nil {
		f.depth--
		f.line("}")
	}
	return nil
}

func (f *fn) elseChain(e ast.Stmt) error {
	switch x := e.(type) {
	case nil:
		f.line("}")
		return nil
	case *ast.BlockStmt:
		f.line("} else {")
		if err := f.block(x.List); err != nil {
			return err
		}
		f.line("}")
		return nil
	case *ast.IfStmt:
		if x.Init != nil {
			f.line("} else {")
			f.depth++
			if err := f.ifStmt(x); err != nil {
				return err
			}
			f.depth--
			f.line("}")
			return nil
		}
		cond, err := f.expr(x.Cond)
		if err != nil {
			return err
		}
		f.line("} else if (%s) {", cond)
		if err := f.block(x.Body.List); err != nil {
			return err
		}
		return f.elseChain(x.Else)
	}
	return refuseAt(e.Pos(), gapStatement, "else %T", e)
}

func (f *fn) forStmt(s *ast.ForStmt) error {
	if s.Init == nil && s.Post == nil {
		cond := "true"
		if s.Cond != nil {
			var err error
			if cond, err = f.expr(s.Cond); err != nil {
				return err
			}
		}
		f.line("while (%s) {", cond)
		if err := f.block(s.Body.List); err != nil {
			return err
		}
		f.line("}")
		return nil
	}
	init, ok := s.Init.(*ast.AssignStmt)
	if s.Init != nil && (!ok || init.Tok != token.DEFINE || len(init.Lhs) != 1 || len(init.Rhs) != 1) {
		return f.forInit(s)
	}
	head := ""
	if init != nil {
		obj := f.info.Defs[init.Lhs[0].(*ast.Ident)]
		bt, err := f.buzzType(obj.Type())
		if err != nil {
			return err
		}
		val, err := f.value(init.Rhs[0], obj.Type())
		if err != nil {
			return err
		}
		head = fmt.Sprintf("var %s: %s = %s", ident(obj.Name()), bt.Name, val)
	}
	cond := "true"
	if s.Cond != nil {
		var err error
		if cond, err = f.expr(s.Cond); err != nil {
			return err
		}
	}
	post := ""
	if s.Post != nil {
		switch p := s.Post.(type) {
		case *ast.IncDecStmt:
			target, err := f.target(p.X)
			if err != nil {
				return err
			}
			op := "+"
			if p.Tok == token.DEC {
				op = "-"
			}
			post = fmt.Sprintf("%s = %s %s 1", target, target, op)
		case *ast.AssignStmt:
			if len(p.Lhs) != 1 || p.Tok == token.DEFINE {
				return f.forPost(s)
			}
			target, err := f.target(p.Lhs[0])
			if err != nil {
				return err
			}
			rhs, err := f.expr(p.Rhs[0])
			if err != nil {
				return err
			}
			op := strings.TrimSuffix(p.Tok.String(), "=")
			if p.Tok == token.ASSIGN {
				post = fmt.Sprintf("%s = %s", target, rhs)
			} else if name := f.intSupport(op, f.exprType(p.Lhs[0]), p.Rhs[0]); name != "" {
				post = fmt.Sprintf("%s = %s", target, f.supportCall(name, target, rhs))
			} else {
				post = fmt.Sprintf("%s = %s %s %s", target, target, op, paren(rhs))
			}
		default:
			return f.forPostKind(s)
		}
	}
	f.line("for (%s; %s; %s) {", head, cond, post)
	if err := f.block(s.Body.List); err != nil {
		return err
	}
	f.line("}")
	return nil
}

func (f *fn) rangeStmt(s *ast.RangeStmt) error {
	if s.Tok == token.ASSIGN {
		return f.rangeAssign(s)
	}
	name := func(e ast.Expr) string {
		if id, ok := e.(*ast.Ident); ok && id.Name != "_" {
			return ident(id.Name)
		}
		return ""
	}
	key, val := name(s.Key), name(s.Value)
	over, err := f.deref(s.X)
	if err != nil {
		return err
	}
	switch t := f.exprType(s.X).Underlying().(type) {
	case *types.Basic:
		if t.Info()&types.IsInteger == 0 {
			return f.rangeString(s, key, val, over)
		}
		if key == "" {
			key = f.temp("i")
		}
		f.line("for (var %s: int = 0; %s < %s; %s = %s + 1) {", key, key, paren(over), key, key)
	case *types.Slice, *types.Array, *types.Pointer:
		switch {
		case f.isView(s.X):
			if key == "" {
				key = f.temp("i")
			}
			view := f.temp("view")
			f.line("final %s = %s;", view, over)
			f.line("for (var %s: int = 0; %s < %s.size; %s = %s + 1) {", key, key, view, key, key)
			if val != "" {
				f.line("    final %s = %s.data[%s.start + %s];", val, view, view, key)
			}
		case val == "":
			if key == "" {
				key = f.temp("i")
			}
			f.line("for (var %s: int = 0; %s < %s.len(); %s = %s + 1) {", key, key, over, key, key)
		case key == "":
			f.line("foreach (%s in %s) {", val, over)
		default:
			f.line("foreach (%s, %s in %s) {", key, val, over)
		}
	case *types.Map:
		if key == "" {
			key = f.temp("key")
		}
		if val == "" {
			val = f.temp("unused")
		}
		f.line("foreach (%s, %s in %s) {", key, val, over)
	case *types.Chan:
		return f.rangeChan(s)
	case *types.Signature:
		return f.rangeFunc(s)
	default:
		return refuseAt(s.Pos(), gapStatement, "range over %s", t)
	}
	if err := f.block(s.Body.List); err != nil {
		return err
	}
	f.line("}")
	return nil
}

// switchStmt lowers a switch to an if chain, since Buzz has no switch.
func (f *fn) switchStmt(s *ast.SwitchStmt) error {
	if err := f.refuseBreakIn(s.Body); err != nil {
		return err
	}
	bound := s.Tag != nil && !pure(s.Tag)
	block := s.Init != nil || bound
	if block {
		f.line("{")
		f.depth++
	}
	if s.Init != nil {
		if err := f.stmt(s.Init); err != nil {
			return err
		}
	}
	tag := ""
	if s.Tag != nil {
		val, err := f.expr(s.Tag)
		if err != nil {
			return err
		}
		tag = val
		if bound {
			tag = f.temp("tag")
			f.line("final %s = %s;", tag, val)
		}
	}
	var cases []caseArm
	for _, st := range s.Body.List {
		cc := st.(*ast.CaseClause)
		arm := caseArm{clause: cc, skippable: true}
		for _, e := range cc.List {
			arm.skippable = arm.skippable && pure(e)
			v, err := f.expr(e)
			if err != nil {
				return err
			}
			if tag != "" {
				v = tag + " == " + paren(v)
			} else if b, ok := ast.Unparen(e).(*ast.BinaryExpr); len(cc.List) > 1 || ok && b.Op == token.LOR {
				v = paren(v)
			}
			arm.conds = append(arm.conds, v)
		}
		cases = append(cases, arm)
	}
	if err := f.ifChain(cases, nil); err != nil {
		return err
	}
	if block {
		f.depth--
		f.line("}")
	}
	return nil
}

type caseArm struct {
	clause *ast.CaseClause
	conds  []string
	// skippable marks an arm whose conditions have no effect, so an empty
	// body lets the chain drop it.
	skippable bool
}

// ifChain writes a switch's arms as if / else if / else; prelude writes
// what an arm declares before its body.
func (f *fn) ifChain(arms []caseArm, prelude func(*ast.CaseClause) error) error {
	var def *caseArm
	var skipped []string
	first := true
	for i := range arms {
		arm := arms[i]
		if arm.clause.List == nil {
			def = &arms[i]
			continue
		}
		if arm.skippable && len(arm.clause.Body) == 0 {
			skipped = append(skipped, arm.conds...)
			continue
		}
		cond := strings.Join(arm.conds, " or ")
		if len(skipped) > 0 {
			if len(arm.conds) > 1 {
				cond = "(" + cond + ")"
			}
			cond = "!(" + strings.Join(skipped, " or ") + ") and " + cond
		}
		kw := "} else if"
		if first {
			kw = "if"
		}
		first = false
		f.line("%s (%s) {", kw, cond)
		if err := f.armBody(arm.clause, prelude); err != nil {
			return err
		}
	}
	if def != nil {
		switch {
		case len(skipped) > 0 && first:
			f.line("if (!(%s)) {", strings.Join(skipped, " or "))
		case len(skipped) > 0:
			f.line("} else if (!(%s)) {", strings.Join(skipped, " or "))
		case first:
			f.line("{")
		default:
			f.line("} else {")
		}
		if err := f.armBody(def.clause, prelude); err != nil {
			return err
		}
	}
	if def != nil || !first {
		f.line("}")
	}
	return nil
}

func (f *fn) armBody(cc *ast.CaseClause, prelude func(*ast.CaseClause) error) error {
	for _, st := range cc.Body {
		if b, ok := st.(*ast.BranchStmt); ok && b.Tok == token.FALLTHROUGH {
			return f.fallthroughStmt(b)
		}
	}
	f.depth++
	defer func() { f.depth-- }()
	if prelude != nil {
		if err := prelude(cc); err != nil {
			return err
		}
	}
	return f.stmts(cc.Body)
}

// refuseBreakIn refuses a break that ends a switch, which an if chain would
// turn into a break of the enclosing loop.
func (f *fn) refuseBreakIn(body *ast.BlockStmt) error {
	var err error
	walk := func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ForStmt, *ast.RangeStmt, *ast.FuncLit, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			return false
		case *ast.BranchStmt:
			if x.Tok == token.BREAK && x.Label == nil && err == nil {
				err = switchBreak(x)
			}
		}
		return true
	}
	for _, st := range body.List {
		for _, inner := range st.(*ast.CaseClause).Body {
			ast.Inspect(inner, walk)
		}
	}
	return err
}

func (f *fn) typeSwitch(s *ast.TypeSwitchStmt) error {
	if err := f.refuseBreakIn(s.Body); err != nil {
		return err
	}
	var bound *ast.Ident
	var x ast.Expr
	switch a := s.Assign.(type) {
	case *ast.AssignStmt:
		bound = a.Lhs[0].(*ast.Ident)
		x = a.Rhs[0].(*ast.TypeAssertExpr).X
	case *ast.ExprStmt:
		x = a.X.(*ast.TypeAssertExpr).X
	}
	f.line("{")
	f.depth++
	if s.Init != nil {
		if err := f.stmt(s.Init); err != nil {
			return err
		}
	}
	val, err := f.expr(x)
	if err != nil {
		return err
	}
	subject := f.temp("subject")
	f.line("final %s = %s;", subject, val)
	var arms []caseArm
	for _, st := range s.Body.List {
		cc := st.(*ast.CaseClause)
		arm := caseArm{clause: cc}
		for _, e := range cc.List {
			if isNil(f.info, e) {
				arm.conds = append(arm.conds, subject+" == null")
				continue
			}
			bt, err := f.buzzType(f.exprType(e))
			if err != nil {
				return err
			}
			arm.conds = append(arm.conds, subject+" is "+bareType(bt.Name))
		}
		arms = append(arms, arm)
	}
	prelude := func(cc *ast.CaseClause) error {
		if bound == nil {
			return nil
		}
		obj := f.info.Implicits[cc]
		if obj == nil || !f.used(obj, cc.Body) {
			return nil
		}
		if len(cc.List) == 1 && !isNil(f.info, cc.List[0]) {
			bt, err := f.buzzType(obj.Type())
			if err != nil {
				return err
			}
			if !bt.Nullable {
				f.line("final %s = (%s as? %s)!;", ident(bound.Name), subject, bareType(bt.Name))
				return nil
			}
		}
		f.line("final %s = %s;", ident(bound.Name), subject)
		return nil
	}
	if err := f.ifChain(arms, prelude); err != nil {
		return err
	}
	f.depth--
	f.line("}")
	return nil
}

func (f *fn) used(obj types.Object, body []ast.Stmt) bool {
	found := false
	for _, st := range body {
		ast.Inspect(st, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && f.info.Uses[id] == obj {
				found = true
			}
			return !found
		})
	}
	return found
}

// bareType strips the mut and ? a declaration carries, leaving the name an
// is or as? test takes.
func bareType(name string) string {
	return strings.TrimSuffix(strings.TrimPrefix(name, "mut "), "?")
}

// paren groups lowered text used as an operand or receiver. A space outside
// every bracket and string means an operator sits at the top level.
func paren(s string) string {
	if hasTopLevelSpace(s) {
		return "(" + s + ")"
	}
	return s
}

func hasTopLevelSpace(s string) bool {
	// A string on the stack holds its interpolations, which reopen code.
	var stack []byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		inString := len(stack) > 0 && stack[len(stack)-1] == '"'
		switch {
		case inString && c == '\\':
			i++
		case inString && c == '"':
			stack = stack[:len(stack)-1]
		case inString && c == '{':
			stack = append(stack, c)
		case inString:
		case c == '"' || c == '(' || c == '[' || c == '{':
			stack = append(stack, c)
		case c == ')' || c == ']' || c == '}':
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case c == ' ' && len(stack) == 0:
			return true
		}
	}
	return false
}

// lowerValue lowers a package-level constant or variable; "" for an enum's
// constant, which its enum declares.
func (u *unit) lowerValue(vs *ast.ValueSpec, name *ast.Ident) (string, error) {
	obj := u.pkg.TypesInfo.Defs[name]
	f := u.newFunction()
	export := ""
	if name.IsExported() {
		export = "export "
	}
	if c, ok := obj.(*types.Const); ok {
		if n, ok := types.Unalias(c.Type()).(*types.Named); ok {
			if _, isEnum := u.g.enums[n.Obj()]; isEnum {
				return "", nil
			}
		}
		bt, err := f.buzzType(c.Type())
		if err != nil {
			return "", err
		}
		val, err := f.constant(c.Val(), c.Type(), name.Pos())
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%sfinal %s: %s = %s;\n", export, ident(name.Name), bt.Name, val), nil
	}
	if len(vs.Values) != 0 && len(vs.Values) != len(vs.Names) {
		return valuesFromCall(name)
	}
	bt, err := f.buzzType(obj.Type())
	if err != nil {
		return "", err
	}
	val := bt.Zero
	for i, n := range vs.Names {
		if n == name && len(vs.Values) > 0 {
			if val, err = f.value(vs.Values[i], obj.Type()); err != nil {
				return "", err
			}
		}
	}
	if f.b.Len() > 0 {
		return valueNeedsStatements(name)
	}
	if val == "" {
		return "", refuseAt(name.Pos(), gapSignature, "var %s: %s has no zero value", name.Name, bt.Name)
	}
	keyword := "final"
	if u.assigned[obj] {
		keyword = "var"
	}
	return fmt.Sprintf("%s%s %s: %s = %s;\n", export, keyword, ident(name.Name), bt.Name, val), nil
}
