//go:build !wasm

package std

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egladman/magus/libs/reagent/object"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
	typesvcs "github.com/egladman/magus/types/vcs"
	"github.com/stretchr/testify/suite"
)

type magusHandleSuite struct{ suite.Suite }

func TestMagusHandle(t *testing.T) { suite.Run(t, new(magusHandleSuite)) }

func (s *magusHandleSuite) TestJobResultDecodesThroughTheVersionedDecoder() {
	result, err := decodeJobResult(map[string]any{
		"api_version":   job.ResultAPIVersion,
		"changed_paths": []any{"internal/job/lifecycle.go"},
		"validation": map[string]any{
			"command":    "magus run test .",
			"output_ref": "out123",
		},
		"unresolved": map[string]any{"risks": []any{}},
	})
	s.Require().NoError(err)
	s.Equal(object.Version(job.ResultAPIVersion), result.Version)
	s.Equal("out123", result.Validation.OutputRef)
}

func (s *magusHandleSuite) TestJobResultRefusesAFieldTheVerifierIgnores() {
	_, err := decodeJobResult(map[string]any{
		"api_version":   job.ResultAPIVersion,
		"changed_paths": []any{},
		"validation":    map[string]any{},
		"unresolved":    map[string]any{"risks": []any{}},
		"claimed_pass":  true,
	})
	s.Require().ErrorContains(err, "claimed_pass")
}

func (s *magusHandleSuite) TestMovedPathsNamesEachDigestThatMoved() {
	at := typesvcs.Checkpoint{Revision: "r1"}
	c := types.Change{At: at, Digests: map[string]string{"a.go": "1", "b.go": "2"}}

	got := movedPaths(c, at, map[string]string{"a.go": "1", "b.go": "3", "c.go": "4"})

	s.Equal([]string{"b.go", "c.go"}, got)
}

func (s *magusHandleSuite) TestMovedPathsNamesAMovedRevision() {
	c := types.Change{At: typesvcs.Checkpoint{Revision: "r1"}}

	got := movedPaths(c, typesvcs.Checkpoint{Revision: "r2"}, nil)

	s.Equal([]string{"HEAD r1 -> r2"}, got)
}

func (s *magusHandleSuite) TestTierOptionsKeepTheVCSDiffForNoPaths() {
	got := tierOptions(types.Change{Since: "abc123"}, types.TierOptions{Base: "ignored", Paths: []string{}})

	s.Equal(types.TierOptions{Base: "abc123"}, got)
}

func (s *magusHandleSuite) TestTierOptionsKeepNamedPaths() {
	got := tierOptions(types.Change{}, types.TierOptions{Paths: []string{"notes/v1.md"}, Checkout: "/other"})

	s.Equal(types.TierOptions{Paths: []string{"notes/v1.md"}, Checkout: "/other"}, got)
}

// changeWorkspace is a workspace rooted at a temp repository, all a Change reads.
type changeWorkspace struct {
	types.WorkspaceRepository
	root string
}

func (w changeWorkspace) Root() string                  { return w.root }
func (w changeWorkspace) VCSOptions() types.VCSOptions { return types.VCSOptions{} }

// changeRepo is a git repository on a branch off main. Its working tree
// edits edit, deletes gone, moves old to moved and adds added.
func (s *magusHandleSuite) changeRepo() (context.Context, string) {
	if _, err := exec.LookPath("git"); err != nil {
		s.T().Skip("git not on PATH")
	}
	for _, kv := range [][2]string{
		{"GIT_AUTHOR_NAME", "t"}, {"GIT_AUTHOR_EMAIL", "t@t"},
		{"GIT_COMMITTER_NAME", "t"}, {"GIT_COMMITTER_EMAIL", "t@t"},
		{"GIT_CONFIG_GLOBAL", os.DevNull}, {"GIT_CONFIG_SYSTEM", os.DevNull},
		{"MAGUS_VCS_BASE_REF", ""}, {"MAGUS_VCS_GIT_BASE_REF", ""}, {"MAGUS_VCS_NAME", ""}, {"MAGUS_VCS_ENABLED", ""},
	} {
		s.T().Setenv(kv[0], kv[1])
	}
	dir := s.T().TempDir()
	git := func(args ...string) {
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		s.Require().NoError(err, string(out))
	}
	write := func(name, body string) {
		s.Require().NoError(os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644))
	}
	git("init", "-q", "-b", "main")
	write("keep.txt", "k\n")
	write("edit.txt", "a\nb\nc\n")
	write("gone.txt", "gone\n")
	write("old.txt", "moving\n")
	git("add", ".")
	git("commit", "-q", "-m", "base")
	git("checkout", "-q", "-b", "feat")
	write("edit.txt", "a\nB\nc\n")
	s.Require().NoError(os.Remove(filepath.Join(dir, "gone.txt")))
	s.Require().NoError(os.Rename(filepath.Join(dir, "old.txt"), filepath.Join(dir, "moved.txt")))
	write("added.txt", "new\n")
	return types.WithWorkspace(s.T().Context(), changeWorkspace{root: dir}), dir
}

func (s *magusHandleSuite) revParse(dir, rev string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", rev).Output()
	s.Require().NoError(err)
	return strings.TrimSpace(string(out))
}

func (s *magusHandleSuite) TestChangeBaseIsTheMergeBaseOfTheNamedRef() {
	ctx, dir := s.changeRepo()
	c, err := MagusChangeOpen(ctx, "main", types.ChangeOptions{})
	s.Require().NoError(err)

	got, err := MagusChangeBase(ctx, c)

	s.Require().NoError(err)
	s.Equal(types.ChangeBase{Ref: "main", Commit: s.revParse(dir, "main"), Source: "change"}, got)
}

