package knowledge

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

type TrackedSuite struct {
	suite.Suite
	graph *Graph
}

func TestTracked(t *testing.T) {
	suite.Run(t, new(TrackedSuite))
}

func (s *TrackedSuite) SetupTest() {
	repo := testkit.NewRepository(s.T(), map[string]string{
		".gitignore":         "built/\n",
		"internal/pkg/a.go":  "package pkg\n",
		"docs/vendor/v.ts":   "x\n",
		"name with space.md": "x\n",
	})
	repo.Write("internal/pkg/untracked.go", "package pkg\n")
	repo.Write("built/out.go", "package built\n")
	s.graph = mergeAll(assembleDomain(Inputs{Root: repo.Root()}))
}

func (s *TrackedSuite) verdict(p string) (types.KnowledgeVerdict, bool) {
	return s.graph.Tracked(p)
}

func (s *TrackedSuite) TestATrackedFileIsFound() {
	v, dir := s.verdict("internal/pkg/a.go")
	s.Equal(types.VerdictFound, v)
	s.False(dir)
}

func (s *TrackedSuite) TestADirectoryHoldingATrackedFileIsFoundAsADirectory() {
	for _, p := range []string{"internal/pkg", "internal", ".", "internal/pkg/"} {
		v, dir := s.verdict(p)
		s.Equal(types.VerdictFound, v, p)
		s.True(dir, p)
	}
}

func (s *TrackedSuite) TestAnUntrackedFileIsAbsent() {
	v, _ := s.verdict("internal/pkg/untracked.go")
	s.Equal(types.VerdictAbsent, v)
}

func (s *TrackedSuite) TestAnIgnoredFileAndItsDirectoryAreAbsent() {
	for _, p := range []string{"built/out.go", "built"} {
		v, _ := s.verdict(p)
		s.Equal(types.VerdictAbsent, v, p)
	}
}

func (s *TrackedSuite) TestAFileUnderADirectoryTheWalkSkipsIsFound() {
	v, _ := s.verdict("docs/vendor/v.ts")
	s.Equal(types.VerdictFound, v)
}

func (s *TrackedSuite) TestAFileNameWithASpaceIsFound() {
	v, _ := s.verdict("name with space.md")
	s.Equal(types.VerdictFound, v)
	v, _ = s.verdict("space.md")
	s.Equal(types.VerdictAbsent, v)
}

func (s *TrackedSuite) TestAPathIsCleanedBeforeTheLookup() {
	v, _ := s.verdict("internal/../internal/pkg/./a.go")
	s.Equal(types.VerdictFound, v)
}

func (s *TrackedSuite) TestAPathThatClimbsOutIsAbsent() {
	for _, p := range []string{"..", "../a.go", "internal/../../internal/pkg/a.go"} {
		v, _ := s.verdict(p)
		s.Equal(types.VerdictAbsent, v, p)
	}
}

func (s *TrackedSuite) TestAnAbsolutePathIsAbsent() {
	v, _ := s.verdict("/internal/pkg/a.go")
	s.Equal(types.VerdictAbsent, v)
}

func (s *TrackedSuite) TestAGraphWithNoSetIsUnknown() {
	v, dir := NewGraph().Tracked("internal/pkg/a.go")
	s.Equal(types.VerdictUnknown, v)
	s.False(dir)
}

func (s *TrackedSuite) TestATreeNoVCSAnswersForIsUnknown() {
	ws := testkit.NewWorkspace(s.T())
	ws.Write("internal/a.go", "x\n")
	g := mergeAll(assembleDomain(Inputs{Root: ws.Root()}))

	v, _ := g.Tracked("internal/a.go")
	s.Equal(types.VerdictUnknown, v)
}

func (s *TrackedSuite) TestARepositoryTrackingNothingIsKnownAndEmpty() {
	repo := testkit.NewRepository(s.T(), nil)
	repo.Write("loose.go", "x\n")
	g := mergeAll(assembleDomain(Inputs{Root: repo.Root()}))

	v, _ := g.Tracked("loose.go")
	s.Equal(types.VerdictAbsent, v)
	v, _ = g.Tracked(".")
	s.Equal(types.VerdictAbsent, v)
}
