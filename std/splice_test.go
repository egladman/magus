//go:build !wasm

package std

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/sandbox"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/types"
)

type SpliceModuleSuite struct {
	suite.Suite
	root string
}

func TestSpliceModule(t *testing.T) { suite.Run(t, new(SpliceModuleSuite)) }

func (s *SpliceModuleSuite) SetupTest() {
	s.root = filesystem.ResolveRulePath(s.T().TempDir())
	s.write("a.go", "package a\n\nvar x = 1\n")
}

func (s *SpliceModuleSuite) write(rel, body string) {
	abs := filepath.Join(s.root, filepath.FromSlash(rel))
	s.Require().NoError(os.MkdirAll(filepath.Dir(abs), 0o755))
	s.Require().NoError(os.WriteFile(abs, []byte(body), 0o644))
}

func (s *SpliceModuleSuite) read(rel string) string {
	body, err := os.ReadFile(filepath.Join(s.root, filepath.FromSlash(rel)))
	s.Require().NoError(err)
	return string(body)
}

func (s *SpliceModuleSuite) inRoot() context.Context {
	return WithCurrentWorkingDirectory(context.Background(), s.root)
}

// leased grants writes under allowed/ alone, and its judge refuses
// claimed.go the way the guard refuses another lease's file.
func (s *SpliceModuleSuite) leased() context.Context {
	ctx := sandbox.WithPolicy(context.Background(), &sandbox.Policy{FS: filesystem.Ruleset{Rules: []filesystem.Rule{
		{Path: s.root, Read: true},
		{Path: filepath.Join(s.root, "allowed"), Read: true, Write: true},
	}}})
	ctx = WithEditJudge(ctx, EditJudge{
		Covers: func(_ context.Context, path string) bool { return strings.HasPrefix(path, s.root) },
		Grade: func(_ context.Context, path string, _, _ []byte) error {
			if filepath.Base(path) == "claimed.go" {
				return errors.New("refused by the guard [claimed-declaration]: lease other claims it")
			}
			return nil
		},
	})
	return WithCurrentWorkingDirectory(ctx, s.root)
}

func (s *SpliceModuleSuite) plan(ctx context.Context, changes ...types.SpliceChange) types.Plan {
	p, err := SplicePlan(ctx, changes)
	s.Require().NoError(err)
	return p
}

func (s *SpliceModuleSuite) apply(ctx context.Context, p types.Plan) types.Result[types.Applied] {
	r, err := SpliceApply(ctx, p)
	s.Require().NoError(err)
	return r
}

// failure is r's Diagnostic with its message cut to the prefix
// asserted, so the comparison covers every other field.
func (s *SpliceModuleSuite) failure(r types.Result[types.Applied], prefix string) types.Diagnostic {
	s.Require().False(r.IsOk())
	got := *r.Error
	s.Require().True(strings.HasPrefix(got.Message, prefix), got.Message)
	got.Message = prefix
	return got
}

func refusedDiagnostic(message string) types.Diagnostic {
	return types.Diagnostic{
		Code:    string(types.EditPlanRefused),
		Message: message,
		URL:     types.CodeURL(types.EditPlanRefused),
		Hint:    "fix each refusal, then plan again: nothing was written",
	}
}

func (s *SpliceModuleSuite) TestTheModuleDeclaresItsMethods() {
	names := make([]string, len(Splice.Methods))
	for i, m := range Splice.Methods {
		names[i] = BuzzMethodName(m)
	}

	s.Equal([]string{
		"create", "createFrom", "replace", "replaceFrom", "replaceAcross", "remove", "move", "fix", "rename", "patch", "jsonPatch",
		"template", "templateText", "templateValue", "templateJoin", "render", "plan", "diff", "apply",
	}, names)
}

func (s *SpliceModuleSuite) TestReplaceDefaultsToOneLiteralOccurrence() {
	c, err := SpliceReplace(s.inRoot(), "a.go", "x", "y", types.ReplaceOptions{})
	s.Require().NoError(err)
	s.Equal(types.SpliceChange{Kind: types.ChangeReplace, Path: "a.go", Old: "x", New: "y", Count: types.ReplaceOnce, Syntax: types.MatchLiteral}, c)
}

func (s *SpliceModuleSuite) TestReplaceCarriesItsOptions() {
	c, err := SpliceReplace(s.inRoot(), "a.go", `x (\d)`, "y $1", types.ReplaceOptions{Count: types.ReplaceEvery, Syntax: types.MatchRegex})
	s.Require().NoError(err)
	s.Equal(types.SpliceChange{Kind: types.ChangeReplace, Path: "a.go", Old: `x (\d)`, New: "y $1", Count: types.ReplaceEvery, Syntax: types.MatchRegex}, c)
}

func (s *SpliceModuleSuite) TestAnOptionOutsideItsEnumIsThePlansRefusal() {
	c, err := SpliceReplace(s.inRoot(), "a.go", "x = 1", "x = 2", types.ReplaceOptions{Count: "all"})
	s.Require().NoError(err)

	p := s.plan(s.inRoot(), c)

	s.Equal([]types.Refusal{{Path: "a.go", Reason: `count "all" is neither once nor every; build the change with splice\replace`}}, p.Refused)
}

func (s *SpliceModuleSuite) TestReplaceEveryRegexWritesEveryMatch() {
	s.write("a.go", "x 1\nx 2\n")
	c, _ := SpliceReplace(s.inRoot(), "a.go", `x (\d)`, "y $1", types.ReplaceOptions{Count: types.ReplaceEvery, Syntax: types.MatchRegex})

	s.Require().True(s.apply(s.inRoot(), s.plan(s.inRoot(), c)).IsOk())

	s.Equal("y 1\ny 2\n", s.read("a.go"))
}

func (s *SpliceModuleSuite) TestCreateCarriesTheContent() {
	c, err := SpliceCreate(s.inRoot(), "b.go", "package b\n", types.CreateOptions{})
	s.Require().NoError(err)
	s.Equal(types.SpliceChange{Kind: types.ChangeCreate, Path: "b.go", New: "package b\n"}, c)
}

func (s *SpliceModuleSuite) TestRemoveOfOneFileIsApplied() {
	c, err := SpliceRemove(s.inRoot(), "a.go", types.RemoveOptions{})
	s.Require().NoError(err)
	s.Equal(types.SpliceChange{Kind: types.ChangeRemove, Path: "a.go"}, c)

	s.Require().True(s.apply(s.inRoot(), s.plan(s.inRoot(), c)).IsOk())

	s.NoFileExists(filepath.Join(s.root, "a.go"))
}

