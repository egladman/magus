package buzz

import (
	"slices"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
)

// checkUnreachable reports the first statement in b that control cannot reach. The
// rest are dead for the same reason.
func (c *checker) checkUnreachable(b *ast.BlockStmt) {
	for i, s := range b.Stmts {
		if i+1 < len(b.Stmts) && terminates(s) {
			c.errorf(ast.NodePos(b.Stmts[i+1]), "code will never be reached")
			return
		}
	}
}

// terminates reports whether control never runs past n. It answers false for a try
// that does, because upstream accepts a statement after one.
func terminates(n ast.Node) bool { return flow{}.ends(n) }

// terminatesForReturn is terminates for a function that owes a value. There a try
// whose every path returns does count.
func terminatesForReturn(n ast.Node) bool { return flow{countTry: true}.ends(n) }

// flow decides whether a statement ends the path it is on. It answers false when
// unsure, since a wrong true refuses a correct program.
type flow struct{ countTry bool }

func (f flow) ends(n ast.Node) bool {
	switch s := n.(type) {
	case *ast.ReturnStmt, *ast.ThrowStmt, *ast.BreakStmt, *ast.ContinueStmt, *ast.OutStmt:
		return true
	case *ast.ExprStmt:
		return f.ends(s.Expr)
	case *ast.BlockStmt:
		return slices.ContainsFunc(s.Stmts, f.ends)
	case *ast.IfStmt:
		return s.Else != nil && f.ends(s.Then) && f.ends(s.Else)
	case *ast.WhileStmt:
		return isTrueLit(s.Cond) && !breaksOut(s.Body, false)
	case *ast.ForStmt:
		return (s.Cond == nil || isTrueLit(s.Cond)) && !breaksOut(s.Body, false)
	case *ast.DoStmt:
		return f.ends(s.Body) && !breaksOut(s.Body, false) // the body runs at least once
	case *ast.MatchExpr:
		return f.matchEnds(s)
	case *ast.TryStmt:
		return f.countTry && f.ends(s.Body) &&
			!slices.ContainsFunc(s.Catches, func(clause ast.CatchClause) bool { return !f.ends(clause.Body) })
	}
	return false
}

// matchEnds reports a match whose every arm ends the path. It wants an else, which
// is certain, over working out what the arms cover.
func (f flow) matchEnds(m *ast.MatchExpr) bool {
	hasElse := false
	for _, arm := range m.Branches {
		hasElse = hasElse || len(arm.Conds) == 0
		if !f.ends(arm.Body) {
			return false
		}
	}
	return hasElse
}

func isTrueLit(n ast.Node) bool {
	b, ok := n.(*ast.BoolLit)
	return ok && b.Val
}

// breaksOut reports whether n holds a break that leaves the loop around it. Inside
// a nested loop only a labeled break gets that far.
func breaksOut(n ast.Node, nested bool) bool {
	inside := func(s ast.Node) bool { return breaksOut(s, nested) }
	switch s := n.(type) {
	case *ast.BreakStmt:
		return !nested || s.Label != ""
	case *ast.BlockStmt:
		return slices.ContainsFunc(s.Stmts, inside)
	case *ast.ExprStmt:
		return inside(s.Expr)
	case *ast.IfStmt:
		return inside(s.Then) || inside(s.Else)
	case *ast.MatchExpr:
		for _, arm := range s.Branches {
			if inside(arm.Body) {
				return true
			}
		}
	case *ast.WhileStmt:
		return breaksOut(s.Body, true)
	case *ast.ForStmt:
		return breaksOut(s.Body, true)
	case *ast.ForEachStmt:
		return breaksOut(s.Body, true)
	case *ast.DoStmt:
		return breaksOut(s.Body, true)
	}
	return false
}
