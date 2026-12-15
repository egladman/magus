package buzzgen

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type ResultsSuite struct{ lowering }

func TestResults(t *testing.T) { suite.Run(t, new(ResultsSuite)) }

func (s *ResultsSuite) TestCapturesShareOneErrorBoundary() {
	modules := s.generate(map[string]string{"probe/client.go": `package probe
import "strconv"

func Probe() string {
	strconv.Atoi("discard")
	n, err := strconv.Atoi("bad")
	if err == nil { return "missing failure" }
	n, err = strconv.Atoi("7")
	if err != nil || n != 7 { return "stale result" }
	return "ok"
}
`}, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	s.NotContains(modules["probe"].Source, "catch (")
	s.Equal(1, strings.Count(modules["probe/gen/shim"].Source, "catch ("))
	s.Equal("ok", s.run(modules, `import "probe/gen/probe"; export final got = probe\Probe();`))
}

func (s *ResultsSuite) TestErrorUsedInsideAnExpressionRefuses() {
	s.refuses("func G() error { return nil }\n\nfunc F() bool { return G() == nil }", gapMultiResult, "used inside an expression")
}