func (s *SpliceModuleSuite) TestRemovingADirectoryAMoveEmptiesIsApplied() {
	s.write("dir/b.go", "package b\n")
	move, _ := SpliceMove(s.inRoot(), "dir/b.go", "kept/b.go")
	dir, _ := SpliceRemove(s.inRoot(), "dir", types.RemoveOptions{})

	p := s.plan(s.inRoot(), move, dir)
	s.Require().Empty(p.Refused)
	s.Equal([]string{"dir"}, p.RemovesDirs)
	s.False(p.NothingToDo)

	s.Require().True(s.apply(s.inRoot(), p).IsOk())
	s.NoDirExists(filepath.Join(s.root, "dir"))
	s.Equal("package b\n", s.read("kept/b.go"))
}

func (s *SpliceModuleSuite) TestRemovingOnlyAnEmptyDirectoryIsApplied() {
	s.Require().NoError(os.Mkdir(filepath.Join(s.root, "empty"), 0o755))
	dir, _ := SpliceRemove(s.inRoot(), "empty", types.RemoveOptions{})

	p := s.plan(s.inRoot(), dir)
	s.Require().Empty(p.Refused)
	s.False(p.NothingToDo)

	s.Require().True(s.apply(s.inRoot(), p).IsOk())
	s.NoDirExists(filepath.Join(s.root, "empty"))
}

func (s *SpliceModuleSuite) TestANonEmptyDirectoryIsRefusedWithACatchableCode() {
	s.write("dir/b.go", "package b\n")
	s.write("dir/c.go", "package b\n")
	file, _ := SpliceRemove(s.inRoot(), "dir/b.go", types.RemoveOptions{})
	dir, _ := SpliceRemove(s.inRoot(), "dir", types.RemoveOptions{})

	p := s.plan(s.inRoot(), file, dir)
	s.Require().Len(p.Refused, 1)
	s.Equal(string(types.EditDirNotEmpty), p.Refused[0].Code)
	s.Contains(p.Refused[0].Reason, "dir/c.go")

	r := s.apply(s.inRoot(), p)
	s.Equal(types.Diagnostic{
		Code:    string(types.EditDirNotEmpty),
		Message: "dir: holds dir/c.go",
		URL:     types.CodeURL(types.EditDirNotEmpty),
		Hint:    "fix each refusal, then plan again: nothing was written",
	}, s.failure(r, "dir: holds dir/c.go"))
	s.FileExists(filepath.Join(s.root, "dir", "b.go"))
}

func (s *SpliceModuleSuite) TestRemovingAnAbsentPathIsRefusedUnlessAllowedMissing() {
	strict, _ := SpliceRemove(s.inRoot(), "gone.go", types.RemoveOptions{})
	p := s.plan(s.inRoot(), strict)
	s.Require().Len(p.Refused, 1)
	s.Equal(string(types.EditPathMissing), p.Refused[0].Code)

	allowed, err := SpliceRemove(s.inRoot(), "gone.go", types.RemoveOptions{AllowMissing: true})
	s.Require().NoError(err)
	s.Equal(types.SpliceChange{Kind: types.ChangeRemove, Path: "gone.go", AllowMissing: true}, allowed)
	p = s.plan(s.inRoot(), allowed)
	s.Empty(p.Refused)
	s.Equal([]types.SpliceChange{allowed}, p.Already)
	s.True(p.NothingToDo)
}

func (s *SpliceModuleSuite) TestARefusalOfMixedCodesKeepsTheAggregateCode() {
	gone, _ := SpliceRemove(s.inRoot(), "gone.go", types.RemoveOptions{})
	bad := types.SpliceChange{Path: "a.go", Old: "x", New: "y"}

	r := s.apply(s.inRoot(), s.plan(s.inRoot(), gone, bad))

	s.Require().False(r.IsOk())
	s.Equal(string(types.EditPlanRefused), r.Error.Code)
}

func (s *SpliceModuleSuite) TestTheDescribingConstructorsCarryTheirArguments() {
	across, _ := SpliceReplaceAcross(s.inRoot(), []string{"a.go", "b.go"}, "x", "y", types.ReplaceOptions{Count: types.ReplaceEvery})
	recursive, _ := SpliceRemove(s.inRoot(), "old", types.RemoveOptions{Recursive: true})
	executable, _ := SpliceCreate(s.inRoot(), "run.sh", "#!/bin/sh\n", types.CreateOptions{Mode: types.FileExecutable})
	move, _ := SpliceMove(s.inRoot(), "a.go", "b.go")
	patch, _ := SplicePatch(s.inRoot(), "--- a/a.go\n")
	ops := []types.ValueOp{{Op: types.PatchOpReplace, At: []string{"version"}, Value: "2"}}
	jsonPatch, _ := SpliceJSONPatch(s.inRoot(), "package.json", ops)

	s.Equal([]types.SpliceChange{
		{Kind: types.ChangeReplace, Paths: []string{"a.go", "b.go"}, Old: "x", New: "y", Count: types.ReplaceEvery, Syntax: types.MatchLiteral},
		{Kind: types.ChangeRemove, Path: "old", Recursive: true},
		{Kind: types.ChangeCreate, Path: "run.sh", New: "#!/bin/sh\n", Mode: types.FileExecutable},
		{Kind: types.ChangeMove, Path: "a.go", To: "b.go"},
		{Kind: types.ChangePatch, Diff: "--- a/a.go\n"},
		{Kind: types.ChangeJSONPatch, Path: "package.json", Ops: ops},
	}, []types.SpliceChange{across, recursive, executable, move, patch, jsonPatch})
}

func (s *SpliceModuleSuite) TestAChangeWithNoKindIsThePlansRefusal() {
	p := s.plan(s.inRoot(), types.SpliceChange{Path: "a.go", Old: "x = 1", New: "x = 2"})

	s.Equal([]types.Refusal{{Path: "a.go",
		Reason: `"" is not a change kind; build the change with a splice constructor`}}, p.Refused)
	s.Equal("package a\n\nvar x = 1\n", s.read("a.go"))
}

func (s *SpliceModuleSuite) refusesLeasedMove(from, to string) {
	p := s.plan(s.leased(), types.SpliceChange{Kind: types.ChangeMove, Path: from, To: to})
	s.NotEmpty(p.Refused, "%s to %s", from, to)
}

func (s *SpliceModuleSuite) TestMoveRefusesADestinationOutsideTheLease() {
	s.write("allowed/input.go", "original")
	s.refusesLeasedMove("a.go", "allowed/output.go")
}

func (s *SpliceModuleSuite) TestMoveRefusesADestinationOutsideTheLeaseFromInside() {
	s.write("allowed/input.go", "original")
	s.refusesLeasedMove("allowed/input.go", "outside.go")
}

func (s *SpliceModuleSuite) TestMoveRefusesAClaimedDestination() {
	s.write("allowed/input.go", "original")
	s.refusesLeasedMove("allowed/input.go", "allowed/claimed.go")
}

