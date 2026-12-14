package buzzgen

import (
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/packages"
)

// Compute parameter and result layouts before emitting any package. A caller
// can require a window even when the callee only indexes its argument.
func (g *generator) planSlices(order []*packages.Package) {
	p := slicePlan{functions: make(map[*types.Func]bool)}
	for _, pkg := range order {
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				obj, ok := pkg.TypesInfo.Defs[fd.Name].(*types.Func)
				if !ok || obj.Signature().Variadic() || fd.Type.TypeParams != nil {
					continue
				}
				p.functions[obj] = true
			}
		}
	}
	for _, pkg := range order {
		f := (&unit{pkg: pkg, g: g}).newFunction()
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				obj, _ := f.info.Defs[fd.Name].(*types.Func)
				if !p.functions[obj] {
					continue
				}
				sig := obj.Signature()
				for i := range sig.Params().Len() {
					param := sig.Params().At(i)
					if isSliceVar(param) {
						p.use(param).local = true
						p.use(param).borrowed = true
					}
				}
				p.result = sliceResult(sig)
				if p.result != nil {
					p.use(p.result).local = true
				}
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					if _, nested := n.(*ast.FuncLit); nested {
						for child := range ast.Preorder(n) {
							if id, ok := child.(*ast.Ident); ok {
								if use := p.uses[f.info.Uses[id]]; use != nil {
									use.escapes = true
								}
							}
						}
						return false
					}
					p.observe(f, n)
					return true
				})
			}
		}
	}
	g.slices = p.layouts()
}

func isSliceVar(v *types.Var) bool {
	_, ok := v.Type().Underlying().(*types.Slice)
	return ok
}

func sliceResult(sig *types.Signature) *types.Var {
	if sig.Results().Len() != 1 {
		return nil
	}
	result := sig.Results().At(0)
	if result.Name() != "" || !isSliceVar(result) {
		return nil
	}
	return result
}

func (p *slicePlan) boundary(f *fn, dst types.Object, value ast.Expr) {
	switch x := ast.Unparen(value).(type) {
	case *ast.CallExpr:
		if callee, ok := calleeObj(f.info, x).(*types.Func); ok && p.functions[callee] {
			if result := sliceResult(callee.Signature()); result != nil {
				p.connect(dst, result)
				return
			}
		}
		if isBuiltin(f.info, x, "make") {
			return
		}
		if isBuiltin(f.info, x, "append") && !x.Ellipsis.IsValid() {
			p.use(dst).resliced = true
			p.boundary(f, dst, x.Args[0])
			return
		}
	case *ast.SliceExpr:
		p.use(dst).resliced = true
		p.boundary(f, dst, x.X)
		return
	case *ast.Ident:
		if isNil(f.info, x) {
			return
		}
		if src := f.info.Uses[x]; src != nil {
			p.connect(dst, src)
			p.allowed[x] = true
			return
		}
	case *ast.CompositeLit:
		return
	}
	p.use(dst).escapes = true
}

func (p *slicePlan) connect(dst, src types.Object) {
	if dst == src {
		return
	}
	a, b := p.use(dst), p.use(src)
	a.aliases = append(a.aliases, src)
	b.aliases = append(b.aliases, dst)
}

type sliceLayout struct {
	views   map[types.Object]bool
	private map[types.Object]bool
	rebound map[types.Object]bool
}

func (p *slicePlan) layouts() sliceLayout {
	var layout sliceLayout
	for obj, use := range p.uses {
		if !use.local || use.escapes {
			p.exclude(obj)
		}
	}
	for obj := range p.uses {
		group := []types.Object{obj}
		need := false
		for i := 0; i < len(group); i++ {
			v := group[i]
			use := p.uses[v]
			if use == nil {
				continue
			}
			delete(p.uses, v)
			shared := use.ranged || use.borrowed
			need = need || use.resliced || shared && (use.rebound || use.popped)
			if use.popped && !shared && !use.resliced {
				if layout.private == nil {
					layout.private = make(map[types.Object]bool)
				}
				layout.private[v] = true
			}
			if use.rebound {
				if layout.rebound == nil {
					layout.rebound = make(map[types.Object]bool)
				}
				layout.rebound[v] = true
			}
			group = append(group, use.aliases...)
		}
		if need {
			if layout.views == nil {
				layout.views = make(map[types.Object]bool)
			}
			for _, v := range group {
				layout.views[v] = true
				delete(layout.private, v)
			}
		}
	}
	return layout
}

func (f *fn) headerType(t types.Type) (string, error) {
	elem, err := f.buzzType(t.Underlying().(*types.Slice).Elem())
	if err != nil {
		return "", err
	}
	return "obj{data: mut [" + elem.Name + "], start: int, size: int, limit: int}", nil
}

func (f *fn) headerValue(e ast.Expr, t types.Type) (string, error) {
	f.u.helper("views")
	elem := t.Underlying().(*types.Slice).Elem()
	bt, err := f.buzzType(elem)
	if err != nil {
		return "", err
	}
	return f.viewValue(ast.Unparen(e), elem, bt.Name, bt.Zero)
}
