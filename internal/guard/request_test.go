package guard

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/hint"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

type BuzzMeasureSuite struct {
	suite.Suite
	root string
	at   location
}

func TestBuzzMeasureSuite(t *testing.T) { suite.Run(t, new(BuzzMeasureSuite)) }

func (s *BuzzMeasureSuite) SetupTest() {
	ctx, root, _ := writeFixture(s.T())
	// The placers resolve symlinks, as the temp dir on macOS is one.
	resolved, err := filepath.EvalSymlinks(root)
	s.Require().NoError(err)
	s.root = resolved
	s.at = hookLocation(ctx, Dependencies{})
}

func (s *BuzzMeasureSuite) measure(command string) buzzMeasures {
	return measureBuzz(command, DialectBash, s.at, s.root)
}

// refused asserts reason carries code, each fragment naming what was refused, and the
// remedies in order.
func (s *BuzzMeasureSuite) refused(reason string, code types.DiagnosticCode, fragments []string, remedies ...string) {
	s.Contains(reason, fmt.Sprintf("[%s]", code))
	for _, f := range fragments {
		s.Contains(reason, f)
	}
	rest := reason
	for i, r := range remedies {
		at := strings.Index(rest, r)
		s.Require().GreaterOrEqual(at, 0, "remedy %d %q, in order, in %q", i+1, r, reason)
		rest = rest[at+len(r):]
	}
}

func (s *BuzzMeasureSuite) TestEachSpawningCallIsSpelled() {
	m := s.measure(`magus buzz -e 'magus\cmd("run", args: ["format", "."]); vcs\cmd(["status"]); os\execute(["ls", "docs"]);'`)
	s.Equal([]types.CommandSpawn{
		{Call: `magus\cmd`, Line: "magus run format ."},
		{Call: `vcs\cmd`, Line: "git status"},
		{Call: `os\execute`, Line: "ls docs"},
	}, m.spawns)
	s.Empty(buzzAuthoringCommand(m, s.at))
}

func (s *BuzzMeasureSuite) TestASpawnWritingTheWorkspaceIsRefused() {
	m := s.measure(`magus buzz -e 'proc\exec("touch", args: ["note.txt"]);'`)
	note := filepath.Join(s.root, "note.txt")
	s.Require().Len(m.spawns, 1)
	s.Equal([]string{note}, m.spawns[0].Writes)
	s.refused(buzzAuthoringCommand(m, s.at), types.AuthoringWriteUnspliced,
		[]string{`proc\exec`, "touch note.txt", note}, remedySplice, remedyTarget, remedyTemp)
}

func (s *BuzzMeasureSuite) TestAComputedArgvIsRefused() {
	m := s.measure(`magus buzz -e 'final c = "tou" + "ch"; proc\exec(c, args: ["note.txt"]);'`)
	s.Require().Len(m.spawns, 1)
	s.True(m.spawns[0].Computed)
	s.refused(buzzAuthoringCommand(m, s.at), types.AuthoringArgvComputed,
		[]string{`proc\exec`, "computed"}, remedyLiteralArgv, remedySplice, remedyTarget, remedyTemp)
}

func (s *BuzzMeasureSuite) TestAWorkspaceFsWriteIsRefused() {
	outside := filepath.Join(s.T().TempDir(), "scratch.txt")
	note := filepath.Join(s.root, "note.txt")
	m := s.measure(fmt.Sprintf(`magus buzz -e 'fs\writeFile("note.txt", "x"); fs\copyFile("a", dst: "%s");'`, outside))
	s.Equal([]types.CommandWrite{{Call: `fs\writeFile`, Path: note}, {Call: `fs\copyFile`, Path: outside}}, m.writes)
	s.refused(buzzAuthoringCommand(m, s.at), types.AuthoringWriteUnspliced,
		[]string{`fs\writeFile`, note}, remedySplice, remedyTarget, remedyTemp)
}

func (s *BuzzMeasureSuite) TestAWriteOutsideTheWorkspacePasses() {
	outside := filepath.Join(s.T().TempDir(), "scratch.txt")
	m := s.measure(fmt.Sprintf(`magus buzz -e 'fs\writeFile("%s", "x");'`, outside))
	s.Empty(buzzAuthoringCommand(m, s.at))
}