func (s *SpliceModuleSuite) TestMoveGradesTheSourceByNameAndTheDestinationByContent() {
	want := s.read("a.go")
	type graded struct{ before, after string }
	seen := map[string]graded{}
	ctx := WithEditJudge(s.inRoot(), EditJudge{
		Covers: func(context.Context, string) bool { return true },
		Grade: func(_ context.Context, name string, before, after []byte) error {
			seen[filepath.Base(name)] = graded{string(before), string(after)}
			return nil
		},
	})
	move := types.SpliceChange{Kind: types.ChangeMove, Path: "a.go", To: "b.go"}

	s.Empty(s.plan(ctx, move).Refused)

	s.Equal(graded{}, seen["a.go"])
	s.Equal(graded{after: want}, seen["b.go"])
}

func (s *SpliceModuleSuite) TestMoveTellsTheJudgeTheDestinationsSource() {
	sources := map[string]string{}
	ctx := WithEditJudge(s.inRoot(), EditJudge{
		Covers: func(context.Context, string) bool { return true },
		Grade: func(ctx context.Context, name string, _, _ []byte) error {
			if source, ok := MoveSourceFromContext(ctx); ok {
				sources[filepath.Base(name)] = source
			}
			return nil
		},
	})
	move := types.SpliceChange{Kind: types.ChangeMove, Path: "a.go", To: "b.go"}
	create := types.SpliceChange{Kind: types.ChangeCreate, Path: "c.go", New: "content"}

	s.Empty(s.plan(ctx, move, create).Refused)

	s.Equal(map[string]string{"b.go": filepath.Join(s.root, "a.go")}, sources)
}

func (s *SpliceModuleSuite) TestMoveRefusesDestinationContentTheJudgeDenies() {
	ctx := WithEditJudge(s.inRoot(), EditJudge{
		Covers: func(context.Context, string) bool { return true },
		Grade: func(_ context.Context, _ string, _, after []byte) error {
			if len(after) > 0 {
				return errors.New("content denied")
			}
			return nil
		},
	})
	move := types.SpliceChange{Kind: types.ChangeMove, Path: "a.go", To: "b.go"}

	s.NotEmpty(s.plan(ctx, move).Refused)
}

func (s *SpliceModuleSuite) TestMoveBesideAContentEditStillGradesTheEdit() {
	ctx := WithEditJudge(s.inRoot(), EditJudge{
		Covers: func(context.Context, string) bool { return true },
		Grade: func(_ context.Context, name string, _, _ []byte) error {
			if filepath.Base(name) == "c.go" {
				return errors.New("content edit")
			}
			return nil
		},
	})
	move := types.SpliceChange{Kind: types.ChangeMove, Path: "a.go", To: "b.go"}
	create := types.SpliceChange{Kind: types.ChangeCreate, Path: "c.go", New: "content"}

	s.NotEmpty(s.plan(ctx, move, create).Refused)
}

// importing writes a magusfile whose first line imports the spell at
// spells/house.buzz.
func (s *SpliceModuleSuite) importing() {
	s.write("magusfile.buzz", "import \"spells/house\" as house;\n")
	s.write("spells/house.buzz", "export fun brew() > void {}\n")
}

func (s *SpliceModuleSuite) brokenHouse(taken string) types.Refusal {
	return types.Refusal{Path: "magusfile.buzz", Line: 1, Column: 1, Rule: "workspace-load", Reason: fmt.Sprintf(
		`import "spells/house" reads spells/house.buzz, which this plan %s, and nothing else answers it, so the workspace would stop loading: add the splice\replace of this import in magusfile.buzz to the same plan`,
		taken)}
}

// A worker moved a spell before editing the magusfile that imports it,
// and no edit route could load the workspace again.
func (s *SpliceModuleSuite) TestAPlanMovingAnImportedSpellIsRefused() {
	s.importing()
	move, err := SpliceMove(s.inRoot(), "spells/house.buzz", "spells/kept/house.buzz")
	s.Require().NoError(err)

	p := s.plan(s.inRoot(), move)

	s.Equal([]types.Refusal{s.brokenHouse("moves to spells/kept/house.buzz")}, p.Refused)
	s.False(s.apply(s.inRoot(), p).IsOk())
	s.FileExists(filepath.Join(s.root, "spells", "house.buzz"))
}

func (s *SpliceModuleSuite) TestAPlanMovingTheSpellAndItsImportPasses() {
	s.importing()
	move, err := SpliceMove(s.inRoot(), "spells/house.buzz", "spells/kept/house.buzz")
	s.Require().NoError(err)
	fix, err := SpliceReplace(s.inRoot(), "magusfile.buzz", `"spells/house"`, `"spells/kept/house"`, types.ReplaceOptions{})
	s.Require().NoError(err)

	p := s.plan(s.inRoot(), move, fix)

	s.Require().Empty(p.Refused)
	s.Require().True(s.apply(s.inRoot(), p).IsOk())
	s.Equal("import \"spells/kept/house\" as house;\n", s.read("magusfile.buzz"))
	s.FileExists(filepath.Join(s.root, "spells", "kept", "house.buzz"))
}

func (s *SpliceModuleSuite) TestAPlanRemovingAnImportedSpellIsRefused() {
	s.importing()
	remove, err := SpliceRemove(s.inRoot(), "spells/house.buzz", types.RemoveOptions{})
	s.Require().NoError(err)

	p := s.plan(s.inRoot(), remove)

	s.Equal([]types.Refusal{s.brokenHouse("removes")}, p.Refused)
	s.FileExists(filepath.Join(s.root, "spells", "house.buzz"))
}

func (s *SpliceModuleSuite) TestAPlanMovingAnUnimportedFilePasses() {
	s.importing()
	s.write("spells/cold.buzz", "export fun cold() > void {}\n")
	move, err := SpliceMove(s.inRoot(), "spells/cold.buzz", "spells/kept/cold.buzz")
	s.Require().NoError(err)

	p := s.plan(s.inRoot(), move)

	s.Require().Empty(p.Refused)
	s.True(s.apply(s.inRoot(), p).IsOk())
}

func fixEdit(path, body string, start, end int, old, replacement string) string {
	return fmt.Sprintf(`{"path":%q,"digest":"sha256:%x","start":{"line":1,"column":%d},"end":{"line":1,"column":%d},"expected":%q,"replacement":%q}`,
		path, sha256.Sum256([]byte(body)), start, end, old, replacement)
}

func (s *SpliceModuleSuite) fix(edits ...string) types.SpliceChange {
	c, err := SpliceFix(s.inRoot(), fmt.Sprintf(`{"api_version":"magus.splice/v1alpha1","edits":[%s]}`, strings.Join(edits, ",")))
	s.Require().NoError(err)
	return c
}

func (s *SpliceModuleSuite) TestFixPreviewAndApply() {
	ctx := s.inRoot()
	const body = "éab\n"
	s.write("one", body)
	s.write("two", "cat")
	change := s.fix(
		fixEdit("one", body, 4, 5, "b", ""),
		fixEdit("two", "cat", 4, 4, "", "s"),
		fixEdit("one", body, 3, 4, "a", "界"),
	)
	plan := s.plan(ctx, change)
	s.Require().Empty(plan.Refused)
	preview, err := SpliceDiff(ctx, plan, types.DiffOptions{})
	s.Require().NoError(err)
	s.Require().True(preview.IsOk())
	s.Contains(preview.Value, "+é界")
	s.Contains(preview.Value, "+cats")
	s.Equal(body, s.read("one"))
	s.Equal("cat", s.read("two"))
	s.Require().True(s.apply(ctx, plan).IsOk())
	s.Equal("é界\n", s.read("one"))
	s.Equal("cats", s.read("two"))
}