func (s *magusHandleSuite) TestChangeBaseNamesTheConfiguredSource() {
	ctx, dir := s.changeRepo()
	s.T().Setenv("MAGUS_VCS_BASE_REF", "main")
	c, err := MagusChangeOpen(ctx, "", types.ChangeOptions{})
	s.Require().NoError(err)

	got, err := MagusChangeBase(ctx, c)

	s.Require().NoError(err)
	s.Equal(types.ChangeBase{Ref: "main", Commit: s.revParse(dir, "main"), Source: "MAGUS_VCS_BASE_REF"}, got)
}

func (s *magusHandleSuite) TestChangeBaseWithNoResolvableBaseIsAnErrorNamingIt() {
	ctx, _ := s.changeRepo()
	c, err := MagusChangeOpen(ctx, "nosuch", types.ChangeOptions{})
	s.Require().NoError(err)

	_, err = MagusChangeBase(ctx, c)

	s.Require().ErrorContains(err, `base "nosuch" (from change)`)
	_, err = MagusChangeFiles(ctx, c)
	s.Require().ErrorContains(err, `base "nosuch"`, "files() shares base()'s one meaning of no base")
}

func (s *magusHandleSuite) TestChangeFilesReportsARenameAsADeleteAndAnAdd() {
	ctx, _ := s.changeRepo()
	c, err := MagusChangeOpen(ctx, "main", types.ChangeOptions{})
	s.Require().NoError(err)

	got, err := MagusChangeFiles(ctx, c)

	s.Require().NoError(err)
	s.Equal(types.ChangedFiles{Renames: false, Files: []types.ChangedFile{
		{Path: "added.txt", Status: job.ChangeAdded},
		{Path: "edit.txt", Status: job.ChangeModified},
		{Path: "gone.txt", Status: job.ChangeDeleted},
		{Path: "moved.txt", Status: job.ChangeAdded},
		{Path: "old.txt", Status: job.ChangeDeleted},
	}}, got)
}

func (s *magusHandleSuite) TestChangeFilesReadsACommittedRange() {
	ctx, dir := s.changeRepo()
	out, err := exec.Command("git", "-C", dir, "add", "-A").CombinedOutput()
	s.Require().NoError(err, string(out))
	out, err = exec.Command("git", "-C", dir, "commit", "-q", "-m", "feat").CombinedOutput()
	s.Require().NoError(err, string(out))
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("uncommitted\n"), 0o644))
	c, err := MagusChangeOpen(ctx, "", types.ChangeOptions{Rev: "main...feat"})
	s.Require().NoError(err)

	got, err := MagusChangeFiles(ctx, c)

	s.Require().NoError(err)
	s.Equal([]types.ChangedFile{
		{Path: "added.txt", Status: job.ChangeAdded},
		{Path: "edit.txt", Status: job.ChangeModified},
		{Path: "gone.txt", Status: job.ChangeDeleted},
		{Path: "moved.txt", Status: job.ChangeAdded},
		{Path: "old.txt", Status: job.ChangeDeleted},
	}, got.Files, "the range is read, not the working tree's keep.txt")
	base, err := MagusChangeBase(ctx, c)
	s.Require().NoError(err)
	s.Equal("rev", base.Source)
}

func (s *magusHandleSuite) TestChangePatchIsZeroContextForTheGlobsNamed() {
	ctx, _ := s.changeRepo()
	c, err := MagusChangeOpen(ctx, "main", types.ChangeOptions{})
	s.Require().NoError(err)

	got, err := MagusChangePatch(ctx, c, []string{"edit.txt", "gone*"})

	s.Require().NoError(err)
	s.Equal("--- a/edit.txt\n+++ b/edit.txt\n@@ -2,1 +2,1 @@\n-b\n+B\n"+
		"--- a/gone.txt\n+++ /dev/null\n@@ -1,1 +0,0 @@\n-gone\n", got)
}

func (s *magusHandleSuite) TestChangeReadIsNullForAFileTheBaseLacks() {
	ctx, _ := s.changeRepo()
	c, err := MagusChangeOpen(ctx, "main", types.ChangeOptions{})
	s.Require().NoError(err)

	added, err := MagusChangeRead(ctx, c, "added.txt")
	s.Require().NoError(err)
	s.Nil(added)

	gone, err := MagusChangeRead(ctx, c, "gone.txt")
	s.Require().NoError(err)
	s.Require().NotNil(gone)
	s.Equal("gone\n", *gone)
}

func (s *magusHandleSuite) TestChangeMembersRaiseOnceTheTreeMoved() {
	ctx, dir := s.changeRepo()
	c, err := MagusChangeOpen(ctx, "main", types.ChangeOptions{})
	s.Require().NoError(err)
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "edit.txt"), []byte("moved on\n"), 0o644))

	_, err = MagusChangeRead(ctx, c, "edit.txt")

	s.Require().ErrorContains(err, "the tree moved")
}

func (s *magusHandleSuite) TestMovedPathsIsEmptyForTheSameTree() {
	at := typesvcs.Checkpoint{Revision: "r1", PatchDigest: "p"}
	c := types.Change{At: at, Digests: map[string]string{"a.go": "1"}}

	s.Empty(movedPaths(c, at, map[string]string{"a.go": "1"}))
}
