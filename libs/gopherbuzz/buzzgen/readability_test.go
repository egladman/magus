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
	s.Contains(source, "a > b and b > c or c == a;")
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