func (s *SpliceModuleSuite) TestFixPreviewPreservesLineEndings() {
	ctx := s.inRoot()
	s.write("one", "a\r\n")
	s.write("two", "b")
	removeCR := fixEdit("one", "a\r\n", 2, 3, "\r", "")
	addLF := fixEdit("two", "b", 2, 2, "", "\n")
	for _, edits := range [][]string{{removeCR}, {removeCR, addLF}} {
		plan := s.plan(ctx, s.fix(edits...))
		s.Require().Empty(plan.Refused)
		preview, err := SpliceDiff(ctx, plan, types.DiffOptions{})
		s.Require().NoError(err)
		s.Require().True(preview.IsOk())
		s.Contains(preview.Value, "-a\r\n+a\n")
		if len(edits) > 1 {
			s.Contains(preview.Value, "-b\n\\ No newline at end of file\n+b\n")
		}
	}
}

func (s *SpliceModuleSuite) TestFixRejectsMultilineDiffLabels() {
	for _, path := range []string{"one\n+++ two", "one\r--- two"} {
		s.write(path, "a")
		change := s.fix(fixEdit(path, "a", 1, 2, "a", "b"))
		s.NotEmpty(s.plan(s.inRoot(), change).Refused)
	}
}

func (s *SpliceModuleSuite) TestFixRefusesEntireProposal() {
	ctx := s.inRoot()
	const body = "éab\n"
	s.write("one", body)
	s.write("two", "cat")
	s.write("invalid", "a\xff")
	valid := fixEdit("one", body, 3, 4, "a", "A")
	other := fixEdit("two", "cat", 1, 2, "c", "b")
	for name, bad := range map[string]string{
		"unknown":             strings.Replace(valid, `"path"`, `"extra":1,"path"`, 1),
		"missing expected":    strings.Replace(valid, `"expected":"a",`, "", 1),
		"missing replacement": strings.Replace(valid, `,"replacement":"A"`, "", 1),
		"missing digest":      strings.Replace(valid, fmt.Sprintf(`"digest":"sha256:%x",`, sha256.Sum256([]byte(body))), "", 1),
		"missing start":       strings.Replace(valid, `"start":{"line":1,"column":3}`, `"start":null`, 1),
		"empty":               fixEdit("one", body, 3, 3, "", ""),
		"wrong text":          fixEdit("one", body, 3, 4, "z", "A"),
		"wrong empty":         fixEdit("one", body, 3, 4, "", "A"),
		"zero":                fixEdit("one", body, 0, 1, "", "A"),
		"past line":           fixEdit("one", body, 6, 6, "", "A"),
		"reversed":            fixEdit("one", body, 4, 3, "", "A"),
		"split rune":          fixEdit("one", body, 2, 2, "", "A"),
		"invalid UTF-8":       fixEdit("invalid", "a\xff", 1, 2, "a", "b"),
		"stale":               fixEdit("one", "éab", 3, 4, "a", "A"),
		"traversal":           fixEdit("x/../one", body, 3, 4, "a", "A"),
		"backslash":           fixEdit("x\\one", body, 3, 4, "a", "A"),
		"absolute":            fixEdit("/one", body, 3, 4, "a", "A"),
		"duplicate":           fmt.Sprintf("%s,%s", valid, valid),
		"overlap":             fmt.Sprintf("%s,%s", valid, fixEdit("one", body, 1, 4, "éa", "A")),
		"inconsistent digest": fmt.Sprintf("%s,%s", valid, fixEdit("one", "éab", 4, 5, "b", "B")),
	} {
		s.Run(name, func() {
			plan := s.plan(ctx, s.fix(other, bad))
			s.Require().NotEmpty(plan.Refused)
			s.False(s.apply(ctx, plan).IsOk())
			s.Equal(body, s.read("one"))
			s.Equal("cat", s.read("two"))
		})
	}
	s.NotEmpty(s.plan(ctx, s.fix()).Refused)
	change := s.fix(valid)
	change.FixJSON = strings.Replace(change.FixJSON, "v1alpha1", "v2", 1)
	s.NotEmpty(s.plan(ctx, change).Refused)
}

func (s *SpliceModuleSuite) TestFixRechecksProposalAndFilesBeforeApply() {
	ctx := s.inRoot()
	s.write("one", "abc")
	s.write("two", "def")
	change := s.fix(fixEdit("one", "abc", 1, 2, "a", "A"), fixEdit("two", "def", 1, 2, "d", "D"))
	s.NotEmpty(s.plan(s.leased(), change).Refused)
	plan := s.plan(ctx, change)
	s.Require().Empty(plan.Refused)
	preview, err := SpliceDiff(ctx, plan, types.DiffOptions{})
	s.Require().NoError(err)
	s.Require().True(preview.IsOk())
	plan.Changes[0].FixJSON = strings.Replace(change.FixJSON, `"A"`, `"B"`, 1)
	s.False(s.apply(ctx, plan).IsOk())
	plan.Changes[0] = change
	s.write("two", "def!")
	s.False(s.apply(ctx, plan).IsOk())
	s.Equal("abc", s.read("one"))
	s.Equal("def!", s.read("two"))
}

func (s *SpliceModuleSuite) TestMovePreviewAndApply() {
	ctx := s.inRoot()
	move, err := SpliceMove(ctx, "a.go", "nested/b.go")
	s.Require().NoError(err)
	plan, err := SplicePlan(ctx, []types.SpliceChange{move})
	s.Require().NoError(err)
	s.Require().Empty(plan.Refused)
	preview, err := SpliceDiff(ctx, plan, types.DiffOptions{})
	s.Require().NoError(err)
	s.Equal("rename from a.go\nrename to nested/b.go\n", preview.Value)
	want := s.read("a.go")
	applied, err := SpliceApply(ctx, plan)
	s.Require().NoError(err)
	s.Require().Len(applied.Value.Written, 2)
	s.Equal(want, s.read("nested/b.go"))
	s.NoFileExists(filepath.Join(s.root, "a.go"))
}

