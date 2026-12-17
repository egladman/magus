package types

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type SymbolScopeSuite struct {
	suite.Suite
}

func TestSymbolScope(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(SymbolScopeSuite))
}

func (s *SymbolScopeSuite) TestAProjectScopeIsSortedAndComparable() {
	a := SymbolsOfProjects([]string{"libs/proofread", ".", "libs/proofread"})
	s.Equal(a, SymbolsOfProjects([]string{".", "libs/proofread"}))
	s.Equal([]string{".", "libs/proofread"}, a.Projects())
	s.True(a.Loaded())
	s.NotEqual(AllSymbols, a)
	s.Empty(a.Ref())
}

func (s *SymbolScopeSuite) TestOwningProjectIsTheDeepestHolder() {
	projects := []string{".", "libs/proofread", "libs/proofread/train"}
	s.Equal("libs/proofread", OwningProject(projects, "libs/proofread"))
	s.Equal("libs/proofread", OwningProject(projects, "libs/proofread/cmd/x.go"))
	s.Equal("libs/proofread/train", OwningProject(projects, "libs/proofread/train/a"))
	s.Equal(".", OwningProject(projects, "internal/x"))
}

func (s *SymbolScopeSuite) TestNoProjectsLoadsNothing() {

	s.Equal(NoSymbols, SymbolsOfProjects(nil))
	s.Nil(AllSymbols.Projects())
	s.Nil(SymbolsMentioning("Foo").Projects())
}
