package buzzgen

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
)

func concurrencyFamily() family {
	return family{
		name: "concurrency",
		gaps: []Gap{gapGoroutine, gapChannel, gapSelect},
		packages: map[string]packageGap{
			"sync":        language("Buzz is single-threaded, so a lock guarding against a goroutine has nothing to lower to"),
			"sync/atomic": language("Buzz is single-threaded and has no atomic"),
			"context":     language("Buzz has no cancellation, deadline or context value, so a context that is read has nothing to lower to; one only passed along crosses as nothing"),
		},
	}
}

func (f *fn) goStmt(s *ast.GoStmt) error {
	return refuseAt(s.Pos(), gapGoroutine, "go statement: Buzz runs fibers on one thread and has no goroutine")
}

func (f *fn) selectStmt(s *ast.SelectStmt) error {
	return refuseAt(s.Pos(), gapSelect, "select: Buzz has no channels to select over")
}

func (f *fn) sendStmt(s *ast.SendStmt) error {
	return refuseAt(s.Pos(), gapChannel, "channel send: Buzz has no channel")
}

// receiveStmt is <-ch with its value dropped.
func (f *fn) receiveStmt(s *ast.ExprStmt) error {
	return refuseAt(s.Pos(), gapChannel, "channel receive: Buzz has no channel")
}

// receiveOk is v, ok := <-ch.
func (f *fn) receiveOk(_ []ast.Expr, x *ast.UnaryExpr, _ bool) error {
	return refuseAt(x.Pos(), gapChannel, "channel receive: Buzz has no channel")
}

func (f *fn) receiveValue(x *ast.UnaryExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapChannel, "channel receive: Buzz has no channel")
}

func (f *fn) makeChan(x *ast.CallExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapChannel, "make(chan): Buzz has no channel")
}

func (f *fn) closeChan(x *ast.CallExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapChannel, "close: Buzz has no channel")
}

func (f *fn) rangeChan(s *ast.RangeStmt) error {
	return refuseAt(s.Pos(), gapChannel, "range over a channel: Buzz has no channel")
}

func chanType(t *types.Chan, _ TypeOptions) (BuzzType, error) {
	return BuzzType{}, refusef(gapChannel, "channel %s: Buzz has no channel", t)
}

// isContext reports whether t is context.Context.
func isContext(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "context" && n.Obj().Name() == "Context"
}

// passesContext reports whether e is a context that only travels: a
// context.Context variable, or a context.Background() or context.TODO()
// call. Such an argument is dropped along with its parameter.
func (f *fn) passesContext(e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		v, ok := f.info.Uses[x].(*types.Var)
		return ok && isContext(v.Type())
	case *ast.CallExpr:
		sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr)
		if !ok || len(x.Args) != 0 {
			return false
		}
		callee, ok := f.info.Uses[sel.Sel].(*types.Func)
		if !ok || callee.Pkg() == nil || callee.Pkg().Path() != "context" || callee.Signature().Recv() != nil {
			return false
		}
		return callee.Name() == "Background" || callee.Name() == "TODO"
	}
	return false
}

// valueNames labels the parameters of a func value p0, p1, ... counting
// only those that cross.
func valueNames(sig *types.Signature) []string {
	names := make([]string, sig.Params().Len())
	n := 0
	for i := range names {
		if isContext(sig.Params().At(i).Type()) {
			continue
		}
		names[i] = fmt.Sprintf("p%d", n)
		n++
	}
	return names
}

// firstCrossing is the index of the first parameter of sig that crosses.
func firstCrossing(sig *types.Signature) int {
	for i := range sig.Params().Len() {
		if !isContext(sig.Params().At(i).Type()) {
			return i
		}
	}
	return -1
}

// refuseContextRead refuses a read of a context, naming the member.
func refuseContextRead(pos token.Pos, member string) error {
	return foreign(pos, "context", member)
}