func (s *SpliceModuleSuite) TestMoveWithEdits() {
	for _, path := range []string{"a.go", "b.go"} {
		for _, moveFirst := range []bool{false, true} {
			s.Run(fmt.Sprintf("%s/move-first=%t", path, moveFirst), func() {
				s.SetupTest()
				ctx := s.inRoot()
				move, err := SpliceMove(ctx, "a.go", "b.go")
				s.Require().NoError(err)
				change, err := SpliceReplace(ctx, path, "x = 1", "x = 2", types.ReplaceOptions{})
				s.Require().NoError(err)
				changes := []types.SpliceChange{change, move}
				if moveFirst {
					changes[0], changes[1] = move, change
				}

				p := s.plan(ctx, changes...)
				s.Require().Empty(p.Refused)
				one := 1
				diff, err := SpliceDiff(ctx, p, types.DiffOptions{Context: &one})
				s.Require().NoError(err)
				s.Require().Nil(diff.Error)
				s.Equal("rename from a.go\nrename to b.go\n--- a.go\n+++ b.go\n@@ -2,2 +2,2 @@\n \n-var x = 1\n+var x = 2\n", diff.Value)
				s.Equal("package a\n\nvar x = 1\n", s.read("a.go"))
				s.NoFileExists(filepath.Join(s.root, "b.go"))

				r := s.apply(ctx, p)
				s.Require().True(r.IsOk(), "%+v", r.Error)
				s.Equal(p.Files, r.Value.Written)
				s.Equal("package a\n\nvar x = 2\n", s.read("b.go"))
				s.NoFileExists(filepath.Join(s.root, "a.go"))
			})
		}
	}
}

func (s *SpliceModuleSuite) TestEditedMoveGradesFinalContentAndSpendsOnlyOnFreshApply() {
	var spent int
	ctx := WithEditJudge(s.inRoot(), EditJudge{
		Covers: func(context.Context, string) bool { return true },
		Grade: func(ctx context.Context, name string, _, after []byte) error {
			if filepath.Base(name) == "b.go" && after != nil {
				_, renamed := MoveSourceFromContext(ctx)
				s.False(renamed)
				s.Contains(string(after), "var x = 2")
				if !IsEditPreview(ctx) {
					spent++
				}
			}
			return nil
		},
	})
	move, err := SpliceMove(ctx, "a.go", "b.go")
	s.Require().NoError(err)
	change, err := SpliceReplace(ctx, "b.go", "x = 1", "x = 2", types.ReplaceOptions{})
	s.Require().NoError(err)
	stale := s.plan(ctx, move, change)
	s.Require().Empty(stale.Refused)
	const concurrent = "package a\n\nvar x = 1\n// concurrent\n"
	s.write("a.go", concurrent)

	s.False(s.apply(ctx, stale).IsOk())
	s.Zero(spent)
	s.Equal(concurrent, s.read("a.go"))
	s.NoFileExists(filepath.Join(s.root, "b.go"))
	s.True(s.apply(ctx, s.plan(ctx, move, change)).IsOk())
	s.Equal(1, spent)
}

func (s *SpliceModuleSuite) TestEditedMoveRefusedAtSpendKeepsSource() {
	var spent int
	ctx := s.spending(&spent, "already spent")
	move, err := SpliceMove(ctx, "a.go", "b.go")
	s.Require().NoError(err)
	change, err := SpliceReplace(ctx, "a.go", "x = 1", "x = 2", types.ReplaceOptions{})
	s.Require().NoError(err)
	p := s.plan(ctx, change, move)
	s.Require().Empty(p.Refused)

	s.False(s.apply(ctx, p).IsOk())
	s.Equal(1, spent)
	s.Equal("package a\n\nvar x = 1\n", s.read("a.go"))
	s.NoFileExists(filepath.Join(s.root, "b.go"))
}

func (s *SpliceModuleSuite) TestDiffContextDefaultsToThreeLines() {
	s.write("a.go", "1\n2\n3\n4\n5\n6\n7\n8\n9\n")
	p := s.plan(s.inRoot(), types.SpliceChange{Kind: types.ChangeReplace, Path: "a.go", Old: "5", New: "five", Count: types.ReplaceOnce, Syntax: types.MatchLiteral})

	got, err := SpliceDiff(s.inRoot(), p, types.DiffOptions{})

	s.Require().NoError(err)
	s.Equal("--- a.go\n+++ edited\n@@ -2,7 +2,7 @@\n 2\n 3\n 4\n-5\n+five\n 6\n 7\n 8\n", got.Value)
}

func (s *SpliceModuleSuite) TestPlanWritesNothing() {
	p := s.plan(s.inRoot(), types.SpliceChange{Path: "a.go", Old: "x = 1", New: "x = 2", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace})

	s.Empty(p.Refused)
	s.False(p.NothingToDo)
	s.NotEmpty(p.Digest)
	s.Equal([]types.EditSpan{{Path: "a.go", Start: types.EditPosition{Line: 3, Column: 5}, End: types.EditPosition{Line: 3, Column: 10}}}, p.Spans)
	s.Require().Len(p.Files, 1)
	s.Equal("a.go", p.Files[0].Path)
	s.Equal("package a\n\nvar x = 1\n", s.read("a.go"))
}

func (s *SpliceModuleSuite) TestPlanRefusalsAreData() {
	p := s.plan(s.inRoot(), types.SpliceChange{Path: "missing.go", Old: "x", New: "y", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace})

	s.Equal([]types.Refusal{{Path: "missing.go", Reason: "no such file; a new file is a creation"}}, p.Refused)
	s.Empty(p.Digest)
	s.Empty(p.Files)
}

func (s *SpliceModuleSuite) TestPlanUnderALeaseRefusesOnePathAndAllowsAnother() {
	s.write("allowed/ok.go", "package ok\n")
	s.write("denied/no.go", "package no\n")

	p := s.plan(s.leased(),
		types.SpliceChange{Path: "allowed/ok.go", Old: "ok", New: "fine", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace},
		types.SpliceChange{Path: "denied/no.go", Old: "no", New: "nope", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace},
	)

	s.Require().Len(p.Refused, 1)
	s.Equal("denied/no.go", p.Refused[0].Path)
	s.Contains(p.Refused[0].Reason, string(types.PathWriteDenied))
	s.Equal("package no\n", s.read("denied/no.go"))
}

func (s *SpliceModuleSuite) TestPlanUnderALeaseAllowsTheGrantedPath() {
	s.write("allowed/ok.go", "package ok\n")
	ctx := s.leased()

	p := s.plan(ctx, types.SpliceChange{Path: "allowed/ok.go", Old: "ok", New: "fine", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace})
	s.Require().Empty(p.Refused)
	r := s.apply(ctx, p)

	s.Require().True(r.IsOk(), "%+v", r.Error)
	s.Equal("package fine\n", s.read("allowed/ok.go"))
}