func (s *BuzzMeasureSuite) TestAComputedDestinationIsRefused() {
	m := s.measure(`magus buzz -e 'fs\writeFile("{dir}/note.txt", "x");'`)
	s.Equal([]types.CommandWrite{{Call: `fs\writeFile`, Computed: true}}, m.writes)
	s.refused(buzzAuthoringCommand(m, s.at), types.AuthoringPathComputed,
		[]string{`fs\writeFile`, "computed"}, remedyLiteral, remedySplice, remedyTarget, remedyTemp)
}

func (s *BuzzMeasureSuite) TestAnUnclassifiedSpawnIsRefused() {
	m := s.measure(`magus buzz -e 'proc\exec("./unclassified-worker");'`)
	s.Require().Len(m.spawns, 1)
	s.True(m.spawns[0].Unclassified)
	s.refused(buzzAuthoringCommand(m, s.at), types.AuthoringSpawnUnclassified,
		[]string{`proc\exec`, "./unclassified-worker"}, remedySplice, remedyTarget, remedyTemp)
}

func (s *BuzzMeasureSuite) TestAShellVariableDestinationNamesTheLiteral() {
	tmp := s.T().TempDir()
	s.T().Setenv("TMPDIR", tmp)
	reason := directAuthoringCommand(`magus describe graph -o json --tee "$TMPDIR/graph.json"`, DialectBash, s.at, s.root)
	s.refused(reason, types.AuthoringPathUnexpanded,
		[]string{"$TMPDIR/graph.json", "$TMPDIR"}, "write the full path as a literal, such as "+filepath.Join(tmp, "graph.json"), remedySplice, remedyTarget)
}

func (s *BuzzMeasureSuite) TestAnUnassignedVariableInAMagusArgumentNamesIt() {
	reason := agentAuthoringCommand("magus buzz $UNSET_X/edit.buzz", DialectBash, s.at, s.root)
	s.refused(reason, types.AuthoringPathUnexpanded,
		[]string{"$UNSET_X/edit.buzz", "`magus buzz`", "$UNSET_X is expanded only by the shell"}, "write the full path as a literal")
	s.NotContains(reason, "splice")
}

func (s *BuzzMeasureSuite) TestAVariableAssignedOnTheLineIsNotExpanded() {
	for _, command := range []string{
		"S=/tmp/scratch && magus buzz $S/edit.buzz",
		"S=$(pwd) && magus buzz $S/edit.buzz",
		"S=/tmp/scratch magus buzz $S/edit.buzz",
	} {
		s.refused(agentAuthoringCommand(command, DialectBash, s.at, s.root), types.AuthoringPathUnexpanded,
			[]string{"$S/edit.buzz", "$S is expanded only by the shell"}, "write the full path as a literal")
	}
}

func (s *BuzzMeasureSuite) TestALiteralSpliceScriptReadingItsTextFromAFilePasses() {
	dir := s.T().TempDir()
	script := filepath.Join(dir, "edit.buzz")
	spec := filepath.Join(dir, "old.txt")
	s.Require().NoError(os.WriteFile(script, []byte(`import "splice";
import "fs";

fun main(args: [str]) > void !> any {
    splice\plan([splice\replace("note.txt", old: fs\readFile(args[0]), new: "y")]);
}
`), 0o644))
	s.Require().NoError(os.WriteFile(spec, []byte("x"), 0o644))
	s.Empty(agentAuthoringCommand(fmt.Sprintf("magus buzz %s %s", script, spec), DialectBash, s.at, s.root))
}

func (s *BuzzMeasureSuite) TestATypedWorkspaceWriteNamesThePath() {
	reason := directAuthoringCommand("printf hello > note.txt", DialectBash, s.at, s.root)
	s.refused(reason, types.AuthoringWriteUnspliced,
		[]string{filepath.Join(s.root, "note.txt")}, remedySplice, remedyTarget)
}

func (s *BuzzMeasureSuite) TestAPrintfOperandIsNoDestination() {
	outside := filepath.Join(s.T().TempDir(), "out.txt")
	s.Empty(directAuthoringCommand(`printf '%s\n' note.txt > `+outside, DialectBash, s.at, s.root))
}

