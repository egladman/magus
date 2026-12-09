package buzzgen

import "go/ast"

func loopsFamily() family {
	return family{name: "loops", gaps: []Gap{gapStatement}}
}

func (f *fn) forInit(s *ast.ForStmt) error {
	return refuseAt(s.Pos(), gapStatement, "for loop whose init is not one definition: Buzz's for takes one")
}

func (f *fn) forPost(s *ast.ForStmt) error {
	return refuseAt(s.Pos(), gapStatement, "for loop whose post is not one assignment")
}

// forPostKind is a post statement that is neither an assignment nor i++.
func (f *fn) forPostKind(s *ast.ForStmt) error {
	return refuseAt(s.Pos(), gapStatement, "for loop post %T", s.Post)
}

// rangeAssign is for k, v = range x, which sets variables that exist.
func (f *fn) rangeAssign(s *ast.RangeStmt) error {
	return refuseAt(s.Pos(), gapStatement, "range assigning existing variables: Buzz's foreach declares its own")
}

func (f *fn) rangeFunc(s *ast.RangeStmt) error {
	return refuseAt(s.Pos(), gapStatement, "range over a function iterator: Buzz has no iterator protocol here")
}
