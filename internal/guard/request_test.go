package guard

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
)

type BuzzMeasureSuite struct {
	suite.Suite
	root string
	at   location
}

func TestBuzzMeasureSuite(t *testing.T) { suite.Run(t, new(BuzzMeasureSuite)) }

func (s *BuzzMeasureSuite) SetupTest() {
	ctx, root, _ := writeFixture(s.T())
	s.root = root
	s.at = hookLocation(ctx, Dependencies{})
}

func (s *BuzzMeasureSuite) measure(command string) buzzMeasures {
	return measureBuzz(command, DialectBash, s.root, s.at)
}

func (s *BuzzMeasureSuite) TestEachSpawningCallIsSpelled() {
	m := s.measure(`magus buzz -e 'magus\cmd("run", args: ["format", "."]); vcs\cmd(["status"]); os\execute(["ls", "docs"]);'`)
	s.Require().Len(m.spawns, 3)
	s.Equal("magus run format .", m.spawns[0].Line)
	s.Equal("git status", m.spawns[1].Line)
	s.Equal("ls docs", m.spawns[2].Line)
	s.False(m.computedSpawn)
	s.Empty(buzzAuthoringCommand(m, s.at))
}

func (s *BuzzMeasureSuite) TestASpawnWritingTheWorkspaceIsRefused() {
	m := s.measure(`magus buzz -e 'proc\exec("touch", args: ["note.txt"]);'`)
	s.Require().Len(m.spawns, 1)
	s.Equal([]string{filepath.Join(s.root, "note.txt")}, m.spawns[0].Writes)
	s.Contains(buzzAuthoringCommand(m, s.at), "splice")
}

func (s *BuzzMeasureSuite) TestAComputedArgvIsRefused() {
	m := s.measure(`magus buzz -e 'final c = "touch"; proc\exec(c, args: ["note.txt"]);'`)
	s.True(m.computedSpawn)
	s.Contains(buzzAuthoringCommand(m, s.at), "computed argv")
}

func (s *BuzzMeasureSuite) TestFsWritesAreMeasuredByDestination() {
	outside := filepath.Join(s.T().TempDir(), "scratch.txt")
	m := s.measure(`magus buzz -e 'fs\writeFile("note.txt", "x"); fs\copyFile("a", dst: "` + outside + `");'`)
	s.Equal([]string{filepath.Join(s.root, "note.txt"), outside}, m.writes)
	s.Contains(buzzAuthoringCommand(m, s.at), "fs writes")
}

func (s *BuzzMeasureSuite) TestAWriteOutsideTheWorkspacePasses() {
	outside := filepath.Join(s.T().TempDir(), "scratch.txt")
	m := s.measure(`magus buzz -e 'fs\writeFile("` + outside + `", "x");'`)
	s.Empty(buzzAuthoringCommand(m, s.at))
}

func (s *BuzzMeasureSuite) TestAComputedDestinationIsRefused() {
	m := s.measure(`magus buzz -e 'fs\writeFile("{dir}/note.txt", "x");'`)
	s.True(m.computedWrite)
	s.Contains(buzzAuthoringCommand(m, s.at), "computed path")
}

func (s *BuzzMeasureSuite) TestARenameWritesBothPaths() {
	writes, computed := buzzFsWrites(`fs\rename("a.txt", dst: "b.txt");`, s.root)
	s.False(computed)
	s.Equal([]string{filepath.Join(s.root, "a.txt"), filepath.Join(s.root, "b.txt")}, writes)
}

func (s *BuzzMeasureSuite) TestAScratchScriptIsRead() {
	file := filepath.Join(s.T().TempDir(), "edit.buzz")
	s.Require().NoError(os.WriteFile(file, []byte(`fs\writeFile("note.txt", "x");`), 0o644))
	m := s.measure("magus buzz " + file)
	s.Equal([]string{filepath.Join(s.root, "note.txt")}, m.writes)
}

func (s *BuzzMeasureSuite) TestAWorkspaceScriptIsNotRead() {
	file := filepath.Join(s.root, "edit.buzz")
	s.Require().NoError(os.WriteFile(file, []byte(`fs\writeFile("note.txt", "x");`), 0o644))
	m := s.measure("magus buzz edit.buzz")
	s.Empty(m.writes)
}

func (s *BuzzMeasureSuite) TestTheRequestCarriesTheMeasures() {
	in := commandRuleInput{command: `magus buzz -e 'fs\writeFile("note.txt", "x"); proc\exec("ls", args: ["docs"]);'`, dialect: DialectBash}
	req := commandRequest(s.T().Context(), in, hookAttribution{}, s.at, nil)
	s.Equal([]string{filepath.Join(s.root, "note.txt")}, req.Writes)
	s.Require().Len(req.Spawns, 1)
	s.Equal("ls docs", req.Spawns[0].Line)
	s.False(req.ComputedSpawn)
	s.False(req.ComputedWrite)
}