func (s *BuzzMeasureSuite) TestACopyToALiteralPathOutsidePasses() {
	outside := filepath.Join(s.T().TempDir(), "copy.go")
	s.Empty(directAuthoringCommand("cp internal/guard/request.go "+outside, DialectBash, s.at, s.root))
	s.refused(directAuthoringCommand(fmt.Sprintf("cp %s note.txt", outside), DialectBash, s.at, s.root), types.AuthoringWriteUnspliced,
		[]string{filepath.Join(s.root, "note.txt")}, remedySplice, remedyTarget)
}

func (s *BuzzMeasureSuite) TestAMoveWithNoLeaseIsStillUnspliced() {
	reason := directAuthoringCommand("git mv note.txt other.txt", DialectBash, s.at, s.root)
	s.refused(reason, types.AuthoringWriteUnspliced,
		[]string{filepath.Join(s.root, "note.txt")}, remedySplice, remedyTarget)
}

func (s *BuzzMeasureSuite) TestARebaseWithNoLeaseIsStillUnclassified() {
	reason := directAuthoringCommand("git rebase --onto main HEAD~1", DialectBash, s.at, s.root)
	s.Contains(reason, fmt.Sprintf("[%s]", types.AuthoringSpawnUnclassified))
}

func (s *BuzzMeasureSuite) TestAPullRequestReadOrEditWritesNoWorkspaceFile() {
	for _, line := range []string{
		`gh pr edit 1104 --title "add pine" --body-file body.md`,
		`gh pr comment 1104 --body-file body.md`,
		"gh pr view 1104",
		"gh pr checks 1104",
	} {
		s.Empty(directAuthoringCommand(line, DialectBash, s.at, s.root), line)
	}
	s.Contains(directAuthoringCommand("gh pr checkout 1104", DialectBash, s.at, s.root), fmt.Sprintf("[%s]", types.AuthoringSpawnUnclassified))
}

func (s *BuzzMeasureSuite) TestALineThatDoesNotParseNamesTheParseError() {
	reason := directAuthoringCommand("echo \"unterminated", DialectBash, s.at, s.root)
	s.Contains(reason, fmt.Sprintf("[%s]", types.AuthoringSpawnUnclassified))
	s.Contains(reason, "does not parse as bash (1:6:")
	s.Contains(reason, "fix the quoting")
	s.NotContains(reason, "cannot classify")
}

func (s *BuzzMeasureSuite) TestASwitchKeepingUncommittedWorkPasses() {
	s.Empty(directAuthoringCommand("git switch -c rebase-base origin/main", DialectBash, s.at, s.root))
	s.Empty(directAuthoringCommand("git switch main", DialectBash, s.at, s.root))
	for _, line := range []string{"git switch -m main", "git switch -C main origin/main", "git switch --orphan fresh"} {
		s.Contains(directAuthoringCommand(line, DialectBash, s.at, s.root), fmt.Sprintf("[%s]", types.AuthoringSpawnUnclassified), line)
	}
}

func (s *BuzzMeasureSuite) TestAFastForwardOnlyMergeOrPullPasses() {
	s.Empty(directAuthoringCommand("git merge --ff-only origin/main", DialectBash, s.at, s.root))
	s.Empty(directAuthoringCommand("git pull --ff-only origin main", DialectBash, s.at, s.root))
	s.Empty(directAuthoringCommand("git pull -q --ff-only", DialectBash, s.at, s.root))
	for _, line := range []string{
		"git merge origin/main", "git pull origin main", "git merge --ff-only --no-ff origin/main",
		"git merge --ff-only --squash origin/main", "git merge --ff-only -s ours origin/main",
		"git pull --ff-only --autostash origin main", "git pull --ff-only --rebase origin main",
		"git pull --ff-only origin +main:main",
	} {
		s.Contains(directAuthoringCommand(line, DialectBash, s.at, s.root), fmt.Sprintf("[%s]", types.AuthoringSpawnUnclassified), line)
	}
}

// A stale-index refusal names `graph build` as its fix, so refusing it here sent the
// reader to a route that does not work.
func (s *BuzzMeasureSuite) TestAGraphBuildWritesOnlyMagusState() {
	for _, line := range []string{"./magus graph build", "magus graph build --no-sessions", "./magus session attention answer req1"} {
		s.Empty(directAuthoringCommand(line, DialectBash, s.at, s.root), line)
	}
	s.Contains(directAuthoringCommand("./magus clean .", DialectBash, s.at, s.root), fmt.Sprintf("[%s]", types.AuthoringSpawnUnclassified))
}

