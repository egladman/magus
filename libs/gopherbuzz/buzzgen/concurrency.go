package buzzgen

import (
	"go/ast"
	"go/types"
)

func concurrencyFamily() family {
	return family{
		name: "concurrency",
		gaps: []Gap{gapGoroutine, gapChannel, gapSelect},
		packages: map[string]packageGap{
			"sync":        language("Buzz is single-threaded, so a lock guarding against a goroutine has nothing to lower to"),
			"sync/atomic": language("Buzz is single-threaded and has no atomic"),
			"context":     language("no cancellation or deadline; a context only passed along could be dropped"),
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
