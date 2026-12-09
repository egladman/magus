package buzzgen

import (
	"go/ast"
	"go/constant"
	"go/types"
)

func (f *fn) exprs(list []ast.Expr) ([]string, error) {
	out := make([]string, len(list))
	for i, e := range list {
		v, err := f.expr(e)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (f *fn) elemType(list ast.Expr) (string, error) {
	s, ok := f.exprType(list).Underlying().(*types.Slice)
	if !ok {
		return "", refuseAt(list.Pos(), gapExpression, "%s is not a slice", f.exprType(list))
	}
	bt, err := f.buzzType(s.Elem())
	return bt.Name, err
}

func constIs(info *types.Info, e ast.Expr, want int64) bool {
	n, ok := constInt(info, e)
	return ok && n == want
}

func constInt(info *types.Info, e ast.Expr) (int64, bool) {
	tv := info.Types[e]
	if tv.Value == nil {
		return 0, false
	}
	return constant.Int64Val(tv.Value)
}

func (f *fn) stdCall(pkg, name string, x *ast.CallExpr) (callText, error) {
	rule, ok := callRule(pkg + "." + name)
	if !ok {
		return callText{}, foreign(x.Pos(), pkg, name)
	}
	return rule(f, x)
}

func isInteger(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsInteger != 0
}