// removing is ctx under a live lease that writes kept/ and holds gone/ for removal,
// narrowed from the job store as a script's policy is.
func (s *SpliceModuleSuite) removing() context.Context {
	testkit.Isolate(s.T())
	// A write glob grants only what it matches.
	s.write("kept/.keep", "")
	stateBase, err := xdg.StateDir()
	s.Require().NoError(err)
	loc := jobs.Location{StateBase: stateBase, CacheDir: s.T().TempDir(), Root: s.root}
	row := jobtypes.Job{ID: "fleet/w1", Parent: "fleet/root", State: jobtypes.StateRunning,
		Paths: jobtypes.Paths{Write: []string{"kept/**"}, Remove: []string{"gone"}}}
	_, err = jobs.NewStore(loc).Update(s.T().Context(), row.ID, func(cur *jobtypes.Job) { *cur = row })
	s.Require().NoError(err)
	base := &sandbox.Policy{FS: filesystem.Ruleset{Rules: []filesystem.Rule{{Path: s.root, Read: true, Write: true}}}}
	p, err := sandbox.NarrowToLease(s.T().Context(), base, loc, row.ID, jobtypes.LeaseSourceCheckout)
	s.Require().NoError(err)
	ctx := WithEditJudge(sandbox.WithPolicy(context.Background(), p), EditJudge{
		Covers: func(_ context.Context, path string) bool { return strings.HasPrefix(path, s.root) },
		Grade:  func(context.Context, string, []byte, []byte) error { return nil },
	})
	return WithCurrentWorkingDirectory(ctx, s.root)
}

func (s *SpliceModuleSuite) TestAnEditUnderARemoveClaimIsRefused() {
	s.write("gone/a.go", "package gone\n")
	s.write("gone/b.go", "package gone\n")

	p := s.plan(s.removing(),
		types.SpliceChange{Kind: types.ChangeReplace, Path: "gone/a.go", Old: "gone", New: "kept", Count: types.ReplaceOnce, Syntax: types.MatchLiteral},
		types.SpliceChange{Kind: types.ChangeRemove, Path: "gone/b.go"},
	)

	s.Require().Len(p.Refused, 1)
	s.Equal("gone/a.go", p.Refused[0].Path)
	s.Contains(p.Refused[0].Reason, "held for removal: move it out or remove it, or claim it under write")
}

func (s *SpliceModuleSuite) TestAMoveOutOfARemoveClaimIsApplied() {
	s.write("gone/a.go", "package gone\n")
	ctx := s.removing()

	r := s.apply(ctx, s.plan(ctx, types.SpliceChange{Kind: types.ChangeMove, Path: "gone/a.go", To: "kept/a.go"}))

	s.Require().True(r.IsOk(), "%+v", r.Error)
	s.Equal("package gone\n", s.read("kept/a.go"))
	s.NoFileExists(filepath.Join(s.root, "gone/a.go"))
}

func (s *SpliceModuleSuite) TestAMoveIntoARemoveClaimIsRefused() {
	s.write("kept/a.go", "package kept\n")
	s.write("gone/b.go", "package gone\n")

	p := s.plan(s.removing(), types.SpliceChange{Kind: types.ChangeMove, Path: "kept/a.go", To: "gone/a.go"})

	s.Require().Len(p.Refused, 1)
	s.Contains(p.Refused[0].Reason, "held for removal")
}

func (s *SpliceModuleSuite) TestPlanMeetsTheEditJudge() {
	s.write("allowed/claimed.go", "package claimed\n")

	p := s.plan(s.leased(), types.SpliceChange{Path: "allowed/claimed.go", Old: "claimed", New: "mine", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace})

	s.Equal([]types.Refusal{{Path: "allowed/claimed.go",
		Reason: "refused by the guard [claimed-declaration]: lease other claims it"}}, p.Refused)
}

func (s *SpliceModuleSuite) TestACreationMeetsTheWriteCheck() {
	p := s.plan(s.leased(),
		types.SpliceChange{Path: "allowed/new/a.go", New: "package a\n", Kind: types.ChangeCreate},
		types.SpliceChange{Path: "denied/b.go", New: "package b\n", Kind: types.ChangeCreate},
	)

	s.Require().Len(p.Refused, 1)
	s.Equal("denied/b.go", p.Refused[0].Path)
	s.Contains(p.Refused[0].Reason, string(types.PathWriteDenied))
}

func (s *SpliceModuleSuite) TestACreationPlansItsParents() {
	p := s.plan(s.inRoot(), types.SpliceChange{Path: "b/c/new.go", New: "package c\n", Kind: types.ChangeCreate})

	s.Empty(p.Refused)
	s.Equal([]string{"b", "b/c"}, p.MakesDirs)
	s.Require().Len(p.Files, 1)
	s.Empty(p.Files[0].DigestBefore)
}

func (s *SpliceModuleSuite) TestAReadDeniedPathIsNotRead() {
	ctx := sandbox.WithPolicy(context.Background(), &sandbox.Policy{FS: filesystem.Ruleset{Rules: []filesystem.Rule{
		{Path: filepath.Join(s.root, "open"), Read: true, Write: true},
	}}})
	ctx = WithCurrentWorkingDirectory(ctx, s.root)

	p := s.plan(ctx, types.SpliceChange{Path: "a.go", Old: "x = 1", New: "x = 2", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace})

	s.Require().Len(p.Refused, 1)
	s.Equal("a.go", p.Refused[0].Path)
	s.Contains(p.Refused[0].Reason, string(types.PathReadDenied))
}

func (s *SpliceModuleSuite) TestDiffReadsAsAPatch() {
	p := s.plan(s.inRoot(),
		types.SpliceChange{Path: "a.go", Old: "x = 1", New: "x = 2", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace},
		types.SpliceChange{Path: "b.go", New: "package b\n", Kind: types.ChangeCreate},
	)

	one := 1
	got, err := SpliceDiff(s.inRoot(), p, types.DiffOptions{Context: &one})

	s.Require().NoError(err)
	s.Equal("--- a.go\n+++ edited\n@@ -2,2 +2,2 @@\n \n-var x = 1\n+var x = 2\n"+
		"--- b.go\n+++ edited\n@@ -0,0 +1 @@\n+package b\n", got.Value)
	s.Nil(got.Error)
}

func (s *SpliceModuleSuite) TestDiffRefusesWholePreviewAfterTreeChanges() {
	p := s.plan(s.inRoot(),
		types.SpliceChange{Path: "a.go", Old: "x = 1", New: "x = 2", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace},
		types.SpliceChange{Path: "b.go", New: "package b\n", Kind: types.ChangeCreate})
	s.write("b.go", "other\n")
	got, err := SpliceDiff(s.inRoot(), p, types.DiffOptions{})
	s.Require().NoError(err)
	s.Require().NotNil(got.Error)
	s.Equal(string(types.EditPlanRefused), got.Error.Code)
	s.Contains(got.Error.Message, "b.go")
	s.Empty(got.Value)
	s.Equal("other\n", s.read("b.go"))
}

func (s *SpliceModuleSuite) TestApplyWritesThePlan() {
	p := s.plan(s.inRoot(), types.SpliceChange{Path: "a.go", Old: "x = 1", New: "x = 2", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace})

	r := s.apply(s.inRoot(), p)

	s.Require().True(r.IsOk(), "%+v", r.Error)
	s.Equal(types.Applied{Written: p.Files}, r.Value)
	s.Equal("package a\n\nvar x = 2\n", s.read("a.go"))
}

