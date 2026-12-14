package buzzgen

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

func viewsFamily() family {
	return family{name: "views", support: viewsSupport}
}

type sliceUse struct {
	aliases  []types.Object
	local    bool
	escapes  bool
	rebound  bool
	resliced bool
	popped   bool
	ranged   bool
	borrowed bool
}

type slicePlan struct {
	functions map[*types.Func]bool
	result    *types.Var
	uses      map[types.Object]*sliceUse
	allowed   map[*ast.Ident]bool
}

func (p *slicePlan) use(obj types.Object) *sliceUse {
	if p.uses == nil {
		p.uses = make(map[types.Object]*sliceUse)
		p.allowed = make(map[*ast.Ident]bool)
	}
	if p.uses[obj] == nil {
		p.uses[obj] = &sliceUse{}
	}
	return p.uses[obj]
}

// Parents mark their operands before the walk reaches the identifiers.
// An unrecognized use keeps the whole group on ordinary lists.
func (p *slicePlan) observe(f *fn, n ast.Node) {
	switch x := n.(type) {
	case *ast.AssignStmt:
		p.assignment(f, x)
	case *ast.ValueSpec:
		if len(x.Names) == 1 && len(x.Values) == 0 {
			obj := f.info.Defs[x.Names[0]]
			if obj != nil {
				if _, ok := obj.Type().Underlying().(*types.Slice); ok {
					p.use(obj).local = true
				}
			}
		}
		if len(x.Names) == 1 && len(x.Values) == 1 {
			p.assignment(f, &ast.AssignStmt{Lhs: []ast.Expr{x.Names[0]}, Tok: token.DEFINE, Rhs: x.Values})
		}
	case *ast.RangeStmt:
		if id, ok := x.X.(*ast.Ident); ok && x.Tok != token.ASSIGN {
			if use := p.uses[f.info.Uses[id]]; use != nil {
				use.ranged = true
				p.allowed[id] = true
			}
		}
	case *ast.IndexExpr:
		if id, ok := x.X.(*ast.Ident); ok && p.allowed != nil {
			p.allowed[id] = true
		}
	case *ast.ReturnStmt:
		if p.result != nil && len(x.Results) == 1 {
			p.boundary(f, p.result, x.Results[0])
		}
	case *ast.CallExpr:
		if callee, ok := calleeObj(f.info, x).(*types.Func); ok && p.functions[callee] {
			params := callee.Signature().Params()
			if len(x.Args) == params.Len() {
				for i, arg := range x.Args {
					if isSliceVar(params.At(i)) {
						p.boundary(f, params.At(i), arg)
					}
				}
			}
		}
		if len(x.Args) == 1 && isBuiltin(f.info, x, "cap") {
			if call, ok := ast.Unparen(x.Args[0]).(*ast.CallExpr); ok {
				if callee, ok := calleeObj(f.info, call).(*types.Func); ok && p.functions[callee] {
					if result := sliceResult(callee.Signature()); result != nil {
						p.use(result).resliced = true
					}
				}
			}
		}
		if len(x.Args) != 1 || p.allowed == nil {
			return
		}
		id, ok := x.Args[0].(*ast.Ident)
		if !ok {
			return
		}
		if use := p.uses[f.info.Uses[id]]; use != nil {
			if isBuiltin(f.info, x, "cap") {
				use.resliced = true
				p.allowed[id] = true
			} else if isBuiltin(f.info, x, "len") {
				p.allowed[id] = true
			}
		}
	case *ast.Ident:
		if use := p.uses[f.info.Uses[x]]; use != nil && !p.allowed[x] {
			use.escapes = true
		}
	}
}