func (s *BuzzMeasureSuite) TestSettingAVariablePasses() {
	s.Empty(directAuthoringCommand("export BAGGAGE=magus.lease=x && ./magus run test .", DialectBash, s.at, s.root))
}

func (s *BuzzMeasureSuite) TestTheRemediesStayOnTheFirstLine() {
	reason := directAuthoringCommand("printf hello > note.txt", DialectBash, s.at, s.root)
	s.NotContains(reason, "\n")
}

func (s *BuzzMeasureSuite) TestARenameWritesBothPaths() {
	writes := placeBuzzWrites(readBuzzProgram(`fs\rename("a.txt", dst: "b.txt");`).writes, s.root)
	s.Equal([]types.CommandWrite{
		{Call: `fs\rename`, Path: filepath.Join(s.root, "a.txt")},
		{Call: `fs\rename`, Path: filepath.Join(s.root, "b.txt")},
	}, writes)
}

func (s *BuzzMeasureSuite) TestAScratchScriptIsRead() {
	file := filepath.Join(s.T().TempDir(), "edit.buzz")
	s.Require().NoError(os.WriteFile(file, []byte(`fs\writeFile("note.txt", "x");`), 0o644))
	m := s.measure("magus buzz " + file)
	s.Equal([]types.CommandWrite{{Call: `fs\writeFile`, Path: filepath.Join(s.root, "note.txt")}}, m.writes)
}

func (s *BuzzMeasureSuite) TestAnUncommittedWorkspaceScriptIsRead() {
	file := filepath.Join(s.root, "edit.buzz")
	s.Require().NoError(os.WriteFile(file, []byte(`fs\writeFile("note.txt", "x");`), 0o644))
	m := s.measure("magus buzz edit.buzz")
	s.Equal([]types.CommandWrite{{Call: `fs\writeFile`, Path: filepath.Join(s.root, "note.txt")}}, m.writes)
}

func (s *BuzzMeasureSuite) TestACommittedWorkspaceScriptIsNotRead() {
	repo := testkit.NewRepository(s.T(), map[string]string{"magus.yaml": "{}\n", "edit.buzz": `fs\writeFile("note.txt", "x");`})
	root, err := filepath.EvalSymlinks(repo.Root())
	s.Require().NoError(err)
	at := hookLocation(WithLocation(s.T().Context(), s.T().TempDir(), root, root), Dependencies{})
	s.Empty(measureBuzz("magus buzz edit.buzz", DialectBash, at, root).writes, "the commit is where it was reviewed")

	s.Require().NoError(os.WriteFile(filepath.Join(root, "edit.buzz"), []byte(`fs\writeFile("other.txt", "x");`), 0o644))
	s.Equal([]types.CommandWrite{{Call: `fs\writeFile`, Path: filepath.Join(root, "other.txt")}},
		measureBuzz("magus buzz edit.buzz", DialectBash, at, root).writes, "an edit since the commit is unreviewed")
}

// A job runs in a linked worktree while the hook's location stays the session's checkout.
func (s *BuzzMeasureSuite) TestACommittedScriptInAnotherCheckoutIsNotRead() {
	repo := testkit.NewRepository(s.T(), map[string]string{"magus.yaml": "{}\n", "edit.buzz": `fs\writeFile("note.txt", "x");`})
	root, err := filepath.EvalSymlinks(repo.Root())
	s.Require().NoError(err)
	job := repo.AddWorktree("job").Root()
	at := hookLocation(WithLocation(s.T().Context(), s.T().TempDir(), root, root), Dependencies{})
	script := "magus buzz " + filepath.Join(job, "edit.buzz")
	s.Empty(measureBuzz(script, DialectBash, at, root).writes, "the commit is where it was reviewed")

	s.Require().NoError(os.WriteFile(filepath.Join(job, "edit.buzz"), []byte(`fs\writeFile("other.txt", "x");`), 0o644))
	s.Equal([]types.CommandWrite{{Call: `fs\writeFile`, Path: filepath.Join(root, "other.txt")}},
		measureBuzz(script, DialectBash, at, root).writes, "an edit since the commit is unreviewed")

	other := testkit.NewRepository(s.T(), map[string]string{"magus.yaml": "{}\n", "edit.buzz": `fs\writeFile("note.txt", "x");`})
	s.NotEmpty(measureBuzz("magus buzz "+filepath.Join(other.Root(), "edit.buzz"), DialectBash, at, root).writes,
		"another repository's commit reviewed nothing for this one")
}

