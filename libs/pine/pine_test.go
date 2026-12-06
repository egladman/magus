package pine

import (
	"context"
	_ "embed"
	"testing"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/std"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/stretchr/testify/suite"
)

//go:embed testdata/counter.buzz
var counterSource string

//go:embed testdata/form.buzz
var formSource string

//go:embed demo/capture.buzz
var captureSource string

type ProgramSuite struct {
	suite.Suite
	rec *Recorder
}

func TestProgramSuite(t *testing.T) {
	suite.Run(t, new(ProgramSuite))
}

func (s *ProgramSuite) SetupTest() {
	s.rec = NewRecorder()
}

// run executes a program and returns what its main raised.
func (s *ProgramSuite) run(source string) error {
	ctx := context.Background()
	sess := buzz.NewSession(ctx, buzz.WithoutFileImports(), buzz.WithoutFFI(), buzz.WithCollection())
	std.Register(sess)
	s.Require().NoError(sess.Provide(buzz.ModuleEnv{Ctx: ctx}, Module(s.rec)))
	s.Require().NoError(sess.Exec(ctx, source))
	_, err := sess.CallValue(ctx, sess.GetGlobal("main"), []vm.Value{vm.ListValue(nil)})
	return err
}

func (s *ProgramSuite) mount(source string) {
	s.mountWith(source, nil)
}

func (s *ProgramSuite) mountWith(source string, flags map[string]string) {
	s.rec.AddRoot("app", flags)
	s.Require().NoError(s.run(source))
	s.rec.Ops()
}

func (s *ProgramSuite) click(selector string) {
	s.Require().NoError(s.rec.Dispatch("app", selector, "click", Event{}))
}

func (s *ProgramSuite) TestCounterDrawsItsFirstView() {
	s.mount(counterSource)

	s.Equal(
		`<div><button type="button" data-on-click="0.0">-</button>0<button type="button" data-on-click="0.2">+</button></div>`,
		s.rec.HTML("app"),
	)
}

func (s *ProgramSuite) TestCounterClickChangesOnlyTheCount() {
	s.mount(counterSource)

	s.click("button[1]")
	s.click("button[1]")
	s.click("button[0]")

	s.Equal([]string{`text = "1"`, `text = "2"`, `text = "1"`}, s.rec.Ops())
	s.Contains(s.rec.HTML("app"), `</button>1<button`)
	s.Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestMountFailsAsAValueWithoutItsRoot() {
	s.Require().ErrorContains(s.run(counterSource), `the page has no element with id "app"`)
}

func (s *ProgramSuite) TestDispatchRefusesAnElementNothingHandles() {
	s.mount(counterSource)

	s.Require().ErrorContains(s.rec.Dispatch("app", "div", "click", Event{}), "nothing handles click")
	s.Require().ErrorContains(s.rec.Dispatch("app", "button[2]", "click", Event{}), "no element matches")
}