func (p *slicePlan) assignment(f *fn, stmt *ast.AssignStmt) {
	if len(stmt.Lhs) != 1 || len(stmt.Rhs) != 1 {
		return
	}
	dst, ok := stmt.Lhs[0].(*ast.Ident)
	if !ok || dst.Name == "_" {
		return
	}
	obj := f.info.ObjectOf(dst)
	if obj == nil {
		return
	}
	if _, ok := obj.Type().Underlying().(*types.Slice); !ok {
		return
	}
	use := p.use(obj)
	var base ast.Expr
	switch rhs := stmt.Rhs[0].(type) {
	case *ast.CompositeLit:
	case *ast.SliceExpr:
		base = rhs.X
		if f.dropsLast(rhs, obj) {
			use.popped = true
		} else {
			use.resliced = true
		}
	case *ast.Ident:
		base = rhs
	case *ast.CallExpr:
		if isBuiltin(f.info, rhs, "append") {
			if rhs.Ellipsis.IsValid() {
				data := rhs.Args[1]
				if slice, ok := data.(*ast.SliceExpr); ok {
					data = slice.X
				}
				if _, ok := f.exprType(data).Underlying().(*types.Slice); !ok || !p.link(f, obj, data) {
					return
				}
				use.resliced = true
			}
			base = rhs.Args[0]
			use.rebound = stmt.Tok == token.ASSIGN || use.rebound
		} else if !isBuiltin(f.info, rhs, "make") {
			p.boundary(f, obj, rhs)
		}
	default:
		return
	}
	if base != nil && !p.link(f, obj, base) {
		p.boundary(f, obj, base)
	}
	p.allowed[dst] = true
	if stmt.Tok == token.DEFINE {
		use.local = true
	}
}

func (p *slicePlan) link(f *fn, dst types.Object, base ast.Expr) bool {
	id, ok := base.(*ast.Ident)
	if !ok {
		return false
	}
	src := f.info.Uses[id]
	if src == nil {
		return false
	}
	if src != dst {
		p.use(dst).borrowed = true
		p.use(src).borrowed = true
	}
	p.connect(dst, src)
	p.allowed[id] = true
	return true
}

func (p *slicePlan) exclude(obj types.Object) {
	queue := []types.Object{obj}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		if use := p.uses[next]; use != nil {
			delete(p.uses, next)
			queue = append(queue, use.aliases...)
		}
	}
}

func (f *fn) isView(e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return f.views[f.info.ObjectOf(x)]
	case *ast.CallExpr:
		if callee, ok := calleeObj(f.info, x).(*types.Func); ok {
			return f.views[sliceResult(callee.Signature())]
		}
	case *ast.SliceExpr:
		return f.isView(x.X)
	}
	return false
}

func (f *fn) viewIndex(x *ast.IndexExpr, write bool) (string, error) {
	f.u.helper("views")
	elem, err := f.buzzType(f.exprType(x))
	if err != nil {
		return "", err
	}
	base, err := f.expr(x.X)
	if err != nil {
		return "", err
	}
	index, err := f.expr(x.Index)
	if err != nil {
		return "", err
	}
	if _, simple := ast.Unparen(x.X).(*ast.Ident); !simple {
		if !write {
			return f.u.shim + `\readAt::<` + elem.Name + ">(" + base + ", index: " + index + ")", nil
		}
		temp := f.temp("view")
		f.line("final %s = %s;", temp, base)
		base = temp
	}
	return base + ".data[" + f.u.shim + `\position::<` + elem.Name + ">(" + base + ", index: " + index + ")]", nil
}

func (f *fn) assignView(id *ast.Ident, rhs ast.Expr, define bool) error {
	f.u.helper("views")
	obj := f.info.ObjectOf(id)
	elem := obj.Type().Underlying().(*types.Slice).Elem()
	bt, err := f.buzzType(elem)
	if err != nil {
		return err
	}
	value, err := f.viewValue(rhs, elem, bt.Name, bt.Zero)
	if err != nil {
		return err
	}
	if define {
		f.line("%s %s = %s;", f.binding(obj), ident(id.Name), value)
	} else {
		f.line("%s = %s;", ident(id.Name), value)
	}
	return nil
}