func (s *SpliceModuleSuite) TestARerunHasNothingToDo() {
	changes := []types.SpliceChange{
		{Path: "a.go", Old: "x = 1", New: "x = 2", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace},
		{Path: "b.go", New: "package b\n", Kind: types.ChangeCreate},
	}
	first := s.plan(s.inRoot(), changes...)
	s.Require().True(s.apply(s.inRoot(), first).IsOk())

	again := s.plan(s.inRoot(), changes...)
	r := s.apply(s.inRoot(), again)

	s.True(again.NothingToDo)
	s.Equal(changes, again.Already)
	s.Require().True(r.IsOk(), "%+v", r.Error)
	s.Equal(types.Applied{Written: []types.EditedFile{}, Already: 2, NothingToDo: true}, r.Value)
}

func (s *SpliceModuleSuite) TestReapplyingAnAppliedPlanHasNothingToDo() {
	p := s.plan(s.inRoot(), types.SpliceChange{Path: "a.go", Old: "x = 1", New: "x = 2", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace})
	s.Require().True(s.apply(s.inRoot(), p).IsOk())

	r := s.apply(s.inRoot(), p)

	s.Require().True(r.IsOk(), "%+v", r.Error)
	s.Equal(types.Applied{Written: []types.EditedFile{}, Already: 1, NothingToDo: true}, r.Value)
	s.Equal("package a\n\nvar x = 2\n", s.read("a.go"))
}

func (s *SpliceModuleSuite) TestADeletionRerunsWhileTheCommittedRevisionHoldsOld() {
	repo := testkit.NewRepository(s.T(), map[string]string{"a.go": "package a\n// gone\n"})
	ctx := WithCurrentWorkingDirectory(context.Background(), repo.Root())
	deletion := types.SpliceChange{Path: "a.go", Old: "// gone\n", New: "", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace}
	s.Require().True(s.apply(ctx, s.plan(ctx, deletion)).IsOk())

	again := s.plan(ctx, deletion)

	s.Empty(again.Refused)
	s.True(again.NothingToDo)
	s.Equal([]types.SpliceChange{deletion}, again.Already)
}

func (s *SpliceModuleSuite) TestADeletionTheCommittedRevisionLacksIsRefused() {
	repo := testkit.NewRepository(s.T(), map[string]string{"a.go": "package a\n"})
	ctx := WithCurrentWorkingDirectory(context.Background(), repo.Root())

	p := s.plan(ctx, types.SpliceChange{Path: "a.go", Old: "// gone\n", New: "", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace})

	s.Equal([]types.Refusal{{Path: "a.go", Reason: "old is absent here and in the committed revision, " +
		"so whether this deletion was applied cannot be told: name a line that stays, in old and in new, such as old \"<line that stays>\\n\" + \"// gone\\n\" and new \"<line that stays>\\n\""}}, p.Refused)
}

func (s *SpliceModuleSuite) TestApplyRefusesAPlanWithRefusals() {
	p := s.plan(s.inRoot(),
		types.SpliceChange{Path: "missing.go", Old: "x", New: "y", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace},
		types.SpliceChange{Kind: types.ChangeReplace, Path: "a.go", Old: "q", New: "r"},
	)

	r := s.apply(s.inRoot(), p)

	s.Require().False(r.IsOk())
	s.Equal(refusedDiagnostic("missing.go: no such file; a new file is a creation\n"+
		`a.go: count "" is neither once nor every; build the change with splice\replace`), *r.Error)
	s.Equal("package a\n\nvar x = 1\n", s.read("a.go"))
}

func (s *SpliceModuleSuite) TestApplyRefusesAStalePlan() {
	p := s.plan(s.inRoot(), types.SpliceChange{Path: "a.go", Old: "x = 1", New: "x = 2", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace})
	s.write("a.go", "package a\n\nvar x = 1\n// someone else's line\n")

	prefix := fmt.Sprintf("the tree changed since the plan was made (digest %s, now sha256:", p.Digest)
	s.Equal(refusedDiagnostic(prefix), s.failure(s.apply(s.inRoot(), p), prefix))
	s.Equal("package a\n\nvar x = 1\n// someone else's line\n", s.read("a.go"))
}

// spending counts the edit judge's grades that are not previews, the
// ones that spend a lease entry, and refuses each with refuse when set.
func (s *SpliceModuleSuite) spending(spent *int, refuse string) context.Context {
	ctx := WithEditJudge(context.Background(), EditJudge{
		Covers: func(_ context.Context, path string) bool { return strings.HasPrefix(path, s.root) },
		Grade: func(ctx context.Context, _ string, _, _ []byte) error {
			if IsEditPreview(ctx) {
				return nil
			}
			*spent++
			if refuse != "" {
				return errors.New(refuse)
			}
			return nil
		},
	})
	return WithCurrentWorkingDirectory(ctx, s.root)
}

func (s *SpliceModuleSuite) TestAStaleApplySpendsNothingAndAFreshOneSpendsOnce() {
	var spent int
	ctx := s.spending(&spent, "")
	change := types.SpliceChange{Path: "a.go", Old: "x = 1", New: "x = 2", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace}
	stale := s.plan(ctx, change)
	s.write("a.go", "package a\n\nvar x = 1\n// someone else's line\n")

	r := s.apply(ctx, stale)

	s.Require().False(r.IsOk())
	s.Equal(string(types.EditPlanRefused), r.Error.Code)
	s.Zero(spent, "a refused apply spends no entry")

	s.Require().True(s.apply(ctx, s.plan(ctx, change)).IsOk())
	s.Equal(1, spent, "a write spends its entry once")
}

func (s *SpliceModuleSuite) TestAnEntryTheWriteCannotSpendRefusesTheApply() {
	var spent int
	ctx := s.spending(&spent, "refused by the guard: the entry was spent first")
	p := s.plan(ctx, types.SpliceChange{Path: "a.go", Old: "x = 1", New: "x = 2", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace})
	s.Require().Empty(p.Refused, "a preview spends nothing, so nothing refuses it")

	r := s.apply(ctx, p)

	s.Equal(refusedDiagnostic("a.go: refused by the guard: the entry was spent first"), *r.Error)
	s.Equal(1, spent)
	s.Equal("package a\n\nvar x = 1\n", s.read("a.go"))
	entries, err := os.ReadDir(s.root)
	s.Require().NoError(err)
	s.Len(entries, 1, "the staged file is removed")
}

func (s *SpliceModuleSuite) TestAWriteFailureCarriesNoCode() {
	s.write("ro/a.go", "one\n")
	p := s.plan(s.inRoot(), types.SpliceChange{Path: "ro/a.go", Old: "one", New: "two", Count: types.ReplaceOnce, Syntax: types.MatchLiteral, Kind: types.ChangeReplace})
	s.Require().NoError(os.Chmod(filepath.Join(s.root, "ro"), 0o555))
	s.T().Cleanup(func() { _ = os.Chmod(filepath.Join(s.root, "ro"), 0o755) })

	prefix := "stage ro/a.go, nothing written"
	s.Equal(types.Diagnostic{Message: prefix}, s.failure(s.apply(s.inRoot(), p), prefix))
	s.Equal("one\n", s.read("ro/a.go"))
}

