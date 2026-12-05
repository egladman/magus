package buzz

import (
	"context"
	"testing"

	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/stretchr/testify/suite"
)

const gaugeDecls = `namespace gauge;
extern fun GaugeRead(scale: int) > int;
export fun read(scale: int) > int { return GaugeRead(scale) + 1; }
`

type privateNativesSuite struct {
	suite.Suite
	sess *Session
}

func TestPrivateNativesSuite(t *testing.T) {
	suite.Run(t, new(privateNativesSuite))
}

func (s *privateNativesSuite) SetupTest() {
	s.sess = NewSession(context.Background(), WithEmbedded())
	s.T().Cleanup(func() { _ = s.sess.Close() })
	s.sess.SetModuleDecls("gauge", gaugeDecls)
}

func (s *privateNativesSuite) provide(name string) {
	s.sess.SetPrivateNatives("gauge", map[string]vm.Value{
		name: vm.DirectValue("gauge."+name, func(_ context.Context, args []vm.Value) (vm.Value, error) {
			return vm.IntValue(args[0].AsInt() * 10), nil
		}),
	})
}

func (s *privateNativesSuite) TestAModuleBodyCallsItsPrivateExtern() {
	s.provide("GaugeRead")

	v, err := s.sess.Eval(context.Background(), `import "gauge"; return gauge\read(4);`)

	s.Require().NoError(err)
	s.Equal("41", v.String())
}

func (s *privateNativesSuite) TestTheImporterCannotNameThePrivateExtern() {
	s.provide("GaugeRead")

	_, err := s.sess.Eval(context.Background(), `import "gauge"; return gauge\GaugeRead(4);`)

	s.Require().ErrorContains(err, "GaugeRead")
}

func (s *privateNativesSuite) TestAnExternWithNoNativeFailsTheImport() {
	s.provide("SomethingElse")

	_, err := s.sess.Eval(context.Background(), `import "gauge"; return gauge\read(4);`)

	s.Require().ErrorContains(err, `module gauge: extern "GaugeRead" has no native member`)
}
