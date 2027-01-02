package buzz

import (
	"strconv"
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// inferMatch types a match by its first arm that is not null. A null arm makes the
// result optional, which types erase.
func (c *checker) inferMatch(v *ast.MatchExpr) types.Type {
	subject := c.infer(v.Subject)
	want := c.wantType()
	optional := ""
	if _, isEnum := subject.(*types.EnumType); isEnum {
		optional, _ = c.possiblyNullName(v.Subject)
	}
	refuseBare := optional != ""
	var result types.Type
	for _, arm := range v.Branches {
		for _, cond := range arm.Conds {
			if bare, ok := cond.(*ast.EnumCaseExpr); ok && refuseBare {
				c.errorf(bare.Pos, "cannot infer which enum .%s belongs to here: %s is optional; unwrap it first or name the case (Enum.%s)", bare.Name, optional, bare.Name)
				refuseBare = false // one report per match
			}
			c.inferExpected(cond, subject)
		}
		if block, isBlock := arm.Body.(*ast.BlockStmt); isBlock {
			c.checkBlock(block) // statements, which yield null
			continue
		}
		if got := c.inferExpected(arm.Body, want); result == nil && got != types.Null {
			result = got
		}
	}
	// Inferring the conditions told each bare case its enum, which coverage needs.
	c.checkMatchArms(v, subject, optional)
	if result == nil {
		return types.Unknown
	}
	return result
}

// matchKind is what an arm's condition can be compared against.
type matchKind int

const (
	matchOther matchKind = iota // not known before the program runs, so never reported
	matchNumber
	matchString
	matchBool
	matchEnumCase
	matchRange
	matchPattern
	matchType
)

// matchCond is one condition of a match arm.
type matchCond struct {
	kind   matchKind
	num    float64 // of a number
	text   string  // of a string, a bool or an enum case
	lo, hi float64 // of a range, half-open with lo first
	pos    ast.Pos
}

// readMatchCond reduces a condition to what the arms can be compared by.
func (c *checker) readMatchCond(n ast.Node) matchCond {
	cond := matchCond{pos: ast.NodePos(n)}
	if v, ok := foldConstNumber(n); ok {
		cond.kind, cond.num = matchNumber, v
		return cond
	}
	switch e := n.(type) {
	case *ast.StringLit:
		cond.kind, cond.text = matchString, e.Val
	case *ast.BoolLit:
		cond.kind, cond.text = matchBool, strconv.FormatBool(e.Val)
	case *ast.PatLit:
		cond.kind = matchPattern
	case *ast.TypeExpr:
		cond.kind = matchType
	case *ast.EnumCaseExpr:
		cond.kind, cond.text = matchEnumCase, e.Name
	case *ast.MemberExpr:
		if c.namesEnum(e.Object) {
			cond.kind, cond.text = matchEnumCase, e.Name
		}
	case *ast.RangeExpr:
		lo, loConst := foldConstNumber(e.Lo)
		hi, hiConst := foldConstNumber(e.Hi)
		if loConst && hiConst {
			cond.kind, cond.lo, cond.hi = matchRange, min(lo, hi), max(lo, hi)
		}
	}
	return cond
}

// namesEnum reports whether n is an enum's name, `Kind` or `mod\Kind`.
func (c *checker) namesEnum(n ast.Node) bool {
	var t types.Type
	switch v := n.(type) {
	case *ast.IdentExpr:
		t, _ = c.namedType(v.Name)
	case *ast.MemberExpr:
		if id, ok := v.Object.(*ast.IdentExpr); ok && v.Namespaced {
			if ns := c.namespaceType(id.Name); ns != nil {
				t = ns.Fields[v.Name]
			}
		}
	}
	_, isEnum := t.(*types.EnumType)
	return isEnum
}

// foldConstNumber is n's value when it is a constant number, as upstream folds it
// before comparing. Division is left alone, since it depends on the operand types.
func foldConstNumber(n ast.Node) (v float64, ok bool) {
	switch e := n.(type) {
	case *ast.IntLit:
		return float64(e.Val), true
	case *ast.FloatLit:
		return e.Val, true
	case *ast.UnaryExpr:
		v, ok = foldConstNumber(e.Operand)
		if e.Op == "-" {
			v = -v
		}
		return v, ok && (e.Op == "-" || e.Op == "+")
	case *ast.BinaryExpr:
		l, leftConst := foldConstNumber(e.Left)
		r, rightConst := foldConstNumber(e.Right)
		if !leftConst || !rightConst {
			return 0, false
		}
		switch e.Op {
		case "+":
			return l + r, true
		case "-":
			return l - r, true
		case "*":
			return l * r, true
		}
	}
	return 0, false
}

// clash says how a condition repeats an earlier one, or "".
func (m matchCond) clash(earlier matchCond) string {
	same := false
	switch {
	case m.kind == matchNumber && earlier.kind == matchRange:
		return overlap(m.num >= earlier.lo && m.num < earlier.hi)
	case m.kind == matchRange && earlier.kind == matchNumber:
		return overlap(earlier.num >= m.lo && earlier.num < m.hi)
	case m.kind != earlier.kind:
		return ""
	}
	switch m.kind {
	case matchRange:
		return overlap(m.lo < earlier.hi && earlier.lo < m.hi)
	case matchNumber:
		same = m.num == earlier.num
	case matchString, matchBool, matchEnumCase:
		same = m.text == earlier.text
	case matchOther, matchPattern, matchType:
		// Equal text does not show that two of these match the same values.
	}
	if same {
		return "duplicate match condition"
	}
	return ""
}

func overlap(found bool) string {
	if found {
		return "overlapping match condition"
	}
	return ""
}

// checkMatchArms reports unreachable, ill-typed and non-exhaustive arms. optional
// names the subject when it may be null.
func (c *checker) checkMatchArms(v *ast.MatchExpr, subject types.Type, optional string) {
	hasElse := false
	var seen []matchCond
	for _, arm := range v.Branches {
		if len(arm.Conds) == 0 {
			hasElse = true
			continue
		}
		for _, n := range arm.Conds {
			cond := c.readMatchCond(n)
			c.checkMatchCondType(cond, subject)
			for _, earlier := range seen {
				if clash := cond.clash(earlier); clash != "" {
					c.errorf(cond.pos, "%s", clash)
					break
				}
			}
			seen = append(seen, cond)
		}
	}
	if !hasElse {
		c.checkCoverage(v.Pos, seen, subject, optional)
	}
}

// checkCoverage reports a match with no else that leaves a value out. Only an enum
// and a bool have few enough values to name.
func (c *checker) checkCoverage(pos ast.Pos, seen []matchCond, subject types.Type, optional string) {
	covered := make(map[string]bool, len(seen))
	for _, cond := range seen {
		if cond.kind == matchEnumCase || cond.kind == matchBool {
			covered[cond.text] = true
		}
	}
	enum := expectedEnum(subject)
	switch {
	case optional != "":
		c.errorf(pos, "non-exhaustive match: an `else` branch is required over %s, which is optional", optional)
	case enum != nil:
		var missing []string
		for _, name := range enum.Cases {
			if !covered[name] {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			c.errorf(pos, "non-exhaustive match over enum %s, missing case(s): %s", enum.Name, strings.Join(missing, ", "))
		}
	case subject == types.Bool:
		if !covered["true"] || !covered["false"] {
			c.errorf(pos, "non-exhaustive match over bool: cover both `true` and `false`, or add an `else` branch")
		}
	default:
		c.errorf(pos, "non-exhaustive match: an `else` branch is required")
	}
}

// checkMatchCondType reports a condition that no value of the subject's type can
// meet. A type value is allowed over any subject.
func (c *checker) checkMatchCondType(cond matchCond, subject types.Type) {
	if cond.kind == matchType || cond.kind == matchOther {
		return
	}
	switch subject {
	case types.Int, types.Double:
		if cond.kind != matchNumber && cond.kind != matchRange {
			c.errorf(cond.pos, "match condition must be of type `int`, `double`, `rng` or `type`")
		}
	case types.Str:
		if cond.kind != matchString && cond.kind != matchPattern {
			c.errorf(cond.pos, "match condition must be of type `str`, `pat` or `type`")
		}
	case types.Bool:
		if cond.kind != matchBool {
			c.errorf(cond.pos, "bad match condition type: a `bool` subject compares against `bool` or `type`")
		}
	}
}