func (s *SpliceModuleSuite) TestNoMethodRaises() {
	for _, m := range Splice.Methods {
		s.False(m.Raises, m.Name)
	}
	s.NoError(ValidateModule(Splice.WithTags()))
}

func (s *SpliceModuleSuite) TestSpliceIsANativeModule() {
	s.True(slices.ContainsFunc(nativeModules, func(m Module) bool { return m.Name == "splice" }))
}

type spliceShape struct {
	name    string
	files   map[string]string
	changes []types.SpliceChange
}

// spliceShapes numbers every marked line, so each replace-once change
// meets one site and the plan converges.
func spliceShapes() []spliceShape {
	body := func(lines int, marked func(line int) string) string {
		var b strings.Builder
		for line := 1; line <= lines; line++ {
			if text := marked(line); text != "" {
				b.WriteString(text)
				continue
			}
			fmt.Fprintf(&b, "line %05d stays where it is\n", line)
		}
		return b.String()
	}
	old := func(line int) string { return fmt.Sprintf("old value %05d\n", line) }
	once := func(path string, line int) types.SpliceChange {
		return types.SpliceChange{Kind: types.ChangeReplace, Path: path, Old: old(line),
			New: fmt.Sprintf("new value %05d\n", line), Count: types.ReplaceOnce, Syntax: types.MatchLiteral}
	}
	every := func(step int) func(int) string {
		return func(line int) string {
			if line%step == 0 {
				return old(line)
			}
			return ""
		}
	}
	shapes := []spliceShape{
		{name: "32-lines/1-edit", files: map[string]string{"a.txt": body(32, every(16))},
			changes: []types.SpliceChange{once("a.txt", 16)}},
		{name: "8192-lines/1-edit", files: map[string]string{"a.txt": body(8192, every(4096))},
			changes: []types.SpliceChange{once("a.txt", 4096)}},
		{name: "8192-lines/128-edits", files: map[string]string{"a.txt": body(8192, every(64))}},
		{name: "8192-lines/1-edit-2048-sites", files: map[string]string{"a.txt": body(8192, func(line int) string {
			if line%4 == 0 {
				return "old value\n"
			}
			return ""
		})}, changes: []types.SpliceChange{{Kind: types.ChangeReplace, Path: "a.txt", Old: "old value\n",
			New: "new value\n", Count: types.ReplaceEvery, Syntax: types.MatchLiteral}}},
		{name: "128-files/1-edit-each", files: map[string]string{}},
		{name: "8192-lines/move-and-edit", files: map[string]string{"a.txt": body(8192, every(4096))},
			changes: []types.SpliceChange{{Kind: types.ChangeMove, Path: "a.txt", To: "b.txt"}, once("b.txt", 4096)}},
	}
	for line := 64; line <= 8192; line += 64 {
		shapes[2].changes = append(shapes[2].changes, once("a.txt", line))
	}
	for file := range 128 {
		path := fmt.Sprintf("pkg/file%03d.txt", file)
		shapes[4].files[path] = body(64, every(32))
		shapes[4].changes = append(shapes[4].changes, once(path, 32))
	}
	return shapes
}

func BenchmarkSpliceModule(b *testing.B) {
	for _, shape := range spliceShapes() {
		root := filesystem.ResolveRulePath(b.TempDir())
		ctx := WithCurrentWorkingDirectory(context.Background(), root)
		writes := len(shape.files)
		var destinations []string
		for _, change := range shape.changes {
			if change.Kind == types.ChangeMove {
				destinations = append(destinations, filepath.Join(root, change.To))
				writes++
			}
		}
		reset := func() {
			for _, dest := range destinations {
				if err := os.Remove(dest); err != nil && !os.IsNotExist(err) {
					b.Fatal(err)
				}
			}
			for rel, text := range shape.files {
				abs := filepath.Join(root, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
					b.Fatal(err)
				}
				if err := os.WriteFile(abs, []byte(text), 0o644); err != nil {
					b.Fatal(err)
				}
			}
		}
		plan := func() types.Plan {
			p, err := SplicePlan(ctx, shape.changes)
			if err != nil || len(p.Refused) > 0 || len(p.Spans) == 0 {
				b.Fatalf("plan: %v, refused %v, %d spans", err, p.Refused, len(p.Spans))
			}
			return p
		}
		b.Run(shape.name+"/plan", func(b *testing.B) {
			reset()
			b.ReportAllocs()
			for b.Loop() {
				plan()
			}
		})
		b.Run(shape.name+"/plan-apply", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				reset()
				b.StartTimer()
				r, err := SpliceApply(ctx, plan())
				if err != nil || !r.IsOk() || len(r.Value.Written) != writes {
					b.Fatalf("apply: %v, %+v", err, r)
				}
			}
		})
	}
}

type SpliceDiffSuite struct {
	suite.Suite
	root string
}

func TestSpliceDiff(t *testing.T) { suite.Run(t, new(SpliceDiffSuite)) }

func (s *SpliceDiffSuite) SetupTest() {
	s.root = filesystem.ResolveRulePath(s.T().TempDir())
}

func (s *SpliceDiffSuite) inRoot() context.Context {
	return WithCurrentWorkingDirectory(context.Background(), s.root)
}

func (s *SpliceDiffSuite) TestNamedPathsAreNotBuiltYet() {
	p, err := SplicePlan(s.inRoot(), []types.SpliceChange{{Kind: types.ChangeCreate, Path: "b.go", New: "package b\n"}})
	s.Require().NoError(err)
	s.Require().Empty(p.Refused)

	got, err := SpliceDiff(s.inRoot(), p, types.DiffOptions{Paths: []string{"b.go"}})

	s.Require().NoError(err)
	s.Require().NotNil(got.Error)
	s.Equal(refusedDiagnostic("b.go: DiffOptions.paths is not built yet; leave paths unset to diff every file"), *got.Error)
}

type SpliceRemoveSuite struct{ suite.Suite }

func TestSpliceRemove(t *testing.T) { suite.Run(t, new(SpliceRemoveSuite)) }

func (s *SpliceRemoveSuite) TestRemovableRefusesEveryFileYet() {
	s.Equal(`a.go: removal safety is not built yet; plan one splice\remove per file`,
		removable(context.Background(), s.T().TempDir(), "a.go"))
}

func (s *SpliceRemoveSuite) TestTrackedFilesAreNotListedYet() {
	files, err := trackedFiles(context.Background(), s.T().TempDir())("old")

	s.Empty(files)
	s.EqualError(err, `old: listing tracked files is not built yet, so plan one splice\remove per file`)
}
