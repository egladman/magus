package buzzgen

import "go/ast"

func labelsFamily() family {
	return family{name: "labels", gaps: []Gap{gapGoto, gapStatement}}
}

// labeledJump is break, continue or goto naming a label.
func (f *fn) labeledJump(s *ast.BranchStmt) error {
	return refuseAt(s.Pos(), gapGoto, "labeled %s: Buzz has no labels", s.Tok)
}

// jump is a fallthrough the switch lowering did not meet first.
func (f *fn) jump(s *ast.BranchStmt) error {
	return refuseAt(s.Pos(), gapGoto, "%s: Buzz has no %s", s.Tok, s.Tok)
}

func (f *fn) labeled(s *ast.LabeledStmt) error {
	return refuseAt(s.Pos(), gapGoto, "label %s: Buzz has no labels", s.Label.Name)
}

func (f *fn) fallthroughStmt(b *ast.BranchStmt) error {
	return refuseAt(b.Pos(), gapGoto, "fallthrough: an if chain has no next case to fall into")
}

// switchBreak is a break that leaves a switch arm.
func switchBreak(x *ast.BranchStmt) error {
	return refuseAt(x.Pos(), gapStatement, "break out of a switch: the if chain it lowers to would break the enclosing loop")
}
