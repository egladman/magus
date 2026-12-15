package buzzgen

import (
	"go/ast"
	"go/types"
)

func resultsFamily() family {
	return family{name: "results", gaps: []Gap{gapMultiResult}, support: resultSupport}
}

const resultSupport = `
export fun capture(run: fun () > void !> any) > any? {
    try {
        run();
        return null;
    } catch (err: any) {
        return err;
    }
}
`

// optionalOfNullable is a (T, bool) result whose T lowered to bt, which is
// already nullable.
func optionalOfNullable(v *types.Var, bt BuzzType) (resultRule, error) {
	return resultRule{}, refusef(gapMultiResult, "(%s, bool): %s is already nullable, so T? cannot tell false from a nil value", v.Type(), bt.Name)
}

// raisingInExpr is a call that returns an error, used as an operand.
func (f *fn) raisingInExpr(x *ast.CallExpr, _ callText) (string, error) {
	return "", refuseAt(x.Pos(), gapMultiResult, "the error this call returns is used inside an expression; only an assignment or a return can take it")
}

// optionalInExpr is a (T, bool) call used as an operand.
func (f *fn) optionalInExpr(x *ast.CallExpr, _ callText) (string, error) {
	return "", refuseAt(x.Pos(), gapMultiResult, "a (T, bool) call used inside an expression; only v, ok := can take it")
}
