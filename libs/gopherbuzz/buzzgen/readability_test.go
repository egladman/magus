package buzzgen

func (s *LowerSuite) TestShortReturnsAndOperatorGrouping() {
	const src = `package probe

import "fmt"

func Name() string { return "json" }

func score(a, b, c int) int {
	return a + b | c
}

func Probe() string {
	a, b, c := 5, 3, 1
	sum := a + b * c - c
	bits := a << 1 * b
	ok := a > b && b > c || c == a
	return fmt.Sprintf("%s %d %d %d %v", Name(), score(a, b, c), sum, bits, ok)
}
`
	modules := s.generate(map[string]string{"probe/probe.go": src}, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	source := modules["probe"].Source
	s.Contains(source, `export fun Name() > str { return "json"; }`)
	s.Contains(source, "return (a + b) | c;")
	s.Contains(source, "a + b * c - c;")
	s.Contains(source, "(a << 1) * b;")
	s.Contains(source, "(a > b and b > c) or c == a;")
	s.Equal(s.goProbe(src), s.run(modules, probeDriver))
}

func (s *LowerSuite) TestParenGroupsOnlyTopLevelOperators() {
	s.Equal(`tags.join(" ")`, paren(`tags.join(" ")`))
	s.Equal(`"a b"`, paren(`"a b"`))
	s.Equal(`"a {x + 1} b"`, paren(`"a {x + 1} b"`))
	s.Equal("((a) or (b))", paren("(a) or (b)"))
	s.Equal("(a + b)", paren("a + b"))
}

func (s *LowerSuite) TestSwitchInlinesPureTagAndDropsEmptyArm() {
	const src = `package probe

type term struct{ kind int }

func Probe() string {
	t := term{kind: 3}
	out := ""
	switch t.kind {
	case 1:
	case 2:
		out += "b"
	default:
		out += "c"
	}
	return out
}
`
	modules := s.generate(map[string]string{"probe/probe.go": src}, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	source := modules["probe"].Source
	s.NotContains(source, "final tag")
	s.NotContains(source, "{} else")
	s.Contains(source, "if (!(t.kind == 1) and t.kind == 2) {")
	s.Contains(source, "} else if (!(t.kind == 1)) {")
	s.Equal(s.goProbe(src), s.run(modules, probeDriver))
}

func (s *LowerSuite) TestNegatedComparisonFlipsAndMixedLogicGroups() {
	const src = `package probe

func Probe() string {
	a, b, c := 1, 2, 3
	out := ""
	if !(a != b) {
		out += "x"
	}
	if !(a == b) && c == 3 {
		out += "y"
	}
	same := true
	if same == !(a != b) {
		out += "z"
	}
	if a > 0 && b > 0 || c > 5 && a > 5 {
		out += "o"
	}
	return out
}
`
	modules := s.generate(map[string]string{"probe/probe.go": src}, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	source := modules["probe"].Source
	s.NotContains(source, "!(")
	s.Contains(source, "a != b and c == 3")
	s.Contains(source, "same == (a == b)")
	s.Contains(source, "(a > 0 and b > 0) or (c > 5 and a > 5)")
	s.Equal(s.goProbe(src), s.run(modules, probeDriver))
}

func (s *LowerSuite) TestLookupEvaluatesOnceAndAvoidsSourceNames() {
	const src = `package probe

import "fmt"

var calls int

func lookup() (int, bool) {
	calls++
	return 0, false
}

func Probe() string {
	found := 3
	found2 := 7
	v, ok := lookup()
	_, exists := lookup()
	w, _ := lookup()
	_, _ = lookup()
	return fmt.Sprintf("%d %d %v %v %d %d", found + found2, v, ok, exists, w, calls)
}
`
	modules := s.generate(map[string]string{"probe/probe.go": src}, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	source := modules["probe"].Source
	s.Contains(source, "final found3 = lookup();")
	s.Contains(source, "final exists: bool = lookup() != null;")
	s.Contains(source, "final w: int = lookup() ?? 0;")
	s.Equal(s.goProbe(src), s.run(modules, probeDriver))
}
