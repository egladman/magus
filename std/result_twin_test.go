//go:build !wasm

package std

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type ResultTwinSuite struct {
	suite.Suite
	twin Module
}

func TestResultTwinSuite(t *testing.T) { suite.Run(t, new(ResultTwinSuite)) }

func (s *ResultTwinSuite) SetupTest() { s.twin = resultTwin(Vcs) }

func (s *ResultTwinSuite) method(name string) Method {
	for _, meth := range s.twin.Methods {
		if meth.Name == name {
			return meth
		}
	}
	s.Require().Failf("no method", "the twin has no method %q", name)
	return Method{}
}

func (s *ResultTwinSuite) TestIsImportedBesideItsModule() {
	s.Equal("vcs/result", s.twin.ImportPath())
	s.Equal("vcsresult", s.twin.Name)
	s.Len(s.twin.Methods, len(Vcs.Methods))
}

func (s *ResultTwinSuite) TestNoMethodRaises() {
	for _, meth := range s.twin.Methods {
		s.Falsef(meth.Raises, "%s still raises", meth.Name)
	}
}

func (s *ResultTwinSuite) TestAnObjectReturnIsTheResultsValue() {
	s.Equal([]Ret{{Object: `result\Result::<Commit>`}}, s.method("commit").Returns)
	s.Equal([]Ret{{Object: `result\Result::<[Commit]>`}}, s.method("history").Returns)
}

func (s *ResultTwinSuite) TestAScalarReturnIsTheResultsValue() {
	s.Equal([]Ret{{Object: `result\Result::<str>`}}, s.method("root").Returns)
	s.Equal([]Ret{{Object: `result\Result::<bool>`}}, s.method("is_dirty").Returns)
	s.Equal([]Ret{{Object: `result\Result::<[str]>`}}, s.method("ignored_files").Returns)
}

func (s *ResultTwinSuite) TestANullableReturnStaysNullable() {
	s.Equal([]Ret{{Object: `result\Result::<str?>`}}, s.method("ref").Returns)
}

func (s *ResultTwinSuite) TestAMethodThatDoesNotRaiseIsUnchanged() {
	s.Equal(Vcs.WithTags().Methods[0].Returns, s.method("name").Returns)
	s.Equal(`result\Result::<Commit>`, s.method("fetch").Returns[0].Object)
}

func (s *ResultTwinSuite) TestAMethodWithNoValueHoldsTrue() {
	meth := resultMethod(Method{Name: "sync", Raises: true})
	s.Equal([]Ret{{Object: `result\Result::<bool>`}}, meth.Returns)
	s.False(meth.Raises)
}

func (s *ResultTwinSuite) TestTheModuleItselfIsLeftRaising() {
	s.True(Vcs.Methods[1].Raises)
	s.Equal([]Ret{{}}, Vcs.Methods[1].Returns)
}