func (s *BuzzMeasureSuite) TestAnAliasedFsWriterIsRead() {
	s.Equal([]types.CommandWrite{{Call: `fs\writeFile`, Path: filepath.Join(s.root, "a.txt")}},
		placeBuzzWrites(readBuzzProgram(`import "fs" as files; files\writeFile("a.txt", content: "x");`).writes, s.root))
}

func (s *BuzzMeasureSuite) TestTheRequestCarriesTheMeasures() {
	in := commandRuleInput{command: `magus buzz -e 'fs\writeFile("note.txt", "x"); proc\exec("ls", args: ["docs"]);'`, dialect: DialectBash}
	req := commandRequest(s.T().Context(), in, hookAttribution{}, s.at, hint.Gate{})
	want := req
	want.Writes = []types.CommandWrite{{Call: `fs\writeFile`, Path: filepath.Join(s.root, "note.txt")}}
	want.Spawns = []types.CommandSpawn{{Call: `proc\exec`, Line: "ls docs"}}
	s.Equal(want, req)
}

func (s *BuzzMeasureSuite) TestASpellPullIntoATempDirectoryPasses() {
	dir := filepath.Join(s.T().TempDir(), "go")
	s.Empty(agentAuthoringCommand("./magus spell pull magus/spell/go "+dir, DialectBash, s.at, s.root))
	s.Empty(agentAuthoringCommand(fmt.Sprintf("cd %s && magus spell pull magus/spell/go go", filepath.Dir(dir)), DialectBash, s.at, s.root))
}

func (s *BuzzMeasureSuite) TestASpellPullIntoTheWorkspaceIsRefusedNamingWhereItMayWrite() {
	reason := agentAuthoringCommand("magus spell pull magus/spell/go spells/go", DialectBash, s.at, s.root)
	s.refused(reason, types.AuthoringWriteUnspliced, []string{filepath.Join(s.root, "spells/go")}, "pull into a literal temp path")
	s.NotContains(reason, "write paths (", "an unbound caller holds no write paths to name")
}

func (s *BuzzMeasureSuite) TestASpellPullIntoTheLeaseWritePathsPasses() {
	s.at.held = heldPaths{
		row:       jobtypes.Job{ID: "fix/pull", Paths: jobtypes.Paths{Write: []string{"spells/**"}, Deny: []string{"spells/locked/**"}}},
		checkouts: []string{s.root},
	}
	s.Empty(agentAuthoringCommand("magus spell pull magus/spell/go spells/go", DialectBash, s.at, s.root))
	s.refused(agentAuthoringCommand("magus spell pull magus/spell/go spells/locked/go", DialectBash, s.at, s.root),
		types.AuthoringWriteUnspliced, []string{"spells/locked/go"}, "pull into a directory inside lease fix/pull's write paths (spells/**)", "pull into a literal temp path")
	s.refused(agentAuthoringCommand("magus spell pull magus/spell/go docs/go", DialectBash, s.at, s.root),
		types.AuthoringWriteUnspliced, []string{"docs/go"}, "fix/pull's write paths")
}

func (s *BuzzMeasureSuite) TestASpellPullToAComputedDirectoryIsRefused() {
	s.refused(agentAuthoringCommand(`magus spell pull magus/spell/go "$UNSET_PULL_DIR/go"`, DialectBash, s.at, s.root),
		types.AuthoringPathUnexpanded, []string{"$UNSET_PULL_DIR"})
}

func (s *BuzzMeasureSuite) TestASpellPullIntoTheUserCacheIsRefused() {
	s.refused(agentAuthoringCommand("magus spell pull ghcr.io/acme/spell:v1", DialectBash, s.at, s.root),
		types.AuthoringWriteUnspliced, []string{"the user cache"}, "pull into a literal temp path")
}

func (s *BuzzMeasureSuite) TestABuzzProgramStartingAStraySpellPullIsRefused() {
	reason := agentAuthoringCommand(`magus buzz -e 'proc\exec("magus", args: ["spell", "pull", "magus/spell/go", "spells/go"]);'`, DialectBash, s.at, s.root)
	s.Contains(reason, fmt.Sprintf("[%s]", types.AuthoringSpawnUnclassified))
}