func (f *fn) viewValue(rhs ast.Expr, elem types.Type, name, zero string) (string, error) {
	call := func(fn, args string) string {
		return f.u.shim + `\` + fn + "::<" + name + ">(" + args + ")"
	}
	switch x := rhs.(type) {
	case nil:
		return call("backing", "mut [<"+name+">]"), nil
	case *ast.Ident:
		if isNil(f.info, x) {
			return call("backing", "mut [<"+name+">]"), nil
		}
		return f.expr(x)
	case *ast.SliceExpr:
		base, err := f.viewValue(x.X, elem, name, zero)
		if err != nil {
			return "", err
		}
		bounds := []string{"0", "null", "null"}
		for i, v := range []ast.Expr{x.Low, x.High, x.Max} {
			if v != nil {
				bounds[i], err = f.expr(v)
				if err != nil {
					return "", err
				}
			}
		}
		return call("reslice", base+", low: "+bounds[0]+", high: "+bounds[1]+", maximum: "+bounds[2]), nil
	case *ast.CallExpr:
		if isBuiltin(f.info, x, "append") {
			base, err := f.viewValue(x.Args[0], elem, name, zero)
			if err != nil {
				return "", err
			}
			if len(x.Args) == 1 {
				return base, nil
			}
			if zero == "" {
				return "", refuseAt(x.Pos(), gapExpression, "append: no zero value for %s", name)
			}
			var values string
			if x.Ellipsis.IsValid() {
				src, err := f.viewValue(x.Args[1], elem, name, zero)
				if err != nil {
					return "", err
				}
				values = call("snapshot", src)
			} else {
				var items []string
				for _, arg := range x.Args[1:] {
					value, err := f.element(arg, elem)
					if err != nil {
						return "", err
					}
					items = append(items, value)
				}
				values = "[" + strings.Join(items, ", ") + "]"
			}
			return call("extend", base+", values: "+values+", zero: fun () > "+name+" => "+zero), nil
		}
		if !isBuiltin(f.info, x, "make") {
			return f.expr(x)
		}
		if len(x.Args) == 3 {
			if zero == "" {
				return "", refuseAt(x.Pos(), gapExpression, "make: no zero value for %s", name)
			}
			size, err := f.expr(x.Args[1])
			if err != nil {
				return "", err
			}
			capacity, err := f.expr(x.Args[2])
			if err != nil {
				return "", err
			}
			return call("allocate", size+", capacity: "+capacity+", zero: fun () > "+name+" => "+zero), nil
		}
	}
	data, err := f.expr(rhs)
	if err != nil {
		return "", err
	}
	return call("backing", data), nil
}

const viewsSupport = `
export fun backing::<T>(data: mut [T]) > obj{data: mut [T], start: int, size: int, limit: int} {
    return .{ data = data, start = 0, size = data.len(), limit = data.len() };
}

export fun allocate::<T>(size: int, capacity: int, zero: fun () > T) > obj{data: mut [T], start: int, size: int, limit: int} {
    if (size < 0 or size > capacity) {
        std\panic("make: invalid slice length or capacity");
    }
    final data = mut [<T>];
    while (data.len() < capacity) { data.append(zero()); }
    return .{ data = data, start = 0, size = size, limit = capacity };
}

export fun reslice::<T>(s: obj{data: mut [T], start: int, size: int, limit: int}, low: int, high: int?, maximum: int?) > obj{data: mut [T], start: int, size: int, limit: int} {
    final end = high ?? s.size;
    final bound = maximum ?? s.limit;
    if (low < 0 or low > end or end > bound or bound > s.limit) {
        std\panic("slice bounds out of range");
    }
    return .{ data = s.data, start = s.start + low, size = end - low, limit = bound - low };
}

export fun position::<T>(s: obj{data: mut [T], start: int, size: int, limit: int}, index: int) > int {
    if (index < 0 or index >= s.size) {
        std\panic("index out of range");
    }
    return s.start + index;
}

export fun readAt::<T>(s: obj{data: mut [T], start: int, size: int, limit: int}, index: int) > T {
    return s.data[position::<T>(s, index: index)];
}

export fun snapshot::<T>(s: obj{data: mut [T], start: int, size: int, limit: int}) > [T] {
    return s.data.sub(s.start, len: s.size);
}

export fun extend::<T>(s: obj{data: mut [T], start: int, size: int, limit: int}, values: [T], zero: fun () > T) > obj{data: mut [T], start: int, size: int, limit: int} {
    final size = s.size + values.len();
    if (size > s.limit) {
        final data = s.data.sub(s.start, len: s.size).cloneMutable();
        foreach (item in values) { data.append(item); }
        final capacity = s.limit * 2;
        while (data.len() < capacity) { data.append(zero()); }
        return .{ data = data, start = 0, size = size, limit = data.len() };
    }
    foreach (i, item in values) { s.data[s.start + s.size + i] = item; }
    return .{ data = s.data, start = s.start, size = size, limit = s.limit };
}
`
