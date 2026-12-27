package vcs

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egladman/magus/internal/gen/typestest"
	"github.com/egladman/magus/internal/stamp"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// tarball builds an in-memory tar stream from name->content entries (a directory entry
// has empty content and a trailing slash in name).
func tarball(t *testing.T, entries map[string]string) *bytes.Reader {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, content := range entries {
		if content == "" && strings.HasSuffix(name, "/") {
			require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o755}))
			continue
		}
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(content))}))
		_, err := tw.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	return bytes.NewReader(buf.Bytes())
}

func TestExtractTar(t *testing.T) {
	dst := t.TempDir()
	err := extractTar(tarball(t, map[string]string{
		"magus.yaml":       "version: 1\n",
		"pkg/":             "",
		"pkg/service.buzz": "target build {}\n",
		"docs/readme.md":   "# hi\n",
	}), dst)
	require.NoError(t, err)

	got, err := os.ReadFile(filepath.Join(dst, "pkg", "service.buzz"))
	require.NoError(t, err)
	assert.Equal(t, "target build {}\n", string(got))
}

// TestExtractTarRejectsEscape locks in the defense-in-depth guard: a crafted entry whose
// path escapes the destination is refused rather than written outside dst.
func TestExtractTarRejectsEscape(t *testing.T) {
	dst := t.TempDir()
	err := extractTar(tarball(t, map[string]string{"../escape.txt": "pwned"}), dst)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "escapes the destination")
	_, statErr := os.Stat(filepath.Join(filepath.Dir(dst), "escape.txt"))
	assert.True(t, os.IsNotExist(statErr), "escaping entry must not be written")
}

// gitEnv is the environment the git subprocesses of this file's non-Repo fixtures (clones,
// bare and nested repositories, the other backends' parity tables) run under. The
// developer's own git config stays out through testkit.Main, which moves HOME. Beyond fixed
// identities for reproducible commits, GIT_TERMINAL_PROMPT=0 keeps a misconfigured fixture
// from hanging on a prompt.
func gitEnv() []string {
	return append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"GIT_TERMINAL_PROMPT=0")
}

// gitRun runs one git command in dir and fails the test if it does not succeed. Fixtures
// that start as a testkit.Repo run their later commands through it too, since a Repo
// cannot be made over a directory something else created.
func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = gitEnv()
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
}

// gitFixtureConfig is repo config every fixture repository gets, set by gitInitRepository and
// gitCloneShallow. Repo config is the only lever that reaches the git subprocesses
// production code spawns with its own environment, where gitEnv does not apply.
//
// maintenance.auto and gc.auto: nearly every mutating git command spawns `git maintenance
// run --auto --quiet --detach`, which outlives its parent by design and races t.TempDir
// cleanup into "unlinkat .git: directory not empty" under load.
//
// user.name and user.email: `git merge` wants an identity even with --no-commit, and a CI
// runner has no global one. StartMerge rightly uses the user's own. user.useConfigOnly
// stops git guessing one from the hostname, which succeeds on a laptop and fails on a
// runner, so a fixture missing the identity fails here as it would in CI.
var gitFixtureConfig = []string{"maintenance.auto=false", "gc.auto=0",
	"user.name=magus test", "user.email=test@example.com", "user.useConfigOnly=true"}

// gitConfigureFixture sets gitFixtureConfig on dir, a repository a fixture made some
// other way than gitInitRepository or gitCloneShallow.
func gitConfigureFixture(t *testing.T, dir string) {
	t.Helper()
	for _, kv := range gitFixtureConfig {
		k, v, _ := strings.Cut(kv, "=")
		gitRun(t, dir, "config", k, v)
	}
}

// gitInitRepository makes a throwaway repo at dir with files committed, for the parity tables
// whose backends all init into a directory the table made. Everything else starts from
// testkit.NewRepository. Skips if git is absent.
func gitInitRepository(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	run := func(args ...string) { gitRun(t, dir, args...) }
	run("init", "-q")
	gitConfigureFixture(t, dir)
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
	}
	run("add", "-A")
	run("commit", "-q", "-m", "init")
}

// TestExportRevision exercises the real git-archive -> tar -> temp-tree path, including
// the subdir re-rooting (a workspace root nested below the git root).
func TestExportRevision(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{
		"magus.yaml":       "version: 1\n",
		"pkg/service.buzz": "target build {}\n",
		"sub/proj/app.txt": "nested\n",
	}).Root()
	ctx := context.Background()

	// From the git root: the whole tree is exported, re-rooted at repo.
	dst := t.TempDir()
	require.NoError(t, gitVCS{}.ExportRevision(ctx, repo, "HEAD", dst))
	got, err := os.ReadFile(filepath.Join(dst, "pkg", "service.buzz"))
	require.NoError(t, err)
	assert.Equal(t, "target build {}\n", string(got))

	// From a subdir: only that subtree is exported, re-rooted so the subdir's own files
	// sit at the destination top level (app.txt, not sub/proj/app.txt).
	sub := filepath.Join(repo, "sub", "proj")
	dstSub := t.TempDir()
	require.NoError(t, gitVCS{}.ExportRevision(ctx, sub, "HEAD", dstSub))
	got, err = os.ReadFile(filepath.Join(dstSub, "app.txt"))
	require.NoError(t, err)
	assert.Equal(t, "nested\n", string(got))
	_, statErr := os.Stat(filepath.Join(dstSub, "magus.yaml"))
	assert.True(t, os.IsNotExist(statErr), "subdir export must not include repo-root files")
}

// TestExportRevisionBadRev reports a clear error (not a panic or hang) for an unknown rev.
func TestExportRevisionBadRev(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"magus.yaml": "version: 1\n"}).Root()
	err := gitVCS{}.ExportRevision(context.Background(), repo, "no-such-rev", t.TempDir())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no-such-rev")
}

func TestWriteManagedHookNewFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "post-checkout")
	body := gitHookBody("post-checkout", "magus server sync")
	changed, err := writeManagedSection(filepath.Dir(path), path, refreshMarkers, body, hookFile, stamp.Judge{})
	require.NoError(t, err)
	assert.True(t, changed)

	assert.Equal(t, "[ \"$3\" = \"1\" ] || exit 0\nmagus server sync >/dev/null 2>&1 || true\n", body,
		"post-checkout guards on the branch-checkout flag")
	assertFile(t, path, "#!/bin/sh\n\n"+refreshMarkers.section(body), 0o755)
}

func TestWriteManagedHookIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "post-merge")
	_, err := writeManagedSection(filepath.Dir(path), path, refreshMarkers, gitHookBody("post-merge", "magus server sync"), hookFile, stamp.Judge{})
	require.NoError(t, err)

	changed, err := writeManagedSection(filepath.Dir(path), path, refreshMarkers, gitHookBody("post-merge", "magus server sync"), hookFile, stamp.Judge{})
	require.NoError(t, err)
	assert.False(t, changed, "re-installing an unchanged section is a no-op")
}

func TestWriteManagedHookPreservesUserContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "post-rewrite")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\necho 'my own hook'\n"), 0o755))

	body := gitHookBody("post-rewrite", "magus server sync")
	changed, err := writeManagedSection(filepath.Dir(path), path, refreshMarkers, body, hookFile, stamp.Judge{})
	require.NoError(t, err)
	assert.True(t, changed)
	assertFile(t, path, "#!/bin/sh\necho 'my own hook'\n\n"+refreshMarkers.section(body), 0o755)
}

// TestInstallDriftHookInstallsBoth pins that both post-commit and pre-push get the
// managed section, that it is idempotent, and that a fail-open one-liner naming its hook
// is what got written: no shell logic beyond the command, pre-push's own arguments and
// the `|| true`.
func TestInstallDriftHookInstallsBoth(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()

	installed, err := gitVCS{}.InstallDriftHook(t.Context(), dir, "magus job run check-drift")
	require.NoError(t, err)
	assert.Equal(t, []string{"post-commit", "pre-push"}, installed)

	hooks := filepath.Join(dir, ".git", "hooks")
	assertFile(t, filepath.Join(hooks, "post-commit"),
		"#!/bin/sh\n\n"+driftMarkers.section("magus job run check-drift post-commit >/dev/null 2>&1 || true\n"), 0o755)
	assertFile(t, filepath.Join(hooks, "pre-push"),
		"#!/bin/sh\n\n"+driftMarkers.section("magus job run check-drift pre-push \"$@\" >/dev/null 2>&1 || true\n"), 0o755)

	again, err := gitVCS{}.InstallDriftHook(t.Context(), dir, "magus job run check-drift")
	require.NoError(t, err)
	assert.Empty(t, again, "re-installing an unchanged drift hook reports no install")
}

// TestInstallDriftHookRewritesAnOlderSection pins that a drift section an older magus wrote,
// which named no hook, is rewritten in place on the next install rather than left as it is.
func TestInstallDriftHookRewritesAnOlderSection(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	prePush := filepath.Join(dir, ".git", "hooks", "pre-push")
	_, err := writeManagedSection(filepath.Dir(prePush), prePush, driftMarkers, "magus job run check-drift >/dev/null 2>&1 || true\n", hookFile, stamp.Judge{})
	require.NoError(t, err)

	installed, err := gitVCS{}.InstallDriftHook(t.Context(), dir, "magus job run check-drift")
	require.NoError(t, err)
	assert.Equal(t, []string{"post-commit", "pre-push"}, installed)
	assertFile(t, prePush,
		"#!/bin/sh\n\n"+driftMarkers.section("magus job run check-drift pre-push \"$@\" >/dev/null 2>&1 || true\n"), 0o755)
}

// TestPrePushDriftHookHandsOverItsArgumentsAndStdin runs the installed pre-push script the way
// git does, with the remote and url as arguments and the pushed refs on stdin, and pins that
// the command receives all three untouched.
func TestPrePushDriftHookHandsOverItsArgumentsAndStdin(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	got := filepath.Join(t.TempDir(), "got")
	record := filepath.Join(t.TempDir(), "record")
	require.NoError(t, os.WriteFile(record, []byte(fmt.Sprintf(`#!/bin/sh
{ echo "$@"; cat; } >%s
`, got)), 0o755))
	_, err := gitVCS{}.InstallDriftHook(t.Context(), dir, record)
	require.NoError(t, err)

	refs := fmt.Sprintf("refs/heads/main %s refs/heads/main %s\n", strings.Repeat("a", 40), strings.Repeat("0", 40))
	cmd := exec.Command("sh", filepath.Join(dir, ".git", "hooks", "pre-push"), "origin", "git@example.com:o/r.git")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(refs)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)

	data, err := os.ReadFile(got)
	require.NoError(t, err)
	assert.Equal(t, "pre-push origin git@example.com:o/r.git\n"+refs, string(data))
}

// TestInstallDriftHookCoexistsWithRefreshHook pins that the two managed sections, and a
// hand-written body, share one hook file without overwriting each other. Today's hook
// sets do not overlap, so the shared file is staged by hand.
func TestInstallDriftHookCoexistsWithRefreshHook(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()

	_, err := gitVCS{}.InstallRefreshHook(t.Context(), dir, "magus job run sync-graph")
	require.NoError(t, err)
	_, err = gitVCS{}.InstallDriftHook(t.Context(), dir, "magus job run check-drift")
	require.NoError(t, err)

	postCommit := filepath.Join(dir, ".git", "hooks", "post-commit")
	drift := driftMarkers.section("magus job run check-drift post-commit >/dev/null 2>&1 || true\n")
	assertFile(t, postCommit, "#!/bin/sh\n\n"+drift, 0o755)

	refresh := refreshMarkers.section("magus job run sync-graph >/dev/null 2>&1 || true\n")
	_, err = writeManagedSection(filepath.Dir(postCommit), postCommit, refreshMarkers, "magus job run sync-graph >/dev/null 2>&1 || true\n", hookFile, stamp.Judge{})
	require.NoError(t, err)
	_, err = gitVCS{}.InstallDriftHook(t.Context(), dir, "magus job run check-drift")
	require.NoError(t, err)
	assertFile(t, postCommit, fmt.Sprintf(`#!/bin/sh

%s
%s`, drift, refresh), 0o755)
}

// Outside any repository there is nothing to hook, which the installer contract calls a
// quiet no-op rather than a failure.
func TestInstallGitHooksOutsideARepositoryInstallNothing(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	installed, err := gitVCS{}.InstallRefreshHook(t.Context(), dir, "magus job run sync-graph")
	require.NoError(t, err)
	assert.Equal(t, []string{}, installed)
	assert.NoDirExists(t, filepath.Join(dir, ".git"))

	err = gitVCS{}.InstallMergeDriver(t.Context(), dir, types.MergeDriverGlobs{Outputs: []string{"gen/**"}})
	require.EqualError(t, err, fmt.Sprintf("vcs: install merge driver: %s is not in a git repository", dir))
	assert.NoFileExists(t, filepath.Join(dir, ".gitattributes"))
}

// A cancelled install is an error, never the "not a repository, nothing to do" answer.
func TestInstallGitHooksReportsCancellation(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	installed, err := gitVCS{}.InstallDriftHook(ctx, dir, "magus job run check-drift")
	require.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, installed)
}

// Every worktree of a repository shares one lock, in the common dir, so no lock file
// appears in a worktree where it would show as untracked.
func TestGitRepoPathsOfLinkedWorktree(t *testing.T) {
	r := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"})
	dir := r.Root()
	linked := r.AddWorktree("linked").Root()

	paths, ok, err := resolveGitRepositoryPaths(t.Context(), linked)
	require.NoError(t, err)
	require.True(t, ok)
	common, err := filepath.EvalSymlinks(paths.commonDir)
	require.NoError(t, err)
	want, err := filepath.EvalSymlinks(filepath.Join(dir, ".git"))
	require.NoError(t, err)
	assert.Equal(t, want, common)

	_, err = gitVCS{}.InstallDriftHook(t.Context(), linked, "magus job run check-drift")
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(want, managedLockName))
	assert.NoFileExists(t, filepath.Join(linked, managedLockName))
}

// TestGitVCSChecksoutsFindsTheRootBehindABareRepoRedirect covers a bare-repo-backed
// primary: root/.git is a FILE redirecting to root/.bare rather than a directory named
// ".git", so matching the common dir's basename against ".git" never recognized it, and
// it carries no worktrees/ admin entry of its own either since `worktree add` was never
// run against it. From a sibling worktree, Checkouts must still find it.
func TestGitVCSChecksoutsFindsTheRootBehindABareRepoRedirect(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	bare := filepath.Join(root, ".bare")
	cmd := exec.Command("git", "init", "-q", "--bare", bare)
	cmd.Env = gitEnv()
	require.NoError(t, cmd.Run())
	// core.bare stays true from init; flip it so git accepts root, reached through the
	// plain .git redirect below, as this repo's work tree instead of refusing every
	// command with "this operation must be run in a work tree".
	gitRun(t, bare, "config", "core.bare", "false")
	require.NoError(t, os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: ./.bare\n"), 0o644))

	run := func(args ...string) { gitRun(t, root, args...) }
	run("config", "maintenance.auto", "false")
	run("commit", "-q", "--allow-empty", "-m", "init")
	run("branch", "-q", "-M", "main")

	linked := filepath.Join(t.TempDir(), "linked")
	run("worktree", "add", "-q", "-b", "feature", linked)

	_, others, err := Checkouts(linked)
	require.NoError(t, err)
	realRoot, err := filepath.EvalSymlinks(root)
	require.NoError(t, err)
	assert.Equal(t, []string{realRoot}, others)
}

// TestCommitPushed covers the three answers CommitPushed can give: not pushed (ahead of
// upstream), pushed (upstream contains it), and unknown (no upstream configured at all).
func TestCommitPushed(t *testing.T) {
	remote := t.TempDir()
	gitRun(t, remote, "init", "-q", "--bare")

	dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	gitRun(t, dir, "remote", "add", "origin", remote)
	gitRun(t, dir, "push", "-q", "-u", "origin", "HEAD")

	pushedSHA := gitRun2(t, dir, "rev-parse", "HEAD")

	gitRun(t, dir, "commit", "-q", "--allow-empty", "-m", "second")
	unpushedSHA := gitRun2(t, dir, "rev-parse", "HEAD")

	pushed, ok, err := gitVCS{}.CommitPushed(t.Context(), dir, pushedSHA)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.True(t, pushed, "the pushed commit must report pushed")

	pushed, ok, err = gitVCS{}.CommitPushed(t.Context(), dir, unpushedSHA)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.False(t, pushed, "the local-only commit must report not pushed")

	noUpstream := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	sha := gitRun2(t, noUpstream, "rev-parse", "HEAD")
	_, ok, err = gitVCS{}.CommitPushed(t.Context(), noUpstream, sha)
	require.NoError(t, err)
	assert.False(t, ok, "no upstream configured means unknown, not a guess")
}

// TestCommitPushedRefusesToAnswerFromAnAbsentHistory pins the shallow-clone case, where
// merge-base exits 128 rather than 1: the history that would decide is not in the object
// store. Reading that as merge-base's "not an ancestor" answer is what makes the drift
// notice offer --amend on a commit the remote already carries.
func TestCommitPushedRefusesToAnswerFromAnAbsentHistory(t *testing.T) {
	remote := t.TempDir()
	gitRun(t, remote, "init", "-q", "--bare", "-b", "main")

	origin := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	firstSHA := gitRun2(t, origin, "rev-parse", "HEAD")
	gitRun(t, origin, "commit", "-q", "--allow-empty", "-m", "second")
	gitRun(t, origin, "remote", "add", "origin", remote)
	gitRun(t, origin, "push", "-q", "-u", "origin", "HEAD")

	shallow := t.TempDir()
	gitRun(t, shallow, "clone", "-q", "--depth", "1", "file://"+remote, ".")

	pushed, ok, err := gitVCS{}.CommitPushed(t.Context(), shallow, firstSHA)
	require.Error(t, err, "a history that cannot decide must surface as an error, never as an answer")
	assert.False(t, ok)
	assert.False(t, pushed)
}

// gitRun2 is gitRun for the one case that needs the command's stdout back.
func gitRun2(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = gitEnv()
	out, err := cmd.Output()
	require.NoError(t, err, "git %s", strings.Join(args, " "))
	return strings.TrimSpace(string(out))
}

// TestDriftHookBodyNeverBlocksAndNeedsNoServer runs the installed hook scripts directly,
// with a command that cannot possibly succeed and no server anywhere nearby, and pins
// that both still exit 0. This is the whole safety contract types.DriftHookInstaller
// promises: whatever the command does, the hook itself never fails a commit or a push.
func TestDriftHookBodyNeverBlocksAndNeedsNoServer(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()

	_, err := gitVCS{}.InstallDriftHook(t.Context(), dir, "definitely-not-a-real-command-xyz")
	require.NoError(t, err)

	for _, name := range gitDriftHooks {
		hookPath := filepath.Join(dir, ".git", "hooks", name)
		cmd := exec.Command("sh", hookPath)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s must exit 0 even when its command fails: %s", name, out)
	}
}

// TestParseChangesByCommit verifies the NUL-delimited `git log -M --name-status` parse:
// a NUL line opens a commit (hash, author, date); following non-empty lines are one
// status-prefixed entry each.
func TestParseChangesByCommit(t *testing.T) {
	out := "\x00abc123\x00Ada\x002026-06-20T10:00:00Z\n\nM\tapi/main.go\nA\tapi/util.go\n" +
		"\x00def456\x00Babbage\x002026-06-19T09:00:00Z\n\nD\tweb/app.ts\n"

	got := parseChangesByCommit(out)
	require.Len(t, got, 2)

	assert.Equal(t, types.CommitChange{
		ID:     "abc123",
		Author: "Ada",
		Date:   time.Date(2026, 6, 20, 10, 0, 0, 0, time.UTC),
		Files: []job.FileChange{
			{Path: "api/main.go", Status: job.ChangeModified},
			{Path: "api/util.go", Status: job.ChangeAdded},
		},
	}, got[0])

	assert.Equal(t, types.CommitChange{
		ID:     "def456",
		Author: "Babbage",
		Date:   time.Date(2026, 6, 19, 9, 0, 0, 0, time.UTC),
		Files:  []job.FileChange{{Path: "web/app.ts", Status: job.ChangeDeleted}},
	}, got[1])
}

// TestParseChangesByCommitRename is the case -M exists for: a rename arrives as ONE entry
// carrying both names, so churn can follow the file instead of splitting across the two paths.
// A copy is deliberately NOT lineage (both files survive it, so crediting the new path with the
// old one's history would attribute edits it never received); it is recorded as a plain add.
func TestParseChangesByCommitRename(t *testing.T) {
	out := "\x00abc123\x00Ada\x002026-06-20T10:00:00Z\n\n" +
		"R096\tinternal/old.go\tinternal/new.go\n" +
		"C075\tinternal/new.go\tinternal/copy.go\n"

	got := parseChangesByCommit(out)
	require.Len(t, got, 1)
	require.Len(t, got[0].Files, 2)

	assert.Equal(t, job.FileChange{
		Path: "internal/new.go", PrevPath: "internal/old.go", Status: job.ChangeRenamed,
	}, got[0].Files[0], "a rename carries both names")
	assert.Equal(t, job.FileChange{
		Path: "internal/copy.go", Status: job.ChangeAdded,
	}, got[0].Files[1], "a copy is an add, with no lineage back to its source")
}

// TestParseChangesByCommitMalformed pins that an unreadable entry is SKIPPED rather
// than guessed at: a rename line missing its second path has no usable destination,
// and inventing one would attribute churn to a file that does not exist.
func TestParseChangesByCommitMalformed(t *testing.T) {
	out := "\x00abc123\x00Ada\x002026-06-20T10:00:00Z\n\nR100\tonly/one/path.go\nM\tgood.go\n"

	got := parseChangesByCommit(out)
	require.Len(t, got, 1)
	assert.Equal(t, []job.FileChange{{Path: "good.go", Status: job.ChangeModified}}, got[0].Files)
}

// A "?" is the letter a non-git driver emits for a status IT could not translate (see
// jjChurnTemplate). Skipping it is the whole point: recorded as an edit (which the default
// branch would have done), the driver's uncertainty reads back as a fact about the file, and
// churn attributes work to a path that may not have changed at all.
func TestParseChangesByCommitSkipsAnUntranslatedStatus(t *testing.T) {
	out := "\x00abc123\x00Ada\x002026-06-20T10:00:00Z\n\n?\tmystery.go\t mystery.go\nM\tgood.go\n"

	got := parseChangesByCommit(out)
	require.Len(t, got, 1)
	assert.Equal(t, []job.FileChange{{Path: "good.go", Status: job.ChangeModified}}, got[0].Files)
}

// TestParseChangesByCommitEmpty covers a commit that touched no files and a bad date.
func TestParseChangesByCommitEmpty(t *testing.T) {
	got := parseChangesByCommit("\x00abc123\x00Ada\x00not-a-date\n\n")
	require.Len(t, got, 1)
	assert.Equal(t, "abc123", got[0].ID)
	assert.True(t, got[0].Date.IsZero(), "unparsable date is zero, not an error")
	assert.Empty(t, got[0].Files)
}

// gitDivergedOrigin builds an origin repository with `trunk` commits of shared history, a
// branch "feat" cut from its tip carrying one commit of its own, and three further commits
// on "main" past the branch point. It returns the repository path and the number of
// commits reachable from main, which the fixture knows exactly because it made them.
//
// Returning the count matters more than it looks. A caller that wants "the full history"
// would otherwise shell out to `git rev-list --count HEAD`, walking every object in the
// repository to re-measure a number this function already determined, and that walk is
// the most object-hungry thing in these tests. It failed once in CI with
//
//	error: Could not read <sha>
//	fatal: Failed to traverse parents of commit <sha>
//
// which is the signature of a loose object file that was written and then could not be
// read back (reproduced exactly by deleting one file from .git/objects). Nothing in the
// test touches the origin between building it and counting it, the shallow clone provably
// leaves the origin's .git unchanged, and a redirected GIT_OBJECT_DIRECTORY reports
// different errors. The surviving explanation is the runner losing a write under load, on the
// shard this repo has already measured at 7.5GB+6.1GB on a 16GB box. No assertion can make
// that correct; not depending on those objects is the available fix.
//
// The trunk is what makes a bounded clone measurable. With a short shared history, any
// fetch deep enough to reach the branch point also reaches the root, so the repository
// stops being shallow and a test cannot tell a bounded recovery from `git fetch
// --unshallow`. Keep `trunk` well above the ladder's first rung.
func gitDivergedOrigin(t *testing.T, trunk int) (string, int) {
	t.Helper()
	origin := testkit.NewRepository(t, map[string]string{"magus.yaml": "version: 1\n"})
	commit := func(name string) { origin.Commit(name, map[string]string{name: name}) }
	for i := range trunk {
		commit(fmt.Sprintf("trunk-%d.txt", i))
	}

	origin.Git("checkout", "-q", "-b", "feat")
	commit("app.txt")

	// main moves on past the branch point, so the merge base is neither branch's tip and
	// the diff has post-branch-point commits it must exclude.
	origin.Git("checkout", "-q", "main")
	const pastBranchPoint = 3
	for i := range pastBranchPoint {
		commit(fmt.Sprintf("main-%d.txt", i))
	}
	// The fixture's own commit, the trunk, then the three above. "feat" is not on main.
	return origin.Root(), 1 + trunk + pastBranchPoint
}

// gitCloneShallow clones branch "feat" from origin at depth, single-branch: the shape a CI
// checkout with a bounded fetch-depth produces. The result holds neither origin/main nor
// the commit the two branches share, so `git merge-base origin/main HEAD` fails outright.
// depth 0 clones the full history instead, still single-branch.
func gitCloneShallow(t *testing.T, origin string, depth int) string {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "checkout")
	// Set at birth, since a clone inherits no config: the deepen fetches the tests trigger
	// would otherwise each leave a detached maintenance run behind in the checkout.
	args := []string{"clone", "--quiet", "--single-branch", "--branch", "feat"}
	for _, kv := range gitFixtureConfig {
		args = append(args, "--config", kv)
	}
	if depth > 0 {
		args = append(args, fmt.Sprintf("--depth=%d", depth))
	}
	cmd := exec.Command("git", append(args, "file://"+origin, clone)...)
	cmd.Env = gitEnv()
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "clone: %s", out)

	wantShallow := strconv.FormatBool(depth > 0)
	require.Equal(t, wantShallow, gitTestOutput(t, clone, "rev-parse", "--is-shallow-repository"),
		"the clone must start in the state the test is about, or it proves nothing")
	return clone
}

// gitTestOutput returns the trimmed stdout of one git command in dir.
func gitTestOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = gitEnv()
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		require.NoError(t, err, "git %s: %s", strings.Join(args, " "), exit.Stderr)
	}
	require.NoError(t, err, "git %s", strings.Join(args, " "))
	return strings.TrimSpace(string(out))
}

// gitCommitCount is how much history the checkout actually holds, the quantity every
// depth assertion below is about.
func gitCommitCount(t *testing.T, dir string) int {
	t.Helper()
	n, err := strconv.Atoi(gitTestOutput(t, dir, "rev-list", "--count", "HEAD"))
	require.NoError(t, err)
	return n
}

// TestDiffRecoversMergeBaseInShallowClone is the regression for the silent full build:
// before Diff recovered, a shallow CI checkout made `git merge-base` fail, which affected
// reports as MGS1010 and answers by selecting every project. The changed files must come
// back from a clone that never had the merge base to begin with; the recovery must stay
// bounded rather than quietly turning into `git fetch --unshallow`.
func TestDiffRecoversMergeBaseInShallowClone(t *testing.T) {
	origin, full := gitDivergedOrigin(t, 40)
	clone := gitCloneShallow(t, origin, 1)

	// An uncommitted edit too, so the recovered merge base is exercised against the work
	// tree the same way a real `magus affected` run sees it.
	require.NoError(t, os.WriteFile(filepath.Join(clone, "dirty.txt"), []byte("uncommitted\n"), 0o644))

	files, err := gitVCS{}.ChangedFiles(t.Context(), clone, "origin/main")
	require.NoError(t, err)
	assert.Contains(t, files, "app.txt", "the branch's committed change")
	assert.Contains(t, files, "dirty.txt", "an untracked working-tree file")
	assert.NotContains(t, files, "main-0.txt", "commits that landed on main after the branch point stay out")

	// Bounded, not unshallowed: the ladder stops as soon as the ancestor is reachable. If
	// this ever holds the whole history, the recovery has degenerated into `git fetch
	// --unshallow` and is charging exactly the cost it exists to avoid.
	assert.Equal(t, "true", gitTestOutput(t, clone, "rev-parse", "--is-shallow-repository"),
		"recovery must leave the clone shallow")
	assert.Less(t, gitCommitCount(t, clone), full,
		"recovery must fetch less than the full history")
}

// TestRecoverMergeBaseNeverShortens is the regression for a data-destructive bug: `git
// fetch --depth=N` is absolute in BOTH directions, so a ladder built on --depth truncated
// any checkout deeper than its first rung, and a later rung failing left the repository
// holding less history than it was cloned with.
func TestRecoverMergeBaseNeverShortens(t *testing.T) {
	origin, _ := gitDivergedOrigin(t, 40)
	const depth = 36 // deeper than the ladder's first rung (32), shallower than the divergence
	clone := gitCloneShallow(t, origin, depth)
	before := gitCommitCount(t, clone)
	require.Greater(t, before, 32, "the clone must start deeper than the first rung")

	gitVCS{}.recoverMergeBase(t.Context(), clone, "origin/main")

	assert.GreaterOrEqual(t, gitCommitCount(t, clone), before,
		"recovery must only ever add history, never truncate what the checkout arrived with")
}

// TestRecoverMergeBaseSkipsFullClone locks in the guard. The clone here has a working
// origin remote and a reachable base branch, so the fetch WOULD succeed and WOULD return a
// merge base: the empty result is the guard refusing, and deleting the guard fails this
// test. A full clone that cannot find a merge base has a bad ref, not missing history, and
// no read-only query should fetch into it.
func TestRecoverMergeBaseSkipsFullClone(t *testing.T) {
	origin, _ := gitDivergedOrigin(t, 3)
	clone := gitCloneShallow(t, origin, 0)
	require.Empty(t, gitTestOutput(t, clone, "for-each-ref", "--format=%(refname)", "refs/remotes/origin/main"),
		"single-branch clone must lack the base ref, so merge-base fails for a reason recovery could fix")

	assert.Empty(t, gitVCS{}.recoverMergeBase(t.Context(), clone, "origin/main"))
	assert.Empty(t, gitTestOutput(t, clone, "for-each-ref", "--format=%(refname)", "refs/remotes/origin/main"),
		"the guard must return before any ref is fetched")
}

// TestRecoverMergeBaseUnusableBase covers the two bases with nothing to fetch from: one with
// no remote segment at all, and one naming a remote this repository does not have. Neither may
// be guessed at, because the segment reaches `git fetch` as a repository argument: a URL sink.
func TestRecoverMergeBaseUnusableBase(t *testing.T) {
	shortOrigin, _ := gitDivergedOrigin(t, 3)
	clone := gitCloneShallow(t, shortOrigin, 1)
	assert.Empty(t, gitVCS{}.recoverMergeBase(t.Context(), clone, "deadbeef"))
	assert.Empty(t, gitVCS{}.recoverMergeBase(t.Context(), clone, "refs/remotes/origin/main"))
}

// TestTrackedFiles covers the primitive MGS1019 rests on: telling a committed file from a
// build product. Neither Dirty nor DirtyFiles can answer it, because an ignored file and a
// clean tracked file both report nothing dirty.
func TestTrackedFiles(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{
		"tracked.html": "<small>built</small>\n",
		".gitignore":   "gen/\n",
	}).Root()
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "gen"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "gen", "page.html"), []byte("x"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "untracked.html"), []byte("x"), 0o644))

	got, err := gitVCS{}.TrackedFiles(context.Background(), repo,
		[]string{"tracked.html", "gen/page.html", "untracked.html", "absent.html"})
	require.NoError(t, err)
	assert.Equal(t, []string{"tracked.html"}, got,
		"only the committed path; ignored, untracked, and missing are all absent")

	t.Run("no paths asks nothing", func(t *testing.T) {
		got, err := gitVCS{}.TrackedFiles(context.Background(), repo, nil)
		require.NoError(t, err)
		assert.Empty(t, got, "an empty request must not list the whole repository")
	})

	t.Run("batches beyond the argv cap", func(t *testing.T) {
		paths := make([]string, 0, gitTrackedBatch*2+5)
		for i := range cap(paths) {
			paths = append(paths, fmt.Sprintf("filler-%d.txt", i))
		}
		paths = append(paths, "tracked.html")
		got, err := gitVCS{}.TrackedFiles(context.Background(), repo, paths)
		require.NoError(t, err)
		assert.Equal(t, []string{"tracked.html"}, got, "a path in the last batch is still found")
	})
}

// TestGitEnvironStripsRedirectsAndKeepsTransport pins the split gitEnviron is built on: the
// GIT_* prefix covers two unrelated categories, and only the repository-selecting one is
// removed. The "keeps" half is the load-bearing one: a blanket prefix strip would pass a
// test that only checked the "strips" half, then break fetch authentication in the field.
func TestGitEnvironStripsRedirectsAndKeepsTransport(t *testing.T) {
	strip := map[string]string{
		"GIT_DIR":        "/elsewhere/.git",
		"GIT_WORK_TREE":  "/elsewhere",
		"GIT_INDEX_FILE": "/elsewhere/.git/index",
		"GIT_NAMESPACE":  "refs/namespaces/x",
	}
	keep := map[string]string{
		"GIT_SSH_COMMAND":     "ssh -i /key",
		"GIT_ASKPASS":         "/usr/bin/askpass",
		"GIT_TERMINAL_PROMPT": "0",
		"GIT_AUTHOR_NAME":     "t",
		"GIT_TRACE":           "1",
	}
	for name, value := range strip {
		t.Setenv(name, value)
	}
	for name, value := range keep {
		t.Setenv(name, value)
	}

	got := map[string]string{}
	for _, kv := range gitEnviron() {
		name, value, _ := strings.Cut(kv, "=")
		got[name] = value
	}

	for name := range strip {
		assert.NotContains(t, got, name, "%s selects a repository and must be removed", name)
	}
	for name, value := range keep {
		assert.Equal(t, value, got[name], "%s governs how git works, not where, and must survive", name)
	}
}

// mergeRepository builds a repo whose branch `other` and HEAD both changed the same file, so a
// merge of `other` conflicts. Returns the repo dir.
func mergeRepository(t *testing.T) string {
	t.Helper()
	r := testkit.NewRepository(t, map[string]string{"gen.txt": "base\n"})
	r.Git("checkout", "-b", "other")
	r.Commit("theirs", map[string]string{"gen.txt": "theirs\n"})
	r.Git("checkout", "main")
	r.Commit("ours", map[string]string{"gen.txt": "ours\n"})
	return r.Root()
}

// TestStartMergeReportsConflictsRatherThanFailing pins the contract vcs resolve --against
// depends on: a merge that CONFLICTS has still started, and the conflicts are the payload.
// Treating git's non-zero exit as failure would refuse exactly the case this exists for.
func TestStartMergeReportsConflictsRatherThanFailing(t *testing.T) {
	dir := mergeRepository(t)
	ctx := context.Background()

	require.NoError(t, gitVCS{}.StartMerge(ctx, dir, "other", types.Person{}),
		"a conflicting merge has begun; the conflicts are the result, not an error")

	conflicts, err := gitVCS{}.Conflicts(ctx, dir)
	require.NoError(t, err)
	require.Len(t, conflicts, 1)
	assert.Equal(t, "gen.txt", conflicts[0].Path)

	// AbortMerge restores the pre-merge tree, which is what makes --dry-run honest.
	require.NoError(t, gitVCS{}.AbortMerge(ctx, dir))
	after, err := gitVCS{}.Conflicts(ctx, dir)
	require.NoError(t, err)
	assert.Empty(t, after, "aborting leaves nothing in progress")
	body, err := os.ReadFile(filepath.Join(dir, "gen.txt"))
	require.NoError(t, err)
	assert.Equal(t, "ours\n", string(body), "the pre-merge content is back")
}

// TestStartMergeRejectsFlagLikeRef guards argument injection: `git merge` has no `--`
// separator for its ref, so a ref beginning with "-" would be read as a flag.
func TestStartMergeRejectsFlagLikeRef(t *testing.T) {
	err := gitVCS{}.StartMerge(context.Background(), t.TempDir(), "--exec=touch pwned", types.Person{})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "looks like a flag")
}

// TestStartMergeFailsOnUnknownRef proves a merge that never began IS an error, so
// --against cannot silently proceed to "no conflicts" on a typo'd ref.
func TestStartMergeFailsOnUnknownRef(t *testing.T) {
	err := gitVCS{}.StartMerge(context.Background(), mergeRepository(t), "no-such-branch", types.Person{})

	require.Error(t, err)
}

// TestGitStatusPaths pins the porcelain parse, which lives beside the driver that produces
// those lines. It is a unit table rather than a live-git test because the shapes it covers
// (a rename, a C-quoted name, both status columns) are awkward to provoke on demand and easy
// to state exactly.
func TestGitStatusPaths(t *testing.T) {
	for name, tc := range map[string]struct {
		lines []string
		want  []string
	}{
		"modified":     {[]string{" M cmd/magus/agent.go"}, []string{"cmd/magus/agent.go"}},
		"staged add":   {[]string{"A  docs/new.md"}, []string{"docs/new.md"}},
		"untracked":    {[]string{"?? scratch.txt"}, []string{"scratch.txt"}},
		"both columns": {[]string{"MM internal/agent/catalog.go"}, []string{"internal/agent/catalog.go"}},
		"several":      {[]string{" M a.go", "?? b.go"}, []string{"a.go", "b.go"}},
		"clean tree":   {nil, []string{}},

		// A rename must name the NEW path; the old one no longer exists on disk.
		"rename keeps the new name": {[]string{"R  old/path.go -> new/path.go"}, []string{"new/path.go"}},

		// core.quotePath=false stops the escaping of non-ASCII bytes and nothing else: a
		// name carrying a double quote still arrives quoted and escaped.
		"quoted name is unquoted":  {[]string{` M "we\"ird.txt"`}, []string{`we"ird.txt`}},
		"quoted name with a space": {[]string{` M "docs/a file.md"`}, []string{"docs/a file.md"}},

		// strconv.Unquote also accepts Go raw-string and rune literals, so the unquoting is
		// gated on git's own form: a file literally named `x` must keep its backquotes.
		"backquoted name is left alone": {[]string{" M `x`"}, []string{"`x`"}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, gitStatusPaths(tc.lines))
		})
	}
}

// TestTagsResolvesAnnotatedTagsToTheirCommit pins the %(*objectname) deref.
//
// An ANNOTATED tag's %(objectname) is the tag OBJECT's id, not the commit it points at,
// while a lightweight tag's is the commit. types.VCSTag.ID promises "the revision
// identifier the tag resolves to", so recording objectname made every annotated tag (the kind
// `git tag -a` and most release tooling creates) report an id matching no commit. A caller
// asking "is this release tagged at HEAD?" got no match for exactly the tags a release
// process creates.
func TestTagsResolvesAnnotatedTagsToTheirCommit(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"a.txt": "one\n"}).Root()
	gitRun(t, repo, "tag", "-a", "v1.0.0", "-m", "annotated")
	gitRun(t, repo, "tag", "v1.0.1")

	head, err := gitOutput(t.Context(), repo, gitOpts{}, "rev-parse", "HEAD")
	require.NoError(t, err)

	tags, err := gitVCS{}.Tags(t.Context(), repo, "")
	require.NoError(t, err, "Tags")
	require.Len(t, tags, 2)
	for _, tag := range tags {
		assert.Equal(t, head, tag.ID,
			"%s resolves to %s, not the commit it marks", tag.Name, tag.ID)
	}
}

// TestTagsNamesATagSharedWithABranch pins %(refname:lstrip=2) over %(refname:short), which
// abbreviates refs/tags/v1.0.0 to "tags/v1.0.0" when a branch shares the name and so hides
// the tag from every caller asking whether HEAD carries a release.
func TestTagsNamesATagSharedWithABranch(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"a.txt": "one\n"}).Root()
	gitRun(t, repo, "tag", "v1.0.0")
	gitRun(t, repo, "branch", "v1.0.0")

	tags, err := gitVCS{}.Tags(t.Context(), repo, "v*")
	require.NoError(t, err, "Tags")
	require.Len(t, tags, 1)
	assert.Equal(t, "v1.0.0", tags[0].Name)
	assert.Empty(t, tags[0].Prefix, "a root tag carries no module prefix")
}

// TestTagsSeesLooseAndPackedRefs covers both ref storages in one repository, since a release
// cut today is a loose file while the repository's history is packed, and pins that a
// wildcard still stops at "/".
func TestTagsSeesLooseAndPackedRefs(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"a.txt": "one\n"}).Root()
	gitRun(t, repo, "tag", "v1.0.0")
	gitRun(t, repo, "tag", "libs/diagnostics/v0.1.0")
	gitRun(t, repo, "pack-refs", "--all")
	gitRun(t, repo, "tag", "v1.1.0")

	all, err := gitVCS{}.Tags(t.Context(), repo, "")
	require.NoError(t, err, "Tags")
	names := make([]string, 0, len(all))
	for _, tag := range all {
		names = append(names, tag.Name)
	}
	assert.ElementsMatch(t, []string{"v1.0.0", "libs/diagnostics/v0.1.0", "v1.1.0"}, names)

	roots, err := gitVCS{}.Tags(t.Context(), repo, "v*")
	require.NoError(t, err, "Tags")
	rootNames := make([]string, 0, len(roots))
	for _, tag := range roots {
		rootNames = append(rootNames, tag.Name)
	}
	assert.ElementsMatch(t, []string{"v1.0.0", "v1.1.0"}, rootNames,
		"a wildcard stops at / so the namespaced tag stays out")
}

// TestChangedFilesKeepsNonASCIIPathsRaw pins core.quotePath=false on BOTH of ChangedFiles'
// probes. git otherwise renders a path outside ASCII as a C-quoted, backslash-escaped
// literal ("uni/caf\303\251.md"), and project.normalizeFiles only trims and slash-converts,
// so the quoted string matches no source glob and the project owning that file is silently
// never rebuilt. No diagnostic, no error; `magus affected` just under-builds forever.
//
// Both probes are covered: the tracked path goes through `git diff`, the untracked one
// through `git ls-files --others`, and the flag has to be on each of them.
func TestChangedFilesKeepsNonASCIIPathsRaw(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"a.txt": "one\n", "uni/café.md": "x\n"}).Root()
	base, err := gitOutput(t.Context(), repo, gitOpts{}, "rev-parse", "HEAD")
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(filepath.Join(repo, "uni", "café.md"), []byte("changed\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "uni", "naïve.md"), []byte("new\n"), 0o644))
	gitRun(t, repo, "commit", "-q", "-am", "edit the tracked one")

	got, err := gitVCS{}.ChangedFiles(t.Context(), repo, base)
	require.NoError(t, err, "ChangedFiles")
	assert.Contains(t, got, "uni/café.md", "tracked non-ASCII path came back quoted: %q", got)
	assert.Contains(t, got, "uni/naïve.md", "untracked non-ASCII path came back quoted: %q", got)
}

// The switch is per-backend and the wrong one is silently useless, so each is pinned here
// rather than left to the parity suite alone: that suite skips a backend whose binary is
// absent, which is most CI machines for three of these four.
//
// git is the odd one out on purpose: it has no global --color flag (only a per-subcommand
// one, which not every subcommand takes), so gitExec's pins carry the config override, which
// covers diff, log and status alike. The other three accept --color=never before the
// subcommand.
func TestUncoloredUsesEachBackendsOwnSwitch(t *testing.T) {
	git := gitExec(t.Context(), "", gitOpts{}, "diff", "-U1", "HEAD").Args
	assert.Equal(t, []string{"-c", "color.ui=false"}, git[1:3])
	assert.Equal(t, []string{"diff", "-U1", "HEAD"}, git[len(git)-3:])
	// The switch must PRECEDE the subcommand: all four treat it as a global option, and one
	// placed after the subcommand is either rejected or silently scoped to it.
	for _, name := range []string{"hg", "sl", "jj"} {
		assert.Equal(t, []string{name, "--color=never", "-R", "/repo", "log"},
			vcsExec(t.Context(), name, "-R", "/repo", "log").Args, name)
	}
}

// BranchChanges answers the question the console asks to warn a reader that a file in front of
// them is also being edited elsewhere. The remote-tracking refs are built by hand rather than by
// cloning: what matters is that the ref exists under refs/remotes, not how it got there.
func TestBranchChangesReportsOtherRemoteBranches(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"a.go": "package a\n", "b.go": "package b\n"}).Root()

	// Two colleagues' branches, each touching one file, recorded where a fetch would put them.
	gitRun(t, repo, "checkout", "-q", "-b", "theirs")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a // theirs\n"), 0o644))
	gitRun(t, repo, "commit", "-qam", "theirs")
	gitRun(t, repo, "update-ref", "refs/remotes/origin/theirs", "theirs")

	gitRun(t, repo, "checkout", "-q", "-b", "other", "main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "b.go"), []byte("package b // other\n"), 0o644))
	gitRun(t, repo, "commit", "-qam", "other")
	gitRun(t, repo, "update-ref", "refs/remotes/origin/other", "other")

	// The reader's own branch, which must NOT come back as competition with itself.
	gitRun(t, repo, "checkout", "-q", "-b", "mine", "main")
	gitRun(t, repo, "update-ref", "refs/remotes/origin/mine", "mine")

	got, err := gitVCS{}.BranchChanges(t.Context(), repo, "main", 10)
	require.NoError(t, err)

	byRef := map[string][]string{}
	for _, b := range got {
		byRef[b.Ref] = b.Paths
	}
	assert.Equal(t, []string{"a.go"}, byRef["theirs"])
	assert.Equal(t, []string{"b.go"}, byRef["other"])
	assert.NotContains(t, byRef, "mine", "the reader's own branch is not competition")
	// The remote prefix is stripped: a reader names the branch, not the ref.
	assert.NotContains(t, byRef, "origin/theirs")
}

// The cap belongs to the backend so git can apply it to the ref listing and no diff is ever run
// for a branch that was going to be discarded.
func TestBranchChangesHonorsTheLimit(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"a.go": "package a\n"}).Root()
	for _, name := range []string{"one", "two", "three"} {
		gitRun(t, repo, "checkout", "-q", "-b", name, "main")
		require.NoError(t, os.WriteFile(filepath.Join(repo, name+".go"), []byte(fmt.Sprintf("package %s\n", name)), 0o644))
		gitRun(t, repo, "add", "-A")
		gitRun(t, repo, "commit", "-qm", name)
		gitRun(t, repo, "update-ref", "refs/remotes/origin/"+name, name)
	}
	gitRun(t, repo, "checkout", "-q", "main")

	got, err := gitVCS{}.BranchChanges(t.Context(), repo, "main", 2)
	require.NoError(t, err)
	assert.Len(t, got, 2)

	none, err := gitVCS{}.BranchChanges(t.Context(), repo, "main", 0)
	require.NoError(t, err)
	assert.Empty(t, none, "a limit of zero asks for nothing and must fork nothing")
}

// The remote is not always called "origin". Trimming that literal prefix left an `upstream/feat/x`
// with its prefix intact, so it never matched the reader's own branch name and was reported as
// somebody else editing the exact files the reader had open: the worst possible false alarm from
// a feature whose whole job is warning about collisions.
func TestBranchChangesExcludesTheReadersBranchOnAnyRemote(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"a.go": "package a\n"}).Root()

	gitRun(t, repo, "checkout", "-q", "-b", "mine", "main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a // mine\n"), 0o644))
	gitRun(t, repo, "commit", "-qam", "mine")
	// The same branch on two remotes, which is what a fork checkout looks like.
	gitRun(t, repo, "update-ref", "refs/remotes/origin/mine", "mine")
	gitRun(t, repo, "update-ref", "refs/remotes/upstream/mine", "mine")

	got, err := gitVCS{}.BranchChanges(t.Context(), repo, "main", 10)
	require.NoError(t, err)
	for _, b := range got {
		assert.NotEqual(t, "mine", b.Ref, "the reader's own branch is not competition, on any remote")
	}
	assert.Empty(t, got)
}

// TestBranchChangesSeesLocalBranchesNobodyHasPushed is the case the remote-only scan went blind
// on, and it is the normal shape of agent fan-out: worktrees of one repository, on local branches
// with no remote-tracking copy. An empty answer here is indistinguishable from "nothing competes".
func TestBranchChangesSeesLocalBranchesNobodyHasPushed(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"a.go": "package a\n", "b.go": "package b\n"}).Root()

	// Never pushed, so no refs/remotes/ entry exists for either.
	gitRun(t, repo, "checkout", "-q", "-b", "agent-one")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a // one\n"), 0o644))
	gitRun(t, repo, "commit", "-qam", "one")

	gitRun(t, repo, "checkout", "-q", "-b", "agent-two", "main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "b.go"), []byte("package b // two\n"), 0o644))
	gitRun(t, repo, "commit", "-qam", "two")

	gitRun(t, repo, "checkout", "-q", "-b", "mine", "main")

	got, err := gitVCS{}.BranchChanges(t.Context(), repo, "main", 10)
	require.NoError(t, err)

	byRef := map[string]types.BranchChange{}
	for _, b := range got {
		byRef[b.Ref] = b
	}
	assert.Equal(t, []string{"a.go"}, byRef["agent-one"].Paths)
	assert.Equal(t, []string{"b.go"}, byRef["agent-two"].Paths)
	assert.True(t, byRef["agent-one"].Local, "a local branch is current, not as-of-last-fetch")
	assert.NotContains(t, byRef, "mine", "the reader's own branch is not competition")
}

// A branch and its remote-tracking copy are ONE line of work under two names. Reporting both would
// tell the reader two people are editing a file when one is, and the local side wins because it is
// the current answer where the tracking copy is only as new as the last fetch.
func TestBranchChangesReportsABranchAndItsTrackingCopyOnce(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"a.go": "package a\n"}).Root()

	gitRun(t, repo, "checkout", "-q", "-b", "theirs")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a // theirs\n"), 0o644))
	gitRun(t, repo, "commit", "-qam", "theirs")
	gitRun(t, repo, "update-ref", "refs/remotes/origin/theirs", "theirs")

	gitRun(t, repo, "checkout", "-q", "-b", "mine", "main")

	got, err := gitVCS{}.BranchChanges(t.Context(), repo, "main", 10)
	require.NoError(t, err)

	var theirs []types.BranchChange
	for _, b := range got {
		if b.Ref == "theirs" {
			theirs = append(theirs, b)
		}
	}
	require.Len(t, theirs, 1, "one line of work, reported once")
	assert.True(t, theirs[0].Local, "the local side wins: it is current, the tracking copy is not")
}

// gitCapture runs one git command in dir with extra environment and returns its trimmed
// stdout. It covers the two things gitRun cannot: reading a result back, and setting
// GIT_COMMITTER_DATE, which is the only way to mint a ref that is genuinely old.
func gitCapture(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(gitEnv(), env...)
	out, err := cmd.Output()
	require.NoErrorf(t, err, "git %s", strings.Join(args, " "))
	return strings.TrimSpace(string(out))
}

// What makes an object magus's is the MESSAGE Preserve wrote on it, not where it sits.
// refs/magus/preserved is a namespace, not a signature: anyone can update-ref into it, and
// this pruner runs unasked inside every Preserve.
func TestGitPrunePreservedSparesARefMagusDidNotWrite(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "one\n"}).Root()

	tree := gitCapture(t, dir, nil, "rev-parse", "HEAD^{tree}")
	foreign := gitCapture(t, dir, nil, "commit-tree", tree, "-p", "HEAD", "-m", "a snapshot someone else took")
	gitRun(t, dir, "update-ref", preservedRefPrefix+foreign, foreign)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644))
	handle, err := gitVCS{}.Preserve(t.Context(), dir)
	require.NoError(t, err)
	require.NotEmpty(t, handle)

	dropped, err := gitVCS{}.PrunePreserved(t.Context(), dir, time.Now().Add(time.Hour))
	require.NoError(t, err)

	assert.Equal(t, []string{handle}, dropped, "pruning reported something other than its own capture")
	refs := gitListPreserved(t, dir)
	assert.Contains(t, refs, foreign, "pruning deleted a ref magus did not write")
	assert.NotContains(t, refs, handle, "pruning reported a handle it did not delete")
}

func TestGitPreserveKeepsACaptureOfAnyAge(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "one\n"}).Root()
	tree := gitCapture(t, dir, nil, "rev-parse", "HEAD^{tree}")
	when := time.Now().Add(-90 * 24 * time.Hour).Format(time.RFC3339)
	old := gitCapture(t, dir, []string{"GIT_COMMITTER_DATE=" + when, "GIT_AUTHOR_DATE=" + when},
		"commit-tree", tree, "-p", "HEAD", "-m", preserveMessage)
	gitRun(t, dir, "update-ref", preservedRefPrefix+old, old)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644))
	_, err := gitVCS{}.Preserve(t.Context(), dir)
	require.NoError(t, err)

	assert.Contains(t, gitListPreserved(t, dir), old, "dropped a capture for its age alone")
}

// gitShimMovingARefOnce puts a `git` ahead of the real one on PATH that passes every
// command through and, the first time it sees a for-each-ref, moves ref to sha behind the
// caller's back. It is the only seam that opens the window between the listing
// PrunePreserved vets a ref on and the delete it issues afterwards.
func gitShimMovingARefOnce(t *testing.T, dir, ref, sha string) {
	t.Helper()
	real, err := exec.LookPath("git")
	require.NoError(t, err)
	shimDir := t.TempDir()
	marker := filepath.Join(shimDir, "moved")
	script := fmt.Sprintf(`#!/bin/sh
saw=
for a in "$@"; do
	if [ "$a" = for-each-ref ]; then saw=1; fi
done
%q "$@"
status=$?
if [ -n "$saw" ] && [ ! -e %q ]; then
	: > %q
	%q -C %q update-ref %q %q >/dev/null 2>&1
fi
exit $status
`, real, marker, marker, real, dir, ref, sha)
	require.NoError(t, os.WriteFile(filepath.Join(shimDir, "git"), []byte(script), 0o755))
	t.Setenv("PATH", fmt.Sprintf(`%s%s%s`, shimDir, string(os.PathListSeparator), os.Getenv("PATH")))
}

// The name, the date and the subject all describe the commit a ref pointed at when
// for-each-ref answered, while `update-ref -d <ref>` with no old value deletes whatever it
// points at when the delete lands. In between, a capture magus would never have chosen is
// deletable, and it is user work with no other copy.
func TestGitPrunePreservedRefusesARefThatMoved(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "one\n"}).Root()
	tree := gitCapture(t, dir, nil, "rev-parse", "HEAD^{tree}")

	when := time.Now().Add(-90 * 24 * time.Hour).Format(time.RFC3339)
	stale := gitCapture(t, dir, []string{"GIT_COMMITTER_DATE=" + when, "GIT_AUTHOR_DATE=" + when},
		"commit-tree", tree, "-p", "HEAD", "-m", preserveMessage)
	gitRun(t, dir, "update-ref", preservedRefPrefix+stale, stale)
	// Today's capture, which passes no check the pruner makes and must survive.
	fresh := gitCapture(t, dir, nil, "commit-tree", tree, "-p", "HEAD", "-m", preserveMessage)

	gitShimMovingARefOnce(t, dir, preservedRefPrefix+stale, fresh)
	_, err := gitVCS{}.PrunePreserved(t.Context(), dir, time.Now().Add(-time.Hour))

	require.Error(t, err, "deleted a ref that moved after it was vetted")
	assert.Equal(t, fresh, gitCapture(t, dir, nil, "rev-parse", preservedRefPrefix+stale),
		"the capture the ref moved to is gone")
}

// git creates the scratch index, so nothing in the working tree records that it existed
// and only Preserve's own removal bounds it.
func TestGitPreserveLeavesNoTempIndexBehind(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "one\n"}).Root()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644))
	handle, err := gitVCS{}.Preserve(t.Context(), dir)
	require.NoError(t, err)
	require.NotEmpty(t, handle)

	left, err := filepath.Glob(filepath.Join(tmp, "magus-preserve-index-*"))
	require.NoError(t, err)
	assert.Empty(t, left, "left the scratch index behind in the shared tmpdir")
}

// TestGitPreserveNeedsNoConfiguredIdentity reproduces the split that hid every preserve
// failure until CI: commit-tree refuses a name or email it guessed, so the whole feature
// worked on a developer box and could not run on a runner, where no gitconfig names
// anyone.
//
// user.useConfigOnly is what makes that reproducible anywhere. Emptying the config alone
// does not: git then guesses user@hostname and only REFUSES the guess where it cannot
// build a fully qualified one, so the same test passes on a laptop and fails on a runner,
// which is the split being fixed rather than a test of it.
func TestGitPreserveNeedsNoConfiguredIdentity(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "one\n"}).Root()
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	require.NoError(t, os.WriteFile(cfg, []byte("[user]\n\tuseConfigOnly = true\n"), 0o644))
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	// Unset, not blanked: git rejects an empty ident with a different error, which would
	// pass this test for a reason it is not about.
	for _, name := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		if was, ok := os.LookupEnv(name); ok {
			t.Cleanup(func() { _ = os.Setenv(name, was) })
			require.NoError(t, os.Unsetenv(name))
		}
	}

	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644))
	handle, err := gitVCS{}.Preserve(t.Context(), dir)
	require.NoError(t, err)
	require.NotEmpty(t, handle)
	assert.Equal(t, "two", gitCapture(t, dir, nil, "show", handle+":a.txt"),
		"the capture does not hold the uncommitted work")
}

// TestEnsureMergeDriverIdempotent drives EnsureMergeDriver end to end against a real repo,
// which is where the accumulation actually bit: every magus invocation runs it, so a section
// appended rather than replaced grew .gitattributes by a block per command.
//
// EnsureMergeDriver builds its own git commands and does NOT route them through gitEnv, so
// this pins the ambient git environment itself. GIT_DIR is the one that matters: git exports
// it inside every hook and every `rebase --exec`, so running the suite from a pre-commit hook
// sent `git config merge.magus.driver` into whatever repo was being committed to, the test
// passing all the while, because it never looked. Pointing the variables at the fixture makes
// the target explicit rather than merely unset, and the config assertion below is what proves
// the write landed here.
func TestEnsureMergeDriverIdempotent(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"magus.yaml": "version: 1\n"}).Root()
	t.Setenv("GIT_DIR", filepath.Join(repo, ".git"))
	t.Setenv("GIT_WORK_TREE", repo)
	outputGlobs := types.MergeDriverGlobs{Outputs: []string{"gen/**", "docs/gen/**"}}
	attrsPath := filepath.Join(repo, ".gitattributes")

	changed, err := gitVCS{}.EnsureMergeDriver(t.Context(), repo, outputGlobs)
	require.NoError(t, err)
	assert.True(t, changed, "first call installs the section")

	changed, err = gitVCS{}.EnsureMergeDriver(t.Context(), repo, outputGlobs)
	require.NoError(t, err)
	assert.False(t, changed, "second call has nothing to do")

	// Assert the CONTENT, not just that two reads agree: with changed==false a write is
	// impossible, so comparing the two reads can only ever restate the line above. An
	// EnsureMergeDriver that wrote an empty section would satisfy that and fail a user.
	assertFile(t, attrsPath, generatedMarkers.section(wantDiffDriverLines+
		"gen/** merge=magus linguist-generated\n"+
		"docs/gen/** merge=magus linguist-generated\n"), 0o644)

	// The registration is half of what EnsureMergeDriver promises, and reading it back from
	// the fixture is also what would catch the config escaping into another repository.
	assert.Contains(t, gitConfigValue(t, repo, "merge.magus.driver"), gitDriverArgs,
		"driver registered in the fixture repo")

	// Re-wiring is the other reason EnsureMergeDriver exists: a project that declares an
	// output later must be added, not left frozen at the shape the workspace had on the day
	// init ran. The steady state above cannot show that.
	changed, err = gitVCS{}.EnsureMergeDriver(t.Context(), repo, types.MergeDriverGlobs{Outputs: []string{"gen/**", "dist/**"}})
	require.NoError(t, err)
	assert.True(t, changed, "a changed glob set re-wires")
	assertFile(t, attrsPath, generatedMarkers.section(wantDiffDriverLines+
		"gen/** merge=magus linguist-generated\n"+
		"dist/** merge=magus linguist-generated\n"), 0o644)
	for _, f := range gitFuncnames {
		assert.Equal(t, f.pattern, gitConfigValue(t, repo, f.key()), "registered beside the merge driver")
	}
}

// The 09-26 incident: a ./magus built from an old branch rewrote the shared merge driver
// registration and skipped the settle hooks a newer magus had installed. Two builds of one
// repository, the older one's commit an ancestor of the newer's: the older is refused at
// every shared write and changes nothing. Its commit date is the LATER one, so the refusal
// comes from ancestry, not from the fallback.
func TestOlderMagusCannotDowngradeSharedState(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"magus.yaml": "version: 1\n"}).Root()
	oldCommit := gitRun2(t, repo, "rev-parse", "HEAD")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o644))
	gitRun(t, repo, "add", "a.txt")
	gitRun(t, repo, "commit", "-q", "-m", "the refresh hooks")
	newCommit := gitRun2(t, repo, "rev-parse", "HEAD")

	build := func(version, commit, date string) context.Context {
		return types.WithMagusBuild(t.Context(), types.MagusBuild{Version: version, Commit: commit, Date: date})
	}
	newer := build("v0.4.3-164-g"+newCommit[:9], newCommit, "2026-09-20T00:00:00Z")
	older := build("v0.4.3-120-g"+oldCommit[:9], oldCommit, "2026-09-25T00:00:00Z")
	globs := types.MergeDriverGlobs{Outputs: []string{"gen/**", "docs/gen/**"}}

	require.NoError(t, gitVCS{}.InstallMergeDriver(newer, repo, globs))
	_, err := gitVCS{}.InstallRefreshHook(newer, repo, "magus job run sync-graph")
	require.NoError(t, err)
	assert.Equal(t, stamp.Self(newer).String(), gitConfigValue(t, repo, gitWriterKey))

	attrs := filepath.Join(repo, ".gitattributes")
	preCommit := filepath.Join(repo, ".git", "hooks", "post-checkout")
	snapshot := func() []string {
		a, err := os.ReadFile(attrs)
		require.NoError(t, err)
		h, err := os.ReadFile(preCommit)
		require.NoError(t, err)
		return []string{string(a), string(h), gitConfigValue(t, repo, gitMergeDriverKey)}
	}
	before := snapshot()
	assert.Contains(t, before[0], "written by magus v0.4.3-164-g")
	assert.Contains(t, before[1], "written by magus v0.4.3-164-g")

	var down *stamp.DowngradeError
	_, err = gitVCS{}.InstallRefreshHook(older, repo, "magus job run sync-graph --again")
	require.ErrorAs(t, err, &down)
	assert.Equal(t, preCommit, down.File)
	err = gitVCS{}.InstallMergeDriver(older, repo, types.MergeDriverGlobs{Outputs: []string{"gen/**"}})
	require.ErrorAs(t, err, &down)
	assert.Equal(t, attrs, down.File)
	assert.Equal(t, before, snapshot(), "a refused writer changes nothing")

	// The registration alone, as a hand edit or another binary's path would leave it.
	gitRun(t, repo, "config", gitMergeDriverKey, "/elsewhere/magus"+gitDriverArgs)
	err = gitVCS{}.InstallMergeDriver(older, repo, globs)
	require.ErrorAs(t, err, &down)
	assert.Contains(t, down.File, filepath.Join(".git", "config"))
	assert.Equal(t, "/elsewhere/magus"+gitDriverArgs, gitConfigValue(t, repo, gitMergeDriverKey))

	require.NoError(t, gitVCS{}.InstallMergeDriver(newer, repo, globs), "the newer build repairs it")
	assert.Equal(t, before[2], gitConfigValue(t, repo, gitMergeDriverKey))
}

// An auto-resolve glob routes to the driver without linguist-generated, since the file is
// source a reviewer must see, and a slashless one is anchored at the root as magus.yaml's
// globs are. Installing the same globs again changes nothing.
func TestEnsureMergeDriverRoutesAutoResolveGlobs(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"magus.yaml": "version: 1\n"}).Root()
	globs := types.MergeDriverGlobs{Outputs: []string{"gen/**"}, AutoResolve: []string{"CHANGELOG.md", "docs/**/*.md"}}

	changed, err := gitVCS{}.EnsureMergeDriver(t.Context(), repo, globs)
	require.NoError(t, err)
	assert.True(t, changed)
	assertFile(t, filepath.Join(repo, ".gitattributes"), generatedMarkers.section(wantDiffDriverLines+
		"gen/** merge=magus linguist-generated\n"+
		"/CHANGELOG.md merge=magus\n"+
		"docs/**/*.md merge=magus\n"), 0o644)

	changed, err = gitVCS{}.EnsureMergeDriver(t.Context(), repo, globs)
	require.NoError(t, err)
	assert.False(t, changed, "installing twice is idempotent")

	changed, err = gitVCS{}.EnsureMergeDriver(t.Context(), repo, types.MergeDriverGlobs{AutoResolve: []string{"CHANGELOG.md"}})
	require.NoError(t, err)
	assert.True(t, changed, "auto-resolve globs alone are worth a registration")
}

// TestGitAttrsCarveOutsReturnAHandFileToTheDefaultMerge pins the carve-out block against
// git's own answer. The output lines carry only the positive patterns; each carved file
// follows as `!merge !linguist-generated`, which is UNSPECIFIED (git's text merge) where
// `-merge` would be unset (binary: take ours, conflict every time). A slashless pattern is
// anchored, since git matches one at every depth and magus's globs are rooted. An
// auto-resolve glob, written last, can still opt a carved file back in.
func TestGitAttrsCarveOutsReturnAHandFileToTheDefaultMerge(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"magus.yaml": "version: 1\n"}).Root()
	globs := types.MergeDriverGlobs{
		Outputs:     []string{"MAGUS.md", "gen/*.go"},
		Carved:      []string{"gen/runtime.go", "gen/opted.go"},
		AutoResolve: []string{"gen/opted.go"},
	}
	require.NoError(t, gitVCS{}.InstallMergeDriver(t.Context(), repo, globs))

	assertFile(t, filepath.Join(repo, ".gitattributes"), generatedMarkers.section(wantDiffDriverLines+
		"/MAGUS.md merge=magus linguist-generated\n"+
		"gen/*.go merge=magus linguist-generated\n"+
		"gen/runtime.go !merge !linguist-generated\n"+
		"gen/opted.go !merge !linguist-generated\n"+
		"gen/opted.go merge=magus\n"), 0o644)

	out, err := gitOutput(t.Context(), repo, gitOpts{}, "check-attr", "merge", "linguist-generated", "--",
		"gen/fs.go", "gen/runtime.go", "gen/opted.go", "MAGUS.md", "docs/MAGUS.md")
	require.NoError(t, err)
	assert.Equal(t, strings.Join([]string{
		"gen/fs.go: merge: magus",
		"gen/fs.go: linguist-generated: set",
		"gen/runtime.go: merge: unspecified",
		"gen/runtime.go: linguist-generated: unspecified",
		"gen/opted.go: merge: magus",
		"gen/opted.go: linguist-generated: unspecified",
		"MAGUS.md: merge: magus",
		"MAGUS.md: linguist-generated: set",
		"docs/MAGUS.md: merge: unspecified",
		"docs/MAGUS.md: linguist-generated: unspecified",
	}, "\n"), out)
}

// wantDiffDriverLines opens every managed section, spelled out rather than rendered from
// gitDiffDrivers so a dropped driver fails here.
const wantDiffDriverLines = "*.go diff=golang\n" +
	"*.py diff=python\n" +
	"*.rs diff=rust\n" +
	"*.md diff=markdown\n" +
	"*.ts diff=typescript\n" +
	"*.tsx diff=typescript\n" +
	"*.buzz diff=buzz\n" +
	"*.yaml diff=yaml\n" +
	"*.yml diff=yaml\n"

// A generated .go file matches both its output glob and `*.go`. git resolves each attribute
// by the last line that sets it, and the two lines set different ones, so the file keeps the
// merge driver and gains the diff driver. check-attr is git's own answer, so this holds
// whatever order the section writes them in.
func TestGitAttrsGeneratedGoKeepsMergeDriverAndGainsDiffDriver(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"magus.yaml": "version: 1\n"}).Root()
	require.NoError(t, gitVCS{}.InstallMergeDriver(t.Context(), repo, types.MergeDriverGlobs{Outputs: []string{"gen/*.go"}}))

	out, err := gitOutput(t.Context(), repo, gitOpts{}, "check-attr", "merge", "diff", "linguist-generated", "--",
		"gen/api.go", "src/main.go", "web/app.tsx", "spells/go.buzz")
	require.NoError(t, err)
	assert.Equal(t, strings.Join([]string{
		"gen/api.go: merge: magus",
		"gen/api.go: diff: golang",
		"gen/api.go: linguist-generated: set",
		"src/main.go: merge: unspecified",
		"src/main.go: diff: golang",
		"src/main.go: linguist-generated: unspecified",
		"web/app.tsx: merge: unspecified",
		"web/app.tsx: diff: typescript",
		"web/app.tsx: linguist-generated: unspecified",
		"spells/go.buzz: merge: unspecified",
		"spells/go.buzz: diff: buzz",
		"spells/go.buzz: linguist-generated: unspecified",
	}, "\n"), out)
}

// Each custom pattern is proven against real `git diff`: the text after the second @@ is the
// declaration git found above the change, which is what the footprint reads. -U0 starts the
// hunk at the changed line, so the header is the nearest declaration above it and not above
// some context line. git's default rule takes any line starting with a letter, so the
// render method and the `final another` case are the ones that fail unless the custom
// patterns are in force. The built-in drivers get one case each to prove the routing.
func TestDiffDriverHeadersNameTheDeclaration(t *testing.T) {
	files := map[string]string{
		"a.buzz": `import "std";

export fun alpha(x: int) > int {
    final a = 1;
    return x + a;
}

fun gamma() > int {
    return 2;
}

export extern fun delta() > int;
final afterExtern = 1;
final another = 2;

object Point {
    x: int = 0,

    fun norm() > int {
        return this.x;
    }
}

export enum<str> Color {
    red,
    green,
}

protocol Shape {
    fun area() > double;
}

test "adds numbers" {
    std\assert(1 + 1 == 2);
}
`,
		"a.ts": `import { x } from "y";

export async function fetchThing(id: string): Promise<void> {
  const a = 1;
  if (a > 0) {
    console.log(id);
  }
}

function plain() {
  return 1;
}

export class Widget {
  private n = 0;

  async render(target: Element): Promise<void> {
    for (const k of [1, 2]) {
      console.log(k, target);
    }
  }
}

export const handler = async (req: Request) => {
  return req.url;
};

export interface Shape {
  a: number;
}

export type Pair<T> = {
  left: T;
};
`,
		"b.tsx": `export default function App() {
  return <div>hi</div>;
}
`,
		"c.go": "package c\n\nfunc Alpha() int {\n\treturn 1\n}\n",
		"d.md": `# Title

## Usage

Run it.
`,
		"e.yaml": "jobs:\n  stale_after: 2h\n",
	}
	repo := testkit.NewRepository(t, files).Root()
	require.NoError(t, gitVCS{}.InstallMergeDriver(t.Context(), repo, types.MergeDriverGlobs{}))

	for _, tc := range []struct {
		file, line, want string
	}{
		{"a.buzz", "    return x + a;", "export fun alpha(x: int) > int {"},
		{"a.buzz", "    return 2;", "fun gamma() > int {"},
		{"a.buzz", "final afterExtern = 1;", "export extern fun delta() > int;"},
		{"a.buzz", "final another = 2;", "export extern fun delta() > int;"},
		{"a.buzz", "        return this.x;", "object Point {"},
		{"a.buzz", "    green,", "export enum<str> Color {"},
		{"a.buzz", "    fun area() > double;", "protocol Shape {"},
		{"a.buzz", `    std\assert(1 + 1 == 2);`, `test "adds numbers" {`},
		{"a.ts", "    console.log(id);", "export async function fetchThing(id: string): Promise<void> {"},
		{"a.ts", "  return 1;", "function plain() {"},
		{"a.ts", "      console.log(k, target);", "async render(target: Element): Promise<void> {"},
		{"a.ts", "  private n = 0;", "export class Widget {"},
		{"a.ts", "  return req.url;", "export const handler = async (req: Request) => {"},
		{"a.ts", "  a: number;", "export interface Shape {"},
		{"a.ts", "  left: T;", "export type Pair<T> = {"},
		{"b.tsx", "  return <div>hi</div>;", "export default function App() {"},
		{"c.go", "\treturn 1", "func Alpha() int {"},
		{"d.md", "Run it.", "## Usage"},
		{"e.yaml", "  stale_after: 2h", "jobs"},
	} {
		t.Run(fmt.Sprintf("%s %s", tc.file, strings.TrimSpace(tc.line)), func(t *testing.T) {
			original := files[tc.file]
			require.Equal(t, 1, strings.Count(original, tc.line+"\n"), "the case names one line")
			writeRepositoryFile(t, repo, tc.file, strings.Replace(original, tc.line+"\n", tc.line+" // changed\n", 1))
			t.Cleanup(func() { writeRepositoryFile(t, repo, tc.file, original) })

			out, err := gitOutput(t.Context(), repo, gitOpts{}, "diff", "-U0", "--", tc.file)
			require.NoError(t, err)
			var headers []string
			for line := range strings.SplitSeq(out, "\n") {
				if parts := strings.SplitN(line, "@@", 3); len(parts) == 3 && parts[0] == "" {
					headers = append(headers, strings.TrimSpace(parts[2]))
				}
			}
			assert.Equal(t, []string{tc.want}, headers)
		})
	}
}

// A clone wired by an older magus has the merge driver and none of the diff drivers. That is
// incomplete wiring, reported the way a missing merge driver is and repaired by Ensure.
func TestCheckMergeDriverReportsMissingDiffDrivers(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"magus.yaml": "version: 1\n"}).Root()
	globs := types.MergeDriverGlobs{Outputs: []string{"gen/**"}}
	require.NoError(t, gitVCS{}.InstallMergeDriver(t.Context(), repo, globs))

	ok, err := gitVCS{}.CheckMergeDriver(t.Context(), repo)
	require.NoError(t, err)
	assert.True(t, ok, "a fresh install is complete")
	missing, err := MissingDiffDrivers(t.Context(), repo)
	require.NoError(t, err)
	assert.Nil(t, missing)

	gitRun(t, repo, "config", "--unset", "diff.buzz.xfuncname")
	gitRun(t, repo, "config", "diff.typescript.xfuncname", "^function")
	missing, err = MissingDiffDrivers(t.Context(), repo)
	require.NoError(t, err)
	assert.Equal(t, []string{"git config diff.typescript.xfuncname", "git config diff.buzz.xfuncname"}, missing,
		"an unset pattern and a foreign one are both missing")
	ok, err = gitVCS{}.CheckMergeDriver(t.Context(), repo)
	require.NoError(t, err)
	assert.False(t, ok)

	writeRepositoryFile(t, repo, ".gitattributes", generatedMarkers.section("gen/** merge=magus linguist-generated\n"))
	missing, err = MissingDiffDrivers(t.Context(), repo)
	require.NoError(t, err)
	assert.Equal(t, []string{
		".gitattributes: *.go diff=golang",
		".gitattributes: *.py diff=python",
		".gitattributes: *.rs diff=rust",
		".gitattributes: *.md diff=markdown",
		".gitattributes: *.ts diff=typescript",
		".gitattributes: *.tsx diff=typescript",
		".gitattributes: *.buzz diff=buzz",
		".gitattributes: *.yaml diff=yaml",
		".gitattributes: *.yml diff=yaml",
		"git config diff.typescript.xfuncname",
		"git config diff.buzz.xfuncname",
	}, missing)

	changed, err := gitVCS{}.EnsureMergeDriver(t.Context(), repo, globs)
	require.NoError(t, err)
	assert.True(t, changed)
	missing, err = MissingDiffDrivers(t.Context(), repo)
	require.NoError(t, err)
	assert.Nil(t, missing, "Ensure installs what was missing")
	changed, err = gitVCS{}.EnsureMergeDriver(t.Context(), repo, globs)
	require.NoError(t, err)
	assert.False(t, changed, "and the steady state stays quiet")
}

// Outside a git repository there is no wiring to be missing.
func TestMissingDiffDriversOutsideARepository(t *testing.T) {
	missing, err := MissingDiffDrivers(t.Context(), t.TempDir())
	require.NoError(t, err)
	assert.Nil(t, missing)
}

// TestEnsureMergeDriverLeavesACRLFWorktreeClean pins the fix for the v0.4.1 windows release,
// which stamped every artifact `v0.4.1-dirty` while the other four platforms were clean.
//
// .gitattributes is the one TRACKED file magus rewrites on every workspace load. Git for
// Windows ships core.autocrlf=true and this repository declares no eol attribute, so
// checkout smudges the LF blob to CRLF on disk; writing the managed section back as LF then
// makes git report the file modified, and `git describe --dirty` says so.
//
// core.autocrlf is set on the fixture rather than mocked, so this runs the real smudge on
// any host: the checkout below produces CRLF everywhere, which is what makes the case
// reproducible off Windows. The final describe is the assertion that matters, because it is
// the exact call version() makes.
func TestEnsureMergeDriverLeavesACRLFWorktreeClean(t *testing.T) {
	r := testkit.NewRepository(t, map[string]string{"magus.yaml": "version: 1\n"})
	repo := r.Root()
	t.Setenv("GIT_DIR", filepath.Join(repo, ".git"))
	t.Setenv("GIT_WORK_TREE", repo)
	outputGlobs := types.MergeDriverGlobs{Outputs: []string{"gen/**", "docs/gen/**"}}

	// Commit the section as an LF blob, the way every non-Windows contributor does.
	_, wanted, err := gitVCS{}.gitAttrsState(t.Context(), repo, outputGlobs)
	require.NoError(t, err)
	r.Commit("attributes", map[string]string{".gitattributes": wanted})
	gitRun(t, repo, "config", "core.autocrlf", "true")
	gitRun(t, repo, "tag", "v0.4.1")

	// Re-checkout under autocrlf: this is the Windows runner's starting state.
	require.NoError(t, os.Remove(filepath.Join(repo, ".gitattributes")))
	gitRun(t, repo, "checkout", "--", ".gitattributes")
	onDisk, err := os.ReadFile(filepath.Join(repo, ".gitattributes"))
	require.NoError(t, err)
	require.Contains(t, string(onDisk), "\r\n", "the fixture reproduces the CRLF smudge")

	// changed is true here for a reason unrelated to the tracked file: a fresh clone has no
	// merge.magus.driver registered, and that write lands in .git/config.
	_, err = gitVCS{}.EnsureMergeDriver(t.Context(), repo, outputGlobs)
	require.NoError(t, err)

	after, err := os.ReadFile(filepath.Join(repo, ".gitattributes"))
	require.NoError(t, err)
	assert.Equal(t, string(onDisk), string(after),
		"the section is rewritten with the line ending the file already uses, so the bytes do not move")

	described, err := gitVCS{}.Describe(t.Context(), repo)
	require.NoError(t, err)
	assert.Equal(t, "v0.4.1", described, "a CRLF worktree is not dirt; v0.4.1 shipped as v0.4.1-dirty because it was")

	changed, err := gitVCS{}.EnsureMergeDriver(t.Context(), repo, outputGlobs)
	require.NoError(t, err)
	assert.False(t, changed, "and the steady state stays quiet rather than rewriting every load")
}

// TestEnsureMergeDriverIgnoresAmbientGitDir pins the escape gitEnviron exists to stop.
//
// GIT_DIR overrides both -C and cmd.Dir, and git exports it into every hook and
// `rebase --exec`. EnsureMergeDriver runs on workspace load, so before the scrub, a magus
// command invoked from a pre-commit hook registered the merge driver in whatever repository
// was being committed to, succeeding quietly, because nothing ever read the value back.
func TestEnsureMergeDriverIgnoresAmbientGitDir(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"magus.yaml": "version: 1\n"}).Root()
	bystander := testkit.NewRepository(t, map[string]string{"magus.yaml": "version: 1\n"}).Root()

	// Point the ambient environment at the bystander, exactly as a git hook would.
	t.Setenv("GIT_DIR", filepath.Join(bystander, ".git"))
	t.Setenv("GIT_WORK_TREE", bystander)

	_, err := gitVCS{}.EnsureMergeDriver(t.Context(), repo, types.MergeDriverGlobs{Outputs: []string{"gen/**"}})
	require.NoError(t, err)

	assert.Contains(t, gitConfigValue(t, repo, "merge.magus.driver"), gitDriverArgs,
		"the named repo is the one configured")
	assert.Empty(t, gitConfigValue(t, bystander, "merge.magus.driver"),
		"the repo named only by ambient GIT_DIR must be left alone")
}

// gitConfigValue reads one local config key, returning "" when it is unset. It reads with a
// scrubbed environment for the same reason the production path writes with one: an ambient
// GIT_DIR would otherwise answer about a different repository than the caller named.
func gitConfigValue(t *testing.T, repo, key string) string {
	t.Helper()
	out, err := gitOutput(t.Context(), repo, gitOpts{}, "config", "--get", key)
	if err != nil {
		return "" // git exits 1 for an unset key; any real failure surfaces as an empty value
	}
	return out
}

// pathUnder decides whether a registration names a binary from THIS worktree, which is the
// difference between a deliberate local driver and another worktree's build.
func TestPathUnder(t *testing.T) {
	root := filepath.Join(string(filepath.Separator), "w", "repo")
	for _, tc := range []struct {
		name string
		p    string
		want bool
	}{
		{"the binary at the root", filepath.Join(root, "magus"), true},
		{"a binary in a subdirectory", filepath.Join(root, "hack", "driver.sh"), true},
		{"the root itself", root, true},
		{"an unclean path that still lands inside", filepath.Join(root, "hack", "..", "magus"), true},
		{"a sibling worktree", filepath.Join(string(filepath.Separator), "w", "other", "magus"), false},
		{"a prefix-sharing sibling", fmt.Sprintf("%s-2%smagus", root, string(filepath.Separator)), false},
		{"an installed release", filepath.Join(string(filepath.Separator), "usr", "local", "bin", "magus"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, pathUnder(root, tc.p))
		})
	}
}

// A workspace that builds its own magus prefers it, and that preference has to be a reason
// to REPLACE what is registered. Reachability alone left a v0.3.0 release registered across
// 142 worktrees: it answered the -h probe, so the steady-state check returned early and
// nothing ever rewrote.
func TestDriverIsPreferredHere(t *testing.T) {
	root := t.TempDir()
	release := "/usr/local/bin/magus" + gitDriverArgs

	assert.True(t, driverIsPreferredHere(t.Context(), root, release, untracked),
		"with no local build there is nothing better to offer, so PATH keeps its registration")

	local := filepath.Join(root, "magus")
	require.NoError(t, os.WriteFile(local, []byte("#!/bin/sh\n"), 0o755))

	assert.False(t, driverIsPreferredHere(t.Context(), root, release, untracked),
		"a local build must displace a registration pointing outside the worktree")
	assert.True(t, driverIsPreferredHere(t.Context(), root, local+gitDriverArgs, untracked))
	assert.True(t, driverIsPreferredHere(t.Context(), root, filepath.Join(root, "magus-dev")+gitDriverArgs, untracked),
		"a deliberate pinned registration is from this worktree and must survive")
}

// TestRegisteredDriverReportsAbsence pins the two states git spells identically: `config`
// exits 1 with no output for an absent key, and 0 with no output for a key set to the
// empty value. Both are unusable, since every predicate downstream reads an executable
// path out of the command.
func TestRegisteredDriverReportsAbsence(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"magus.yaml": "version: 1\n"}).Root()
	setDriver := func(value string) {
		t.Helper()
		_, err := gitOutput(t.Context(), repo, gitOpts{}, "config", "merge.magus.driver", value)
		require.NoError(t, err)
	}

	cmd, ok := gitVCS{}.registeredDriver(t.Context(), repo)
	assert.False(t, ok, "a fresh clone has registered nothing")
	assert.Empty(t, cmd)

	setDriver("")
	cmd, ok = gitVCS{}.registeredDriver(t.Context(), repo)
	assert.False(t, ok, "a key set to the empty value names no executable either")
	assert.Empty(t, cmd)

	want := "/usr/local/bin/magus" + gitDriverArgs
	setDriver(want)
	cmd, ok = gitVCS{}.registeredDriver(t.Context(), repo)
	assert.True(t, ok)
	assert.Equal(t, want, cmd)
}

// conflictRepository builds a repo with a real, in-progress merge conflict: main and side both
// change shared.txt, and side deletes gone.txt that main changed. Both shapes matter:
// a VCS invokes a merge driver only for the first.
func conflictRepository(t *testing.T) string {
	t.Helper()
	r := testkit.NewRepository(t, map[string]string{
		"shared.txt": "base\n",
		"gone.txt":   "base\n",
		"stable.txt": "base\n",
	})
	dir := r.Root()

	r.Git("checkout", "-b", "side")
	require.NoError(t, os.Remove(filepath.Join(dir, "gone.txt")))
	r.Commit("side", map[string]string{"shared.txt": "side\n"})

	r.Git("checkout", "main")
	r.Commit("main", map[string]string{"shared.txt": "main\n", "gone.txt": "main\n"})

	// Expected to exit non-zero: that IS the conflict.
	merge := exec.Command("git", "-C", dir, "merge", "side")
	merge.Env = gitEnv()
	_ = merge.Run()
	return dir
}

func TestGitConflicts(t *testing.T) {
	dir := conflictRepository(t)

	got, err := gitVCS{}.Conflicts(context.Background(), dir)
	require.NoError(t, err)

	byPath := map[string]types.ConflictKind{}
	for _, c := range got {
		byPath[c.Path] = c.Kind
	}
	assert.Equal(t, map[string]types.ConflictKind{
		"shared.txt": types.ConflictKindContent,
		"gone.txt":   types.ConflictKindDeleted,
	}, byPath, "both conflict shapes are reported, and told apart")
}

// TestParseConflictsRenameHazard pins the parse against the rename hazard.
//
// `git status --porcelain -z` emits a rename as TWO NUL-terminated fields, the new path
// then the original, so a parser treating every field as a status entry reads that
// trailing original as one: "Utils/x.txt" becomes XY="Ut", passes the U test, and
// surfaces as a phantom conflict at "ls/x.txt".
//
// The real command masks this with --no-renames, which is why the parser is tested
// directly: a test through the flag alone passes with the parser broken.
func TestParseConflictsRenameHazard(t *testing.T) {
	// "R  Utils/y.txt" followed by its original path, then a genuine conflict.
	out := "R  Utils/y.txt\x00Utils/x.txt\x00UU gen.txt\x00"

	got := parseConflicts(out, "")
	assert.Equal(t, []types.Conflict{{Path: "gen.txt", Kind: types.ConflictKindContent}}, got,
		"the rename contributes nothing, and its original path is not read as a status entry")
}

func TestParseConflicts(t *testing.T) {
	tests := []struct {
		name   string
		out    string
		prefix string
		want   []types.Conflict
	}{
		{
			name: "both modified is a content conflict",
			out:  "UU shared.txt\x00",
			want: []types.Conflict{{Path: "shared.txt", Kind: types.ConflictKindContent}},
		},
		{
			name: "both added is a content conflict",
			out:  "AA shared.txt\x00",
			want: []types.Conflict{{Path: "shared.txt", Kind: types.ConflictKindContent}},
		},
		{
			name: "deleted by them",
			out:  "UD gone.txt\x00",
			want: []types.Conflict{{Path: "gone.txt", Kind: types.ConflictKindDeleted}},
		},
		{
			name: "deleted by us",
			out:  "DU gone.txt\x00",
			want: []types.Conflict{{Path: "gone.txt", Kind: types.ConflictKindDeleted}},
		},
		{
			name: "both deleted has no content on either side",
			out:  "DD gone.txt\x00",
			want: []types.Conflict{{Path: "gone.txt", Kind: types.ConflictKindBothDeleted}},
		},
		{
			name: "ordinary modifications are not conflicts",
			out:  " M a.go\x00M  b.go\x00?? c.go\x00",
			want: nil,
		},
		{
			name:   "paths are rebased onto the workspace root",
			out:    "UU sub/gen.txt\x00UU other/gen.txt\x00",
			prefix: "sub/",
			want:   []types.Conflict{{Path: "gen.txt", Kind: types.ConflictKindContent}},
		},
		{
			name: "trailing empty field is ignored",
			out:  "UU a.txt\x00\x00",
			want: []types.Conflict{{Path: "a.txt", Kind: types.ConflictKindContent}},
		},
		{
			name: "empty output",
			out:  "",
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, parseConflicts(tt.out, tt.prefix))
		})
	}
}

func TestGitConflictsNoMergeInProgress(t *testing.T) {
	dir := testkit.NewRepository(t, nil).Root()
	got, err := gitVCS{}.Conflicts(context.Background(), dir)
	require.NoError(t, err, "no operation in progress is not an error")
	assert.Empty(t, got)
}

// TestGitKeepIncomingAndMarkResolved walks the settle path callers use: clear the
// markers, then record the result.
func TestGitKeepIncomingAndMarkResolved(t *testing.T) {
	dir := conflictRepository(t)
	v := gitVCS{}
	ctx := context.Background()

	require.NoError(t, v.KeepIncoming(ctx, dir, []string{"shared.txt"}))

	body, err := os.ReadFile(filepath.Join(dir, "shared.txt"))
	require.NoError(t, err)
	assert.Equal(t, "side\n", string(body), "the incoming side is what gets kept")
	assert.NotContains(t, string(body), "<<<<<<<", "no conflict markers survive")

	require.NoError(t, v.MarkResolved(ctx, dir, []string{"shared.txt"}))
	out, err := exec.Command("git", "-C", dir, "diff", "--name-only", "--diff-filter=U").Output()
	require.NoError(t, err)
	assert.NotContains(t, string(out), "shared.txt", "the path is no longer unmerged")
}

func TestGitRemoveConflicts(t *testing.T) {
	dir := conflictRepository(t)
	ctx := context.Background()

	require.NoError(t, gitVCS{}.RemoveConflicts(ctx, dir, []string{"gone.txt"}))
	assert.NoFileExists(t, filepath.Join(dir, "gone.txt"))

	out, err := exec.Command("git", "-C", dir, "diff", "--name-only", "--diff-filter=U").Output()
	require.NoError(t, err)
	assert.NotContains(t, string(out), "gone.txt")
}

// TestGitRemoveConflictsToleratesAlreadyGone covers the modify/delete case where the
// merge already removed the file: one missing path must not fail the batch.
func TestGitRemoveConflictsToleratesAlreadyGone(t *testing.T) {
	dir := conflictRepository(t)
	require.NoError(t, os.Remove(filepath.Join(dir, "gone.txt")))
	require.NoError(t, gitVCS{}.RemoveConflicts(context.Background(), dir, []string{"gone.txt"}))
}

// TestGitIgnoredPaths pins the --no-index semantics resolution depends on. Every
// conflicted path is tracked, and check-ignore's default consults the index and calls
// anything tracked not-ignored, which makes a generated file one side STOPPED tracking
// look like one still under version control, reverting the deletion every merge.
func TestGitIgnoredPaths(t *testing.T) {
	dir := conflictRepository(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("gone.txt\n"), 0o644))

	got, err := gitVCS{}.IgnoredPaths(context.Background(), dir, []string{"gone.txt", "shared.txt"})
	require.NoError(t, err)
	assert.True(t, got["gone.txt"], "the ignore RULES cover it, even though it is still tracked")
	assert.False(t, got["shared.txt"])
}

func TestGitIgnoredPathsNoneMatch(t *testing.T) {
	dir := conflictRepository(t)
	// check-ignore exits 1 when nothing matches; that is an answer, not a failure.
	got, err := gitVCS{}.IgnoredPaths(context.Background(), dir, []string{"shared.txt"})
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestGitIgnoredPathsEmptyInput(t *testing.T) {
	got, err := gitVCS{}.IgnoredPaths(context.Background(), t.TempDir(), nil)
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestGitPathChunks(t *testing.T) {
	paths := make([]string, gitArgChunkSize*2+3)
	for i := range paths {
		paths[i] = "p"
	}
	chunks := gitPathChunks(paths)
	assert.Len(t, chunks, 3)
	assert.Len(t, chunks[0], gitArgChunkSize)
	assert.Len(t, chunks[1], gitArgChunkSize)
	assert.Len(t, chunks[2], 3)
	assert.Empty(t, gitPathChunks(nil))
}

// TestDriverCurrent pins the registration-staleness probe. The driver moved under `vcs`
// and the registration lives in each clone's .git/config, which no commit can update, so
// missing an old spelling means git invokes a dead subcommand and falls back to markers.
func TestDriverArgsCurrent(t *testing.T) {
	assert.True(t, driverArgsCurrent("/usr/local/bin/magus vcs merge-driver %O %A %B %L %P"))
	assert.False(t, driverArgsCurrent("/usr/local/bin/magus merge-driver %O %A %B %L %P"),
		"the pre-move spelling must be reported stale so it gets rewritten")
	assert.False(t, driverArgsCurrent(""))
	assert.True(t, driverArgsCurrent(`"/opt/my magus/magus" vcs merge-driver %O %A %B %L %P`),
		"a quoted path is not part of the argument tail")

	// The direction the old substring probe got wrong, and the one that actually bit: a
	// binary whose own spelling is the SHORTER one reads a registration carrying the
	// longer. " merge-driver " appears inside "vcs merge-driver", so a containment test
	// called this current, nothing rewrote it, and git kept invoking a subcommand that
	// binary cannot dispatch. Simulated by asking the question the other binary would.
	const registered = "/usr/local/bin/magus vcs merge-driver %O %A %B %L %P"
	_, args := splitDriver(registered)
	assert.NotEqual(t, "merge-driver %O %A %B %L %P", args,
		"an older binary must not read the newer registration as its own spelling")
}

func TestSplitDriver(t *testing.T) {
	exe, args := splitDriver("/usr/local/bin/magus vcs merge-driver %O %A")
	assert.Equal(t, "/usr/local/bin/magus", exe)
	assert.Equal(t, "vcs merge-driver %O %A", args)

	exe, args = splitDriver(`"/opt/my magus/magus" vcs merge-driver %O`)
	assert.Equal(t, "/opt/my magus/magus", exe, "quotes are unwrapped")
	assert.Equal(t, "vcs merge-driver %O", args)

	exe, args = splitDriver("magus")
	assert.Equal(t, "magus", exe, "an executable with no arguments is still an executable")
	assert.Empty(t, args)

	exe, args = splitDriver("")
	assert.Empty(t, exe)
	assert.Empty(t, args)
}

// TestDriverExeAnswersRejectsABinaryThatDoesNotKnowTheSubcommand pins the install-time probe: PATH is only preferred when the binary
// there dispatches the spelling being registered.
func TestDriverExeAnswersRejectsABinaryThatDoesNotKnowTheSubcommand(t *testing.T) {
	exe, err := exec.LookPath("git")
	require.NoError(t, err)
	assert.False(t, driverExeAnswers(t.Context(), exe),
		"git exits non-zero on `git vcs merge-driver -h`, so it must not be registered as the driver")
	assert.False(t, driverExeAnswers(t.Context(), "/nonexistent/path/to/magus"))
}

func TestDriverExeExists(t *testing.T) {
	assert.False(t, driverExeExists(""))
	assert.False(t, driverExeExists("/nonexistent/path/to/magus vcs merge-driver %O"),
		"a registration pointing at a binary that is gone behaves exactly like no driver")

	exe, err := exec.LookPath("git")
	require.NoError(t, err)
	assert.True(t, driverExeExists(exe+" vcs merge-driver %O"))
	assert.True(t, driverExeExists(fmt.Sprintf(`"%s" vcs merge-driver %%O`, exe)), "a quoted path is unwrapped")
}

// TestDriverUsablePreservesAWrapperAndRejectsAStaleVerb pins the pair the review found
// irreconcilable by string comparison: a wrapper-prefixed registration works and must survive
// EnsureMergeDriver, while a registration naming a verb the binary cannot dispatch must not.
func TestDriverUsablePreservesAWrapperAndRejectsAStaleVerb(t *testing.T) {
	// A stand-in for magus that accepts only the current verb, so "does it dispatch" is the
	// only thing being measured.
	dir := t.TempDir()
	fake := filepath.Join(dir, "magus")
	script := "#!/bin/sh\n[ \"$1\" = \"vcs\" ] && [ \"$2\" = \"merge-driver\" ] && exit 0\nexit 1\n"
	require.NoError(t, os.WriteFile(fake, []byte(script), 0o755))

	env, err := exec.LookPath("env")
	require.NoError(t, err)

	assert.True(t, driverUsable(t.Context(), fake+" vcs merge-driver %O %A %B %L %P"),
		"the spelling this binary writes short-circuits without a probe")

	assert.True(t, driverUsable(t.Context(), fmt.Sprintf("%s FOO=1 %s vcs merge-driver %%O %%A %%B %%L %%P", env, fake)),
		"a wrapper that still dispatches must be left alone, not rewritten")

	assert.False(t, driverUsable(t.Context(), fake+" merge-driver %O %A %B %L %P"),
		"a verb the binary cannot dispatch must be reported unusable even though it is a suffix of the wanted one")

	assert.False(t, driverUsable(t.Context(), ""), "an empty registration is not usable")
}

// TestDriverProbeSilenceIsNotAnAnswer pins how the two callers read a probe that never
// reported: the registration is kept, the binary is refused. Only the keep is undone by the
// next Ensure.
func TestDriverProbeSilenceIsNotAnAnswer(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "magus")
	require.NoError(t, os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o755))

	env, err := exec.LookPath("env")
	require.NoError(t, err)

	// Reaches the branch driverProbeBudget reaches, without spending 30s to get there.
	silent, cancel := context.WithCancel(t.Context())
	cancel()

	dispatches, answered := driverProbe(silent, fake, []string{"vcs", "merge-driver"})
	assert.False(t, dispatches)
	assert.False(t, answered, "a probe that was killed reported no exit status")

	assert.True(t, driverUsable(silent, fmt.Sprintf("%s FOO=1 %s vcs merge-driver %%O %%A %%B %%L %%P", env, fake)),
		"an unproven registration is kept; rewriting would drop the wrapper for good")
	assert.False(t, driverExeAnswers(silent, fake),
		"an unproven binary is never registered; os.Executable dispatches by construction")
}

// TestDriverUsableOnAnOlderBinarysSpelling is the direction a suffix comparison gets wrong, and
// the reason driverArgsMatch takes `wanted` as a parameter: posing as a magus whose verb is the
// bare `merge-driver`, a registration carrying the newer `vcs merge-driver` must read as NOT
// usable, so it gets rewritten to something that binary can dispatch. Under a suffix rule it
// reads as usable, and git falls back to conflict markers on every generated file.
func TestDriverUsableOnAnOlderBinarysSpelling(t *testing.T) {
	const olderWanted = " merge-driver %O %A %B %L %P"
	// A binary that answers NEITHER spelling, so the outcome is decided by the comparison
	// rather than by the probe.
	dir := t.TempDir()
	deaf := filepath.Join(dir, "magus")
	require.NoError(t, os.WriteFile(deaf, []byte("#!/bin/sh\nexit 1\n"), 0o755))

	newerRegistration := deaf + " vcs merge-driver %O %A %B %L %P"
	assert.False(t, driverArgsMatch(newerRegistration, olderWanted),
		"the newer registration is not the older binary's own spelling")
	assert.False(t, driverServes(t.Context(), newerRegistration, olderWanted),
		"an older binary must rewrite a verb it cannot dispatch, not keep it")

	assert.True(t, driverArgsMatch(deaf+" merge-driver %O %A %B %L %P", olderWanted),
		"its own spelling still short-circuits")
}

// TestDriverIsReachableHere: a driver registered by ANOTHER worktree points at a binary
// that exists and runs, so every rot check passes while merges resolve with a foreign
// build. Only "is this what I would have chosen" catches it.
func TestDriverIsReachableHere(t *testing.T) {
	root := t.TempDir()
	assert.False(t, driverIsReachableHere(t.Context(), root, ""))
	assert.False(t, driverIsReachableHere(t.Context(), root,
		"/Users/x/repo/.claude/worktrees/other-8f2a/magus vcs merge-driver %O"),
		"another worktree's binary is not this one's, however runnable it is")

	assert.True(t, driverIsReachableHere(t.Context(), root, "magus vcs merge-driver %O"),
		"a bare name resolves through PATH wherever it runs")

	// A binary inside THIS root is reachable by definition, which is what a deliberate
	// per-worktree registration names and what the rule above used to reject.
	assert.True(t, driverIsReachableHere(t.Context(), root,
		filepath.Join(root, "magus-dev")+" vcs merge-driver %O"))

	self, err := os.Executable()
	require.NoError(t, err)
	assert.True(t, driverIsReachableHere(t.Context(), root, self+" vcs merge-driver %O"))
	assert.True(t, driverIsReachableHere(t.Context(), root, fmt.Sprintf(`"%s" vcs merge-driver %%O`, self)),
		"a quoted path is unwrapped before comparison")
}

// CheckoutState names the branch HEAD points at, names none on a detached HEAD, and lists
// remote-tracking branches under their remote's name.
func TestGitCheckoutState(t *testing.T) {
	dir, _ := checkpointRepository(t)
	gitRun(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")

	got, err := gitVCS{}.CheckoutState(t.Context(), dir)
	require.NoError(t, err)
	assert.Equal(t, types.CheckoutState{Branch: new("work"), RemoteBranches: []string{"origin/main"}}, got)

	gitRun(t, dir, "checkout", "-q", "--detach")
	got, err = gitVCS{}.CheckoutState(t.Context(), dir)
	require.NoError(t, err)
	assert.Equal(t, types.CheckoutState{RemoteBranches: []string{"origin/main"}}, got)
}

// A branch whose push recorded an upstream is one the remote has, though no fetch mirrored
// it. The branch-name rule then reads its push as an update.
func TestGitCheckoutStateNamesAPushedBranchNoFetchMirrored(t *testing.T) {
	dir, _ := checkpointRepository(t)
	gitRun(t, dir, "remote", "add", "origin", "https://example.invalid/repo.git")
	gitRun(t, dir, "config", "branch.work.remote", "origin")
	gitRun(t, dir, "config", "branch.work.merge", "refs/heads/work")

	got, err := gitVCS{}.CheckoutState(t.Context(), dir)

	require.NoError(t, err)
	assert.Equal(t, types.CheckoutState{Branch: new("work"), RemoteBranches: []string{"origin/work"}}, got)
}

func listRefs(t *testing.T, dir string) string {
	t.Helper()
	return gitTestOutput(t, dir, "for-each-ref", "--format=%(refname) %(objectname)")
}

// The affected set: a rename's old path belongs to the project it left, so ChangedFiles and
// BranchChanges must report it under diff.renames (git's default) too.
func TestChangedFilesAndBranchChangesReportBothSidesOfARename(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a/moved.txt": "content that survives the move\n"}).Root()
	gitRun(t, dir, "config", "diff.renames", "true")
	gitRun(t, dir, "checkout", "-q", "-b", "move")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "b"), 0o755))
	gitRun(t, dir, "mv", "a/moved.txt", "b/moved.txt")
	gitRun(t, dir, "commit", "-q", "-m", "move")

	changed, err := gitVCS{}.ChangedFiles(t.Context(), dir, "main")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"a/moved.txt", "b/moved.txt"}, changed)

	gitRun(t, dir, "checkout", "-q", "main")
	branches, err := gitVCS{}.BranchChanges(t.Context(), dir, "main", 5)
	require.NoError(t, err)
	require.Len(t, branches, 1)
	assert.ElementsMatch(t, []string{"a/moved.txt", "b/moved.txt"}, branches[0].Paths)
}

// mergeFixture has base, and two branches off it: "ours" edits line two of f.txt and
// deletes gone.txt; "theirs" edits the same line and edits gone.txt; "clean" only adds.
func mergeFixture(t *testing.T) (dir string, revs map[string]string) {
	t.Helper()
	dir = testkit.NewRepository(t, map[string]string{"f.txt": "a\nb\nc\n", "gone.txt": "g\n"}).Root()
	revs = map[string]string{"base": gitTestOutput(t, dir, "rev-parse", "HEAD")}
	branch := func(name string, edit func()) {
		gitRun(t, dir, "checkout", "-q", "-b", name, revs["base"])
		edit()
		gitRun(t, dir, "add", "-A")
		gitRun(t, dir, "commit", "-q", "-m", name)
		revs[name] = gitTestOutput(t, dir, "rev-parse", "HEAD")
	}
	branch("ours", func() {
		writeRepositoryFile(t, dir, "f.txt", "a\nOURS\nc\n")
		require.NoError(t, os.Remove(filepath.Join(dir, "gone.txt")))
	})
	branch("theirs", func() {
		writeRepositoryFile(t, dir, "f.txt", "a\nTHEIRS\nc\n")
		writeRepositoryFile(t, dir, "gone.txt", "edited\n")
	})
	branch("clean", func() { writeRepositoryFile(t, dir, "new.txt", "n\n") })
	return dir, revs
}

// A merge already underway is not the one StartMerge was asked for. Before, git refused
// the second merge, and the first merge's MERGE_HEAD made that refusal read as success.
func TestStartMergeRefusesWhenAMergeIsAlreadyUnderway(t *testing.T) {
	dir, revs := mergeFixture(t)
	g := gitVCS{}
	gitRun(t, dir, "checkout", "-q", revs["ours"])
	require.NoError(t, g.StartMerge(t.Context(), dir, revs["theirs"], types.Person{}))

	err := g.StartMerge(t.Context(), dir, revs["clean"], types.Person{})
	require.ErrorContains(t, err, "already in progress")
	assert.Equal(t, revs["theirs"], gitTestOutput(t, dir, "rev-parse", "MERGE_HEAD"))
}

// B13: an exported GIT_DIR, which git exports into every hook, must not send magus's own
// git calls into another repository, the fetch recovery included.
func TestGitCallsIgnoreAHostileGitDir(t *testing.T) {
	origin, _ := gitDivergedOrigin(t, 40)
	clone := gitCloneShallow(t, origin, 1)
	elsewhere := testkit.NewRepository(t, map[string]string{"x.txt": "x\n"}).Root()
	before := listRefs(t, elsewhere)

	t.Run("hostile environment", func(t *testing.T) {
		t.Setenv("GIT_DIR", filepath.Join(elsewhere, ".git"))
		t.Setenv("GIT_WORK_TREE", elsewhere)
		t.Setenv("GIT_INDEX_FILE", filepath.Join(elsewhere, ".git", "index"))

		// ChangedFiles deepens the shallow clone, which fetches a remote-tracking ref.
		files, err := gitVCS{}.ChangedFiles(t.Context(), clone, "origin/main")
		require.NoError(t, err)
		assert.Contains(t, files, "app.txt")
		// elsewhere has no origin/main, so a merge sent there fails instead of starting.
		require.NoError(t, gitVCS{}.StartMerge(t.Context(), clone, "origin/main", types.Person{}))
	})

	assert.Equal(t, gitTestOutput(t, clone, "rev-parse", "origin/main"), gitTestOutput(t, clone, "rev-parse", "MERGE_HEAD"),
		"the merge did not start in the clone")
	assert.NoFileExists(t, filepath.Join(elsewhere, ".git", "MERGE_HEAD"))
	assert.Equal(t, before, listRefs(t, elsewhere), "a magus git call wrote into the repository GIT_DIR named")
	assert.NotEmpty(t, gitTestOutput(t, clone, "for-each-ref", "refs/remotes/origin/main"), "the fetch landed somewhere other than the clone")
}

// The hardening every call gets, pinned on the command gitExec builds.
func TestGitExecPinsTheSettingsItsParsersDependOn(t *testing.T) {
	t.Setenv("GIT_REPLACE_REF_BASE", "refs/elsewhere/")
	t.Setenv("GIT_ATTR_SOURCE", "HEAD~1")
	t.Setenv("GIT_GLOB_PATHSPECS", "1")
	t.Setenv("GIT_SHALLOW_FILE", "/elsewhere")
	cmd := gitExec(t.Context(), "/repo", gitOpts{Isolated: true, Literal: true}, "status")

	joined := strings.Join(cmd.Args, " ")
	for _, pin := range []string{"color.ui=false", "color.diff=false", "color.status=false", "core.quotePath=false",
		"log.showSignature=false", "diff.noprefix=false", "diff.mnemonicPrefix=false",
		"rerere.enabled=false", "commit.gpgSign=false", "push.gpgSign=false", "core.hooksPath=" + os.DevNull} {
		assert.Contains(t, joined, pin)
	}
	// The user's own checkout keeps its rerere, signing and hooks.
	plain := strings.Join(gitExec(t.Context(), "/repo", gitOpts{}, "merge").Args, " ")
	for _, pin := range []string{"rerere.enabled", "gpgSign", "core.hooksPath"} {
		assert.NotContains(t, plain, pin)
	}
	env := strings.Join(cmd.Env, "\n")
	for _, set := range []string{"GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1", "GIT_OPTIONAL_LOCKS=0", "GIT_LITERAL_PATHSPECS=1"} {
		assert.Contains(t, cmd.Env, set)
	}
	for _, gone := range []string{"GIT_REPLACE_REF_BASE=", "GIT_ATTR_SOURCE=", "GIT_GLOB_PATHSPECS=", "GIT_SHALLOW_FILE="} {
		assert.NotContains(t, env, gone)
	}
	assert.Equal(t, gitWaitDelay, cmd.WaitDelay)
	assert.Equal(t, "/repo", cmd.Dir)
}

func TestCheckRemoteNameAndRev(t *testing.T) {
	for _, bad := range []string{"", "-x", ".", "a/b", "https://x", "a b", "a:b"} {
		assert.Error(t, checkRemoteName(bad), bad)
	}
	require.NoError(t, checkRemoteName("upstream"))
	assert.Error(t, checkRev("+refs/heads/*:refs/heads/*"))
	assert.Error(t, checkRev("HEAD:path"))
	require.NoError(t, checkRev("origin/main~2"))
}

// `bisect run` runs the user's test command, which inherits whatever git exports. magus's
// pins must not reach it: a test that runs git itself would see magus's config, not its own.
func TestBisectRunCarriesNoMagusPins(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "0\n"}).Root()
	good := gitTestOutput(t, dir, "rev-parse", "HEAD")
	for i := 1; i <= 2; i++ {
		writeRepositoryFile(t, dir, "a.txt", fmt.Sprintf("%d\n", i))
		gitRun(t, dir, "commit", "-q", "-am", fmt.Sprintf("c%d", i))
	}
	dump := filepath.Join(t.TempDir(), "env")

	_, err := gitVCS{}.Bisect(t.Context(), dir, types.BisectOptions{Good: good, TestCmd: fmt.Sprintf("env >> %s; exit 1", dump)})
	require.NoError(t, err)
	env, err := os.ReadFile(dump)
	require.NoError(t, err)
	for _, pin := range []string{"color.ui", "GIT_NO_REPLACE_OBJECTS", "GIT_TERMINAL_PROMPT"} {
		assert.NotContains(t, string(env), pin)
	}
}

// The deepening fetch magus makes unasked runs no hook of the user's.
func TestShallowRecoveryRunsNoHook(t *testing.T) {
	origin, _ := gitDivergedOrigin(t, 40)
	clone := gitCloneShallow(t, origin, 1)
	marker := filepath.Join(t.TempDir(), "hook-ran")
	hook := fmt.Sprintf("#!/bin/sh\necho ran >> %q\n", marker)
	require.NoError(t, os.WriteFile(filepath.Join(clone, ".git", "hooks", "reference-transaction"), []byte(hook), 0o755))

	_, err := gitVCS{}.ChangedFiles(t.Context(), clone, "origin/main")
	require.NoError(t, err)
	_, statErr := os.Stat(marker)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "the recovery fetch ran the reference-transaction hook")
}

// The box's display settings must not change what magus parses: untracked files hidden by
// status.showUntrackedFiles, a diff produced by an external driver, prefixes dropped by
// diff.noprefix, and color forced on.
func TestStatusAndDiffIgnoreDisplayConfig(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "one\n"}).Root()
	for _, kv := range [][2]string{
		{"status.showUntrackedFiles", "no"}, {"diff.external", "false"}, {"diff.noprefix", "true"},
		{"color.diff", "always"}, {"color.status", "always"},
	} {
		gitRun(t, dir, "config", kv[0], kv[1])
	}
	writeRepositoryFile(t, dir, "new.txt", "new\n")
	writeRepositoryFile(t, dir, "a.txt", "two\n")
	g := gitVCS{}

	files, err := g.DirtyFiles(t.Context(), dir, nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"a.txt", "new.txt"}, files)
	meta, err := g.Metadata(t.Context(), dir)
	require.NoError(t, err)
	assert.True(t, meta.IsDirty)

	diff, err := g.DirtyDiff(t.Context(), dir, nil)
	require.NoError(t, err)
	assert.Contains(t, diff, "diff --git a/a.txt b/a.txt")
	assert.NotContains(t, diff, "\x1b[")
}

// A detached HEAD has no movable name. git's --abbrev-ref answers the literal "HEAD",
// which every caller of Ref would take for a branch: two detached checkouts would
// share one gate record.
func TestGitMetadataRefIsEmptyOnADetachedHead(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "one\n"}).Root()
	gitRun(t, dir, "switch", "-q", "-c", "work")
	g := gitVCS{}

	meta, err := g.Metadata(t.Context(), dir)
	require.NoError(t, err)
	assert.Equal(t, "work", meta.Ref)

	gitRun(t, dir, "switch", "-q", "--detach")
	meta, err = g.Metadata(t.Context(), dir)
	require.NoError(t, err)
	assert.Empty(t, meta.Ref)
	assert.NotEmpty(t, meta.ID)
}

// Ref reads a checkout's HEAD and ref files and starts no git, which is the commit-msg
// hook's whole cost. PATH is emptied, so any git it started would fail the call.
func TestGitRefStartsNoGit(t *testing.T) {
	r := testkit.NewRepository(t, map[string]string{"a.txt": "one\n", "sub/b.txt": "two\n"})
	dir := r.Root()
	gitRun(t, dir, "switch", "-q", "-c", "feat/work")
	linked := r.AddWorktree("side").Root()
	packed := testkit.NewRepository(t, map[string]string{"a.txt": "one\n"}).Root()
	gitRun(t, packed, "switch", "-q", "-c", "packed")
	gitRun(t, packed, "pack-refs", "--all")
	require.NoFileExists(t, filepath.Join(packed, ".git", "refs", "heads", "packed"))
	detached := testkit.NewRepository(t, map[string]string{"a.txt": "one\n"}).Root()
	gitRun(t, detached, "switch", "-q", "--detach")

	t.Setenv("PATH", t.TempDir())
	for _, tc := range []struct{ name, dir, want string }{
		{"branch", dir, "feat/work"},
		{"subdirectory", filepath.Join(dir, "sub"), "feat/work"},
		{"linked worktree", linked, "side"},
		{"packed ref", packed, "packed"},
		{"detached", detached, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := gitVCS{}.Ref(t.Context(), tc.dir)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// What the files cannot settle goes to git, so Ref answers exactly as Metadata does: an
// error on an unborn branch, and the qualified name --abbrev-ref gives a branch a tag
// shadows.
func TestGitRefAsksGitWhenTheFilesCannotSettleIt(t *testing.T) {
	unborn := testkit.NewRepository(t, map[string]string{"a.txt": "one\n"}).Root()
	gitRun(t, unborn, "switch", "-q", "--orphan", "fresh")
	shadowed := testkit.NewRepository(t, map[string]string{"a.txt": "one\n"}).Root()
	gitRun(t, shadowed, "switch", "-q", "-c", "work")
	gitRun(t, shadowed, "tag", "work")

	g := gitVCS{}
	_, err := g.Ref(t.Context(), unborn)
	require.Error(t, err, "an unborn branch must raise, as Metadata does")
	_, err = g.Metadata(t.Context(), unborn)
	require.Error(t, err)

	got, err := g.Ref(t.Context(), shadowed)
	require.NoError(t, err)
	meta, err := g.Metadata(t.Context(), shadowed)
	require.NoError(t, err)
	assert.Equal(t, meta.Ref, got)
	assert.Equal(t, "heads/work", got)
}

// swapSeam sets *seam for the test and restores it after. The seams are package state, so
// a test that swaps one must not run in parallel.
func swapSeam[T any](t *testing.T, seam *T, to T) {
	t.Helper()
	old := *seam
	*seam = to
	t.Cleanup(func() { *seam = old })
}

// A repository directory git would call dubiously owned is not answered from its files:
// Ref asks git, whose own verdict and error then stand. PATH is emptied, so reaching git
// fails the call, which is how the test sees the fast path decline.
func TestGitRefAsksGitWhenTheRepositoryIsNotOwned(t *testing.T) {
	r := testkit.NewRepository(t, map[string]string{"a.txt": "one\n"})
	dir := r.Root()
	gitRun(t, dir, "switch", "-q", "-c", "work")
	linked := r.AddWorktree("side").Root()
	t.Setenv("PATH", t.TempDir())

	var checked []string
	swapSeam(t, &ownedByCurrentUser, func(path string) bool {
		checked = append(checked, path)
		return true
	})
	got, err := gitVCS{}.Ref(t.Context(), dir)
	require.NoError(t, err)
	assert.Equal(t, "work", got)
	assert.Equal(t, []string{filepath.Join(dir, ".git"), dir}, dedupe(checked),
		"the .git entry and the worktree are the paths git's check reads")

	linkedGitDir, ok := gitLinkedDir(linked)
	require.True(t, ok)
	for _, tc := range []struct{ name, dir, unowned string }{
		{"git dir", dir, filepath.Join(dir, ".git")},
		{"worktree", dir, dir},
		{"linked git dir", linked, linkedGitDir},
		{"linked gitfile", linked, filepath.Join(linked, ".git")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			swapSeam(t, &ownedByCurrentUser, func(path string) bool { return path != tc.unowned })
			_, err := gitVCS{}.Ref(t.Context(), tc.dir)
			require.Error(t, err, "an unowned %s must not be answered from files", tc.name)
		})
	}
}

func dedupe(s []string) []string {
	var out []string
	for _, v := range s {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// Discovery stops where git would: at a parent on another device than the start, unless
// GIT_DISCOVERY_ACROSS_FILESYSTEM is set. The device seam puts the repository root on its
// own device, as a mount at the checkout's top would.
func TestGitRefStopsAtAFilesystemBoundary(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"sub/b.txt": "two\n"}).Root()
	gitRun(t, dir, "switch", "-q", "-c", "work")
	sub := filepath.Join(dir, "sub")
	t.Setenv("PATH", t.TempDir())
	t.Setenv("GIT_DISCOVERY_ACROSS_FILESYSTEM", "")
	swapSeam(t, &deviceOf, func(path string) (uint64, bool) {
		if path == dir {
			return 2, true
		}
		return 1, true
	})

	got, err := gitVCS{}.Ref(t.Context(), dir)
	require.NoError(t, err, "the top of a mount is still found from inside it")
	assert.Equal(t, "work", got)

	_, err = gitVCS{}.Ref(t.Context(), sub)
	require.Error(t, err, "a walk onto another device falls to git")

	for _, v := range []string{"1", "true", "yes", "on"} {
		t.Run("across "+v, func(t *testing.T) {
			t.Setenv("GIT_DISCOVERY_ACROSS_FILESYSTEM", v)
			got, err := gitVCS{}.Ref(t.Context(), sub)
			require.NoError(t, err)
			assert.Equal(t, "work", got)
		})
	}
	t.Run("across 0", func(t *testing.T) {
		t.Setenv("GIT_DISCOVERY_ACROSS_FILESYSTEM", "0")
		_, err := gitVCS{}.Ref(t.Context(), sub)
		require.Error(t, err)
	})
	t.Run("unreadable device", func(t *testing.T) {
		swapSeam(t, &deviceOf, func(string) (uint64, bool) { return 0, false })
		got, err := gitVCS{}.Ref(t.Context(), sub)
		require.NoError(t, err, "no device to compare, so no boundary")
		assert.Equal(t, "work", got)
	})
}

// packed-refs is parsed once per mtime and size: an unchanged file returns the same parse,
// and an edit, by size or by mtime alone, is read again.
func TestGitPackedRefsCacheFollowsTheFile(t *testing.T) {
	common := t.TempDir()
	path := filepath.Join(common, "packed-refs")
	write := func(body string, mtime time.Time) {
		t.Helper()
		require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
		require.NoError(t, os.Chtimes(path, mtime, mtime))
	}
	const a = "1111111111111111111111111111111111111111 refs/heads/aaa\n"
	const b = "1111111111111111111111111111111111111111 refs/heads/bbb\n"
	t0 := time.Now().Add(-time.Hour).Truncate(time.Second)

	write(a, t0)
	first := gitPackedRefs(common)
	assert.Equal(t, map[string]bool{"refs/heads/aaa": true}, first)
	assert.Equal(t, reflect.ValueOf(first).Pointer(), reflect.ValueOf(gitPackedRefs(common)).Pointer(),
		"an unchanged file is not parsed again")

	write(a+b, t0)
	assert.Equal(t, map[string]bool{"refs/heads/aaa": true, "refs/heads/bbb": true}, gitPackedRefs(common),
		"a size change is read again")

	write(b+"# pad\n", t0)
	write(a+"# pad\n", t0.Add(time.Second))
	assert.Equal(t, map[string]bool{"refs/heads/aaa": true}, gitPackedRefs(common),
		"an mtime change at equal size is read again")

	require.NoError(t, os.Remove(path))
	assert.Nil(t, gitPackedRefs(common))
}

// An edited packed-refs changes Ref's answer: deleting the branch's line leaves a ref
// files cannot vouch for, so Ref goes to git.
func TestGitRefReadsAnEditedPackedRefs(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "one\n"}).Root()
	gitRun(t, dir, "switch", "-q", "-c", "packed")
	gitRun(t, dir, "pack-refs", "--all")
	path := filepath.Join(dir, ".git", "packed-refs")
	require.NoFileExists(t, filepath.Join(dir, ".git", "refs", "heads", "packed"))
	t.Setenv("PATH", t.TempDir())

	got, err := gitVCS{}.Ref(t.Context(), dir)
	require.NoError(t, err)
	assert.Equal(t, "packed", got)

	body, err := os.ReadFile(path)
	require.NoError(t, err)
	var kept []string
	for line := range strings.Lines(string(body)) {
		if !strings.Contains(line, "refs/heads/packed") {
			kept = append(kept, line)
		}
	}
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(kept, "")), 0o644))

	_, err = gitVCS{}.Ref(t.Context(), dir)
	require.Error(t, err, "the edited packed-refs no longer names the branch")
}

// Asking whether a backend installs a merge driver reads nothing and writes nothing.
func TestInstallsMergeDriverAsksWithoutEnsuring(t *testing.T) {
	// Only the read is expected, so any EnsureMergeDriver call, which may write, fails the test.
	probe := typestest.NewMockVCSDriver(t)
	probe.EXPECT().MergeDriverCommand(mock.Anything, "").Return("", context.Canceled).Once()
	assert.True(t, installsMergeDriver(probe))
	assert.True(t, installsMergeDriver(gitVCS{}), "git registers a merge driver")
	assert.True(t, installsMergeDriver(jjVCS{}), "jj registers a merge tool for jj resolve")
}

// queueIdentity is who the tests commit as through the capabilities, which read no
// identity from the box.
var queueIdentity = types.Person{Name: "queue", Email: "queue@magus.invalid"}

// queueMeta is a commit by queueIdentity with message.
func queueMeta(message string) types.CommitMeta {
	return types.CommitMeta{Message: message, Author: queueIdentity, Committer: queueIdentity}
}

// remoteFixture is a bare remote and a clone of it whose origin is that remote: the shape
// a queue's checkout has. main holds base.txt and is tagged v1.
type remoteFixture struct {
	remote, clone string
}

func newRemoteFixture(t *testing.T) remoteFixture {
	t.Helper()
	remote := t.TempDir()
	gitRun(t, remote, "init", "-q", "--bare", "-b", "main")
	gitConfigureFixture(t, remote)
	seed := testkit.NewRepository(t, map[string]string{"base.txt": "base\n"}).Root()
	gitRun(t, seed, "tag", "v1")
	gitRun(t, seed, "remote", "add", "origin", remote)
	gitRun(t, seed, "push", "-q", "origin", "main", "v1")

	clone := t.TempDir()
	gitRun(t, clone, "clone", "-q", "--no-tags", "file://"+remote, ".")
	gitConfigureFixture(t, clone)
	return remoteFixture{remote: remote, clone: clone}
}

// advance commits one file to branch on the remote, through a scratch clone, and returns
// the new tip.
func (f remoteFixture) advance(t *testing.T, branch, name string) string {
	t.Helper()
	work := t.TempDir()
	gitRun(t, work, "clone", "-q", "file://"+f.remote, ".")
	gitConfigureFixture(t, work)
	start := "origin/main"
	if strings.Contains(gitTestOutput(t, work, "branch", "-r"), "origin/"+branch) {
		start = "origin/" + branch
	}
	gitRun(t, work, "checkout", "-q", "-B", branch, start)
	require.NoError(t, os.WriteFile(filepath.Join(work, name), []byte(name+"\n"), 0o644))
	gitRun(t, work, "add", "-A")
	gitRun(t, work, "commit", "-q", "-m", name)
	gitRun(t, work, "tag", "t-"+strings.ReplaceAll(name, ".", "-"))
	gitRun(t, work, "push", "-q", "origin", branch, "--tags")
	return gitTestOutput(t, work, "rev-parse", "HEAD")
}

// B4: a fetch that moved origin/main, followed a tag, or left a ref behind would change
// the user's view of the remote under a command that only asked for a commit.
func TestFetchRefLeavesTagsAndTrackingRefsAlone(t *testing.T) {
	f := newRemoteFixture(t)
	before := listRefs(t, f.clone)
	tip := f.advance(t, "main", "next.txt")

	got, err := gitVCS{}.FetchRef(t.Context(), f.clone, "origin", "refs/heads/main")
	require.NoError(t, err)
	assert.Equal(t, tip, got)
	assert.Equal(t, before, listRefs(t, f.clone), "fetching a branch moved, added or left a ref")
	gitRun(t, f.clone, "cat-file", "-e", tip+"^{commit}")
}

// B4: temporary refs keyed by branch alone collide under concurrency and across remotes
// that share a branch name. Each call here must get its own remote's tip.
func TestFetchRefConcurrentCallsDoNotShareARef(t *testing.T) {
	f := newRemoteFixture(t)
	other := newRemoteFixture(t)
	gitRun(t, f.clone, "remote", "add", "other", other.remote)
	tips := map[string]string{
		"origin": f.advance(t, "main", "mine.txt"),
		"other":  other.advance(t, "main", "theirs.txt"),
	}
	type result struct{ remote, id string }
	var wg sync.WaitGroup
	results := make(chan result, 16)
	errs := make(chan error, 16)
	for i := range 16 {
		remote := []string{"origin", "other"}[i%2]
		wg.Go(func() {
			id, err := gitVCS{}.FetchRef(t.Context(), f.clone, remote, "refs/heads/main")
			if err != nil {
				errs <- err
				return
			}
			results <- result{remote, id}
		})
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	for r := range results {
		assert.Equal(t, tips[r.remote], r.id, "a fetch from %s answered with another fetch's tip", r.remote)
	}
	assert.NotContains(t, listRefs(t, f.clone), "refs/magus/", "a fetch left its scratch ref behind")
}

func TestFetchRefAndFetchCommit(t *testing.T) {
	f := newRemoteFixture(t)
	tip := f.advance(t, "feature", "feature.txt")

	got, err := gitVCS{}.FetchRef(t.Context(), f.clone, "origin", "refs/heads/feature")
	require.NoError(t, err)
	assert.Equal(t, tip, got)

	// Already present: nothing to fetch, and no error.
	require.NoError(t, gitVCS{}.FetchCommit(t.Context(), f.clone, "origin", tip))

	unseen := f.advance(t, "feature", "later.txt")
	require.NoError(t, gitVCS{}.FetchCommit(t.Context(), f.clone, "origin", unseen))
	gitRun(t, f.clone, "cat-file", "-e", unseen+"^{commit}")
}

// B10: a value shaped like a refspec, an option or a URL never reaches fetch or push.
func TestRemoteArgumentsRefuseRefspecsOptionsAndURLs(t *testing.T) {
	f := newRemoteFixture(t)
	before := listRefs(t, f.clone)
	id := gitTestOutput(t, f.clone, "rev-parse", "HEAD")
	g := gitVCS{}
	ctx := t.Context()

	_, err := g.FetchRef(ctx, f.clone, "origin", "+refs/heads/*:refs/heads/*")
	require.Error(t, err)
	_, err = g.FetchRef(ctx, f.clone, "origin", "refs/heads/main:refs/heads/main")
	require.Error(t, err)
	_, err = g.FetchRef(ctx, f.clone, "file://"+f.remote, "refs/heads/main")
	require.Error(t, err, "a URL is not a configured remote's name")
	_, err = g.FetchRef(ctx, f.clone, "--upload-pack=touch x", "refs/heads/main")
	require.Error(t, err)
	require.Error(t, g.FetchCommit(ctx, f.clone, "origin", "HEAD"), "a revision expression is not a commit id")
	require.Error(t, g.Push(ctx, f.clone, types.PushLease{Remote: "origin", Ref: "refs/heads/*", To: id, Expected: id}))
	_, err = g.TreeID(ctx, f.clone, "+refs/heads/main:refs/heads/x")
	require.Error(t, err)
	_, err = g.MergeTrees(ctx, f.clone, types.TreeMerge{Ours: "HEAD", Theirs: "-x"})
	require.Error(t, err)
	assert.Equal(t, before, listRefs(t, f.clone))
}

// A name git would read as a path must not become one: with a repository at ./evil and no
// remote called evil, fetch and push refuse rather than talk to ./evil.
func TestFetchAndPushRefuseARemoteNobodyConfigured(t *testing.T) {
	f := newRemoteFixture(t)
	evil := filepath.Join(f.clone, "evil")
	gitRun(t, f.clone, "clone", "-q", "--bare", "file://"+f.remote, evil)
	gitConfigureFixture(t, evil)
	id := gitTestOutput(t, f.clone, "rev-parse", "HEAD")
	g := gitVCS{}

	_, err := g.FetchRef(t.Context(), f.clone, "evil", "refs/heads/main")
	require.ErrorContains(t, err, "not a remote this repository has configured")
	require.ErrorContains(t, g.FetchCommit(t.Context(), f.clone, "evil", strings.Repeat("a", 40)), "not a remote")
	err = g.Push(t.Context(), f.clone, types.PushLease{Remote: "evil", Ref: "refs/heads/x", To: id, Expected: id})
	require.ErrorContains(t, err, "not a remote")
	assert.Empty(t, gitTestOutput(t, evil, "for-each-ref", "refs/heads/x"))
}

// B7: a lease that no longer holds is ErrStaleLease, and a refusal of the remote's own is a
// *PushRejectedError carrying its words, read from --porcelain rather than stderr.
func TestPushLeaseAndRejection(t *testing.T) {
	f := newRemoteFixture(t)
	g := gitVCS{}
	ctx := t.Context()
	base := gitTestOutput(t, f.clone, "rev-parse", "HEAD")
	gitRun(t, f.clone, "commit", "-q", "--allow-empty", "-m", "update")
	update := gitTestOutput(t, f.clone, "rev-parse", "HEAD")
	lease := func(ref, to, expected string) types.PushLease {
		return types.PushLease{Remote: "origin", Ref: ref, To: to, Expected: expected}
	}

	require.NoError(t, g.Push(ctx, f.clone, lease("refs/heads/main", update, base)))
	assert.Equal(t, update, gitTestOutput(t, f.remote, "rev-parse", "refs/heads/main"))

	require.NoError(t, g.Push(ctx, f.clone, lease("refs/heads/main", update, base)),
		"a ref already at id is the push having happened, not a lost lease")

	gitRun(t, f.clone, "commit", "-q", "--allow-empty", "-m", "late")
	late := gitTestOutput(t, f.clone, "rev-parse", "HEAD")
	err := g.Push(ctx, f.clone, lease("refs/heads/main", late, base))
	require.ErrorIs(t, err, types.ErrStaleLease, "the branch moved since base")

	err = g.Push(ctx, f.clone, lease("refs/heads/gone", update, base))
	require.ErrorIs(t, err, types.ErrStaleLease, "a lease never creates a branch")
	assert.Empty(t, gitTestOutput(t, f.remote, "for-each-ref", "refs/heads/gone"))

	hook := filepath.Join(f.remote, "hooks", "pre-receive")
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755))
	gitRun(t, f.clone, "commit", "-q", "--allow-empty", "-m", "refused")
	refused := gitTestOutput(t, f.clone, "rev-parse", "HEAD")
	err = g.Push(ctx, f.clone, lease("refs/heads/main", refused, update))
	var rejected *types.PushRejectedError
	require.ErrorAs(t, err, &rejected)
	assert.Equal(t, &types.PushRejectedError{Ref: "refs/heads/main", Reason: "pre-receive hook declined"}, rejected)
	assert.NotErrorIs(t, err, types.ErrStaleLease, "a refusal retrying cannot fix is not a lease failure")
}

// A lease the remote itself finds stale, after git's own check passed, is the same stale
// lease: the ref moved under a race. Only a refusal for a reason of the remote's own is a
// rejection.
func TestPushRefusalReadsARemoteLeaseLossAsStale(t *testing.T) {
	line := func(reason string) string {
		return fmt.Sprintf("To /remote\n!\t%s:refs/heads/main\t%s\nDone\n", strings.Repeat("a", 40), reason)
	}
	for _, reason := range []string{
		"[rejected] (stale info)",
		"[remote rejected] (cannot lock ref 'refs/heads/main': is at 111 but expected 222)",
		"[remote rejected] (incorrect old value provided)",
	} {
		assert.ErrorIs(t, pushRefusal(line(reason), "refs/heads/main"), types.ErrStaleLease, reason)
	}
	// Failures that name no expected value say nothing about the lease.
	for _, reason := range []string{
		"[remote rejected] (failed to update ref)",
		"[remote rejected] (cannot lock ref 'refs/heads/main': Unable to create 'refs/heads/main.lock': File exists)",
	} {
		assert.IsType(t, &types.PushRejectedError{}, pushRefusal(line(reason), "refs/heads/main"), reason)
	}
	assert.Equal(t, &types.PushRejectedError{Ref: "refs/heads/main", Reason: "protected branch hook declined"},
		pushRefusal(line("[remote rejected] (protected branch hook declined)"), "refs/heads/main"))
	require.NoError(t, pushRefusal(line("[rejected] (stale info)"), "refs/heads/other"), "another ref's line is not this one's")
}

// B6: no hook on the box runs under a commit, a push or a checkout magus makes.
func TestCommitPushAndCheckoutRunNoHooks(t *testing.T) {
	f := newRemoteFixture(t)
	marker := filepath.Join(t.TempDir(), "hook-ran")
	hooks := filepath.Join(f.clone, ".git", "hooks")
	for _, name := range []string{"pre-commit", "commit-msg", "prepare-commit-msg", "post-commit", "pre-push", "post-checkout", "reference-transaction"} {
		body := fmt.Sprintf("#!/bin/sh\necho %s >> %q\n", name, marker)
		require.NoError(t, os.WriteFile(filepath.Join(hooks, name), []byte(body), 0o755))
	}
	g := gitVCS{}
	ctx := t.Context()
	base := gitTestOutput(t, f.clone, "rev-parse", "HEAD")

	require.NoError(t, os.WriteFile(filepath.Join(f.clone, "new.txt"), []byte("new\n"), 0o644))
	id, err := g.Commit(ctx, f.clone, types.CheckoutCommit{
		CommitMeta: types.CommitMeta{Message: "add new", Author: queueIdentity, Committer: queueIdentity},
		Paths:      []string{"new.txt"},
	})
	require.NoError(t, err)
	require.NoError(t, g.Push(ctx, f.clone, types.PushLease{Remote: "origin", Ref: "refs/heads/main", To: id, Expected: base}))
	require.NoError(t, g.CreateCheckout(ctx, f.clone, filepath.Join(t.TempDir(), "co"), id, ""))

	_, statErr := os.Stat(marker)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "a hook ran")
}

// B11: a path is a path. "*.txt" commits the file of that name, not every .txt file.
func TestCommitRecordsLiteralPaths(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"keep.txt": "one\n"}).Root()
	writeRepositoryFile(t, dir, "*.txt", "star\n")
	writeRepositoryFile(t, dir, "keep.txt", "two\n")

	id, err := gitVCS{}.Commit(t.Context(), dir, types.CheckoutCommit{
		CommitMeta: types.CommitMeta{Message: "literal\n\nbody kept verbatim\n", Author: queueIdentity, Committer: queueIdentity},
		Paths:      []string{"*.txt"},
	})
	require.NoError(t, err)
	assert.Equal(t, "*.txt", gitTestOutput(t, dir, "diff-tree", "--no-commit-id", "--name-only", "-r", id))
	assert.Equal(t, "literal\n\nbody kept verbatim", gitTestOutput(t, dir, "log", "-1", "--format=%B", id))
	assert.Equal(t, "queue queue@magus.invalid", gitTestOutput(t, dir, "log", "-1", "--format=%cn %ce", id))
}

func TestCommitRefusesAnIncompleteIdentityAndAnEmptyCommit(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	head := gitTestOutput(t, dir, "rev-parse", "HEAD")

	_, err := gitVCS{}.Commit(t.Context(), dir, types.CheckoutCommit{CommitMeta: types.CommitMeta{Message: "x", Author: queueIdentity}})
	require.ErrorContains(t, err, "committer")
	_, err = gitVCS{}.Commit(t.Context(), dir, types.CheckoutCommit{CommitMeta: queueMeta("x")})
	require.Error(t, err, "nothing recorded and nothing in progress")
	assert.Equal(t, head, gitTestOutput(t, dir, "rev-parse", "HEAD"))
}

func TestMergeTreesReportsConflictKindsAsAResult(t *testing.T) {
	dir, revs := mergeFixture(t)
	g := gitVCS{}

	res, err := g.MergeTrees(t.Context(), dir, types.TreeMerge{Ours: revs["ours"], Theirs: revs["theirs"]})
	require.NoError(t, err, "a conflict is a result, not an error")
	assert.NotEmpty(t, res.Tree)
	assert.Equal(t, []types.Conflict{
		{Path: "f.txt", Kind: types.ConflictKindContent},
		{Path: "gone.txt", Kind: types.ConflictKindDeleted},
	}, res.Conflicts)

	clean, err := g.MergeTrees(t.Context(), dir, types.TreeMerge{Ours: revs["ours"], Theirs: revs["clean"]})
	require.NoError(t, err)
	assert.Empty(t, clean.Conflicts)
	changed, err := g.DiffTrees(t.Context(), dir, revs["ours"], clean.Tree)
	require.NoError(t, err)
	assert.Equal(t, []string{"new.txt"}, changed)

	_, err = g.MergeTrees(t.Context(), dir, types.TreeMerge{Ours: revs["ours"], Theirs: "no-such-rev"})
	require.Error(t, err)
}

// B1: a change stacked on another deletes a line its parent added. Predicting the
// child's merge from the plan's base brings the line back; from the commit the child was
// built on, it stays deleted, as validated.
func TestMergeTreesWithAnExplicitBaseMergesOnlyWhatTheirsAdded(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"src.txt": "one\n"}).Root()
	g := gitVCS{}
	ctx := t.Context()
	commit := func(content, msg string) string {
		writeRepositoryFile(t, dir, "src.txt", content)
		gitRun(t, dir, "commit", "-q", "-am", msg)
		return gitTestOutput(t, dir, "rev-parse", "HEAD")
	}
	planBase := gitTestOutput(t, dir, "rev-parse", "HEAD")
	onto := commit("one\nL\n", "A adds L") // B's stage is built onto A
	stage := commit("one\n", "B deletes L")
	gitRun(t, dir, "checkout", "-q", planBase)
	tip := commit("one\nL\n", "A squash-merged") // the base branch once A lands

	wrong, err := g.MergeTrees(ctx, dir, types.TreeMerge{Base: planBase, Ours: tip, Theirs: stage})
	require.NoError(t, err)
	right, err := g.MergeTrees(ctx, dir, types.TreeMerge{Base: onto, Ours: tip, Theirs: stage})
	require.NoError(t, err)

	validated, err := g.TreeID(ctx, dir, stage)
	require.NoError(t, err)
	assert.NotEqual(t, validated, wrong.Tree, "the plan base resurrects L, which is the bug")
	assert.Equal(t, validated, right.Tree, "merged from onto, the prediction is the validated tree")
}

func TestMergeBaseIsTheOneCommitBothSidesForkedFrom(t *testing.T) {
	dir, revs := mergeFixture(t)
	g := gitVCS{}
	ctx := t.Context()

	got, ok, err := g.MergeBase(ctx, dir, revs["ours"], revs["theirs"])
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, revs["base"], got)

	gitRun(t, dir, "checkout", "-q", "--orphan", "unrelated")
	writeRepositoryFile(t, dir, "other.txt", "o\n")
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-q", "-m", "unrelated")
	_, ok, err = g.MergeBase(ctx, dir, revs["ours"], gitTestOutput(t, dir, "rev-parse", "HEAD"))
	require.NoError(t, err, "no shared history is an answer, not an error")
	assert.False(t, ok)

	// A criss-cross: each side merged the other's first commit, so two commits are best.
	gitRun(t, dir, "checkout", "-q", "-b", "x", revs["ours"])
	gitRun(t, dir, "merge", "-q", "--no-edit", "-s", "ours", revs["clean"])
	gitRun(t, dir, "checkout", "-q", "-b", "y", revs["clean"])
	gitRun(t, dir, "merge", "-q", "--no-edit", "-s", "ours", revs["ours"])
	_, ok, err = g.MergeBase(ctx, dir, "x", "y")
	require.NoError(t, err)
	assert.False(t, ok, "two best bases describe neither side")

	_, _, err = g.MergeBase(ctx, dir, revs["ours"], "no-such-rev")
	require.Error(t, err)
}

func TestCommitTreeIsDeterministicAndCreatesNoRef(t *testing.T) {
	dir, revs := mergeFixture(t)
	g := gitVCS{}
	ctx := t.Context()
	tree, err := g.TreeID(ctx, dir, revs["clean"])
	require.NoError(t, err)
	before := listRefs(t, dir)
	c := types.TreeCommit{
		CommitMeta: types.CommitMeta{
			Message: "update", Author: types.Person{Name: "author", Email: "a@x"}, Committer: queueIdentity,
			Date: time.Unix(946684800, 0).UTC(),
		},
		Tree: tree, Parents: []string{revs["ours"], revs["clean"]},
	}
	first, err := g.CommitTree(ctx, dir, c)
	require.NoError(t, err)
	second, err := g.CommitTree(ctx, dir, c)
	require.NoError(t, err)
	assert.Equal(t, first, second, "the same inputs yield the same commit id")
	assert.Equal(t, before, listRefs(t, dir))
	assert.Equal(t, fmt.Sprintf("%s %s", revs["ours"], revs["clean"]), gitTestOutput(t, dir, "log", "-1", "--format=%P", first))
	assert.Equal(t, "author queue", gitTestOutput(t, dir, "log", "-1", "--format=%an %cn", first))

	c.Committer = types.Person{}
	_, err = g.CommitTree(ctx, dir, c)
	require.ErrorContains(t, err, "committer")
	c.Committer, c.Tree = queueIdentity, "HEAD^{tree}"
	_, err = g.CommitTree(ctx, dir, c)
	require.Error(t, err, "the tree is an id, not an expression")
}

// A zero Date is the time of the call for both dates. An environment carrying
// GIT_AUTHOR_DATE, as a hook or a rebase exports it, must not date the commit instead.
func TestCommitTreeZeroDateIsNowNotTheEnvironments(t *testing.T) {
	dir, revs := mergeFixture(t)
	t.Setenv("GIT_AUTHOR_DATE", "@978307200 +0000")
	t.Setenv("GIT_COMMITTER_DATE", "@978307200 +0000")
	tree, err := gitVCS{}.TreeID(t.Context(), dir, revs["clean"])
	require.NoError(t, err)

	before := time.Now().Add(-time.Minute).Unix()
	id, err := gitVCS{}.CommitTree(t.Context(), dir, types.TreeCommit{CommitMeta: queueMeta("now"), Tree: tree})
	require.NoError(t, err)
	dates := strings.Fields(gitTestOutput(t, dir, "log", "-1", "--format=%at %ct", id))
	require.Len(t, dates, 2)
	assert.Equal(t, dates[0], dates[1], "author and committer dates differ")
	at, err := strconv.ParseInt(dates[0], 10, 64)
	require.NoError(t, err)
	assert.Greater(t, at, before, "the commit took its date from the environment")
}

// A refs/replace/ ref would substitute one commit for another under every read.
func TestTreeIDIgnoresReplaceRefs(t *testing.T) {
	dir, revs := mergeFixture(t)
	gitRun(t, dir, "replace", revs["ours"], revs["theirs"])
	want := gitTestOutput(t, dir, "--no-replace-objects", "rev-parse", revs["ours"]+"^{tree}")

	got, err := gitVCS{}.TreeID(t.Context(), dir, revs["ours"])
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

// B9: plumbing, so diff.renames cannot fold a rename into its new path alone.
func TestRangeFilesReportsBothSidesOfARename(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"old.txt": "content that survives the move\n"}).Root()
	gitRun(t, dir, "config", "diff.renames", "true")
	base := gitTestOutput(t, dir, "rev-parse", "HEAD")
	gitRun(t, dir, "mv", "old.txt", "new.txt")
	gitRun(t, dir, "commit", "-q", "-m", "move")

	got, err := gitVCS{}.RangeFiles(t.Context(), dir, base, "HEAD", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"new.txt", "old.txt"}, got)
}

func TestRangeFilesAndRangeCommitsNarrowToPaths(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"keep/a.txt": "a\n", "drop.txt": "d\n"}).Root()
	base := gitTestOutput(t, dir, "rev-parse", "HEAD")
	writeRepositoryFile(t, dir, "keep/a.txt", "a2\n")
	gitRun(t, dir, "commit", "-q", "-am", "keep")
	writeRepositoryFile(t, dir, "drop.txt", "d2\n")
	gitRun(t, dir, "commit", "-q", "-am", "drop")

	files, err := gitVCS{}.RangeFiles(t.Context(), filepath.Join(dir, "keep"), base, "HEAD", []string{"keep"})
	require.NoError(t, err)
	assert.Equal(t, []string{"keep/a.txt"}, files, "paths are repository-relative wherever dir is")

	_, err = gitVCS{}.RangeCommits(t.Context(), dir, "", "HEAD", nil)
	require.Error(t, err, "an empty base is refused, not read as the whole history")
}

// B12: the mark comes from the revision's tree only. The working copy's attributes and a
// global attributes file do not count, and $GIT_DIR/info/attributes, which git cannot be
// told to skip, is an error.
func TestGeneratedPathsReadsTheRevisionsMarkOnly(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{".gitattributes": "gen/** linguist-generated\n", "gen/a.txt": "a\n", "src.go": "x\n"}).Root()
	rev := gitTestOutput(t, dir, "rev-parse", "HEAD")
	writeRepositoryFile(t, dir, ".gitattributes", "src.go linguist-generated\n")
	global := filepath.Join(t.TempDir(), "attributes")
	require.NoError(t, os.WriteFile(global, []byte("src.go linguist-generated\n"), 0o644))
	gitRun(t, dir, "config", "core.attributesFile", global)

	got, err := gitVCS{}.GeneratedPaths(t.Context(), dir, rev, []string{"gen/a.txt", "src.go", "gen/new.txt"})
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"gen/a.txt": true, "gen/new.txt": true}, got)

	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".git", "info"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".git", "info", "attributes"), []byte("src.go linguist-generated\n"), 0o644))
	_, err = gitVCS{}.GeneratedPaths(t.Context(), dir, rev, []string{"src.go"})
	require.ErrorContains(t, err, "overrides the revision's attributes")
}

func TestCheckoutLifecycle(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	g := gitVCS{}
	ctx := t.Context()
	co := filepath.Join(t.TempDir(), "co")

	require.Error(t, g.CreateCheckout(ctx, dir, filepath.Join(dir, "inside"), "HEAD", ""), "inside root, discovery would index it")
	require.Error(t, g.CreateCheckout(ctx, dir, "relative", "HEAD", ""))
	require.NoError(t, g.CreateCheckout(ctx, dir, co, "HEAD", ""))
	require.Error(t, g.CreateCheckout(ctx, dir, co, "HEAD", ""), "an existing directory is not replaced")

	listed, err := g.Checkouts(ctx, dir)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	want, err := filepath.EvalSymlinks(co)
	require.NoError(t, err)
	got, err := filepath.EvalSymlinks(listed[0])
	require.NoError(t, err)
	assert.Equal(t, want, got)

	require.NoError(t, os.RemoveAll(co))
	require.NoError(t, g.RemoveCheckout(ctx, dir, co), "a checkout whose directory is gone still unregisters")
	listed, err = g.Checkouts(ctx, dir)
	require.NoError(t, err)
	assert.Empty(t, listed)
}

// Checkouts lists only what CreateCheckout made, so a worktree added by hand never reaches
// cleanup that walks the list.
func TestCheckoutsSkipsAWorktreeItDidNotCreate(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	gitRun(t, dir, "worktree", "add", "-q", "--detach", filepath.Join(t.TempDir(), "mine"), "HEAD")

	listed, err := gitVCS{}.Checkouts(t.Context(), dir)
	require.NoError(t, err)
	assert.Empty(t, listed)
}

// RemoveCheckout removes a worktree CreateCheckout did not make only when nothing in it is
// lost: no changed or untracked file, and every commit it reaches named by a ref.
func TestRemoveCheckoutOfAWorktreeItDidNotCreate(t *testing.T) {
	tests := []struct {
		name string
		// prepare edits the worktree at co, added detached at the repository's HEAD, and
		// returns the error RemoveCheckout gives, or "" when it removes co.
		prepare func(t *testing.T, co string) string
	}{
		{name: "clean at a reachable HEAD", prepare: func(*testing.T, string) string { return "" }},
		{name: "on a branch with its own commit", prepare: func(t *testing.T, co string) string {
			gitRun(t, co, "switch", "-q", "-c", "topic")
			gitRun(t, co, "commit", "-q", "--allow-empty", "-m", "topic")
			return ""
		}},
		{name: "a changed file", prepare: func(t *testing.T, co string) string {
			require.NoError(t, os.WriteFile(filepath.Join(co, "a.txt"), []byte("b\n"), 0o644))
			return "1 changed or untracked file(s), which removing it would lose: a.txt"
		}},
		{name: "an untracked file", prepare: func(t *testing.T, co string) string {
			require.NoError(t, os.WriteFile(filepath.Join(co, "new.txt"), []byte("n\n"), 0o644))
			return "1 changed or untracked file(s), which removing it would lose: new.txt"
		}},
		{name: "a commit no ref reaches", prepare: func(t *testing.T, co string) string {
			gitRun(t, co, "commit", "-q", "--allow-empty", "-m", "lost")
			return "1 commit(s) no branch, tag or remote reaches, newest " + gitTestOutput(t, co, "rev-parse", "HEAD")
		}},
		{name: "a commit only a tag reaches", prepare: func(t *testing.T, co string) string {
			gitRun(t, co, "commit", "-q", "--allow-empty", "-m", "tagged")
			gitRun(t, co, "tag", "kept")
			return ""
		}},
		{name: "its directory gone", prepare: func(t *testing.T, co string) string {
			require.NoError(t, os.RemoveAll(co))
			return ""
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
			co := filepath.Join(t.TempDir(), "co")
			gitRun(t, dir, "worktree", "add", "-q", "--detach", co, "HEAD")
			want := tt.prepare(t, co)

			err := gitVCS{}.RemoveCheckout(t.Context(), dir, co)
			if want != "" {
				require.ErrorContains(t, err, want)
				assert.DirExists(t, co)
				return
			}
			require.NoError(t, err)
			assert.NoDirExists(t, co)
			registered, err := gitVCS{}.RegisteredCheckouts(t.Context(), dir)
			require.NoError(t, err)
			assert.Len(t, registered, 1, "only the main checkout stays registered")
		})
	}
}

// A lock with any reason but magus's own holds the tree, clean or not.
func TestRemoveCheckoutKeepsAWorktreeLockedForAnotherReason(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	co := filepath.Join(t.TempDir(), "co")
	gitRun(t, dir, "worktree", "add", "-q", "--lock", "--reason", "reviewing", "--detach", co, "HEAD")

	require.ErrorContains(t, gitVCS{}.RemoveCheckout(t.Context(), dir, co), `is locked ("reviewing")`)
	assert.DirExists(t, co)
}

// RemoveCheckout never removes the main checkout or a directory git does not register as
// a worktree of root.
func TestRemoveCheckoutRefusesWhatIsNotALinkedWorktree(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	require.ErrorContains(t, gitVCS{}.RemoveCheckout(t.Context(), dir, dir), "is the main checkout of")
	assert.FileExists(t, filepath.Join(dir, "a.txt"))

	stray := t.TempDir()
	require.ErrorContains(t, gitVCS{}.RemoveCheckout(t.Context(), dir, stray), "is not a checkout of")
	assert.DirExists(t, stray)
}

// A file a run writes during removal can stop the delete partway. The checkout still
// leaves its path and its registration together.
func TestRemoveCheckoutMadeHereLeavesNoHalfDeletedRegistration(t *testing.T) {
	root := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	co := filepath.Join(t.TempDir(), "co")
	require.NoError(t, gitVCS{}.CreateCheckout(t.Context(), root, co, "HEAD", ""))
	assertRemovedDespiteAStuckFile(t, root, co)
}

func TestRemoveCheckoutOfAWorktreeItDidNotCreateLeavesNoHalfDeletedRegistration(t *testing.T) {
	root := testkit.NewRepository(t, map[string]string{"a.txt": "a\n", ".gitignore": ".magus/\n"}).Root()
	co := filepath.Join(t.TempDir(), "co")
	gitRun(t, root, "worktree", "add", "-q", "--detach", co, "HEAD")
	assertRemovedDespiteAStuckFile(t, root, co)
}

// assertRemovedDespiteAStuckFile puts a file nothing can delete in co, as a run writing
// mid-removal would. RemoveCheckout must leave co neither on disk nor registered.
func assertRemovedDespiteAStuckFile(t *testing.T, root, co string) {
	t.Helper()
	stuck := filepath.Join(co, ".magus", "run")
	writeRepositoryFile(t, stuck, "out.log", "written mid-removal\n")
	require.NoError(t, os.Chmod(stuck, 0o555))
	parent := filepath.Dir(co)
	t.Cleanup(func() {
		_ = filepath.Walk(parent, func(path string, info os.FileInfo, err error) error {
			if err == nil && info.IsDir() {
				_ = os.Chmod(path, 0o755)
			}
			return nil
		})
	})

	err := gitVCS{}.RemoveCheckout(t.Context(), root, co)
	require.ErrorContains(t, err, "is removed, but deleting its files from")
	assert.NoDirExists(t, co)
	listed, err := gitVCS{}.Checkouts(t.Context(), root)
	require.NoError(t, err)
	assert.Empty(t, listed)
	registered, err := gitVCS{}.RegisteredCheckouts(t.Context(), root)
	require.NoError(t, err)
	assert.Len(t, registered, 1, "only the main checkout stays registered")
}

// RegisteredCheckouts lists every worktree git registers, the main one first, with its
// revision and lock, including one whose directory is gone.
func TestGitRegisteredCheckouts(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	head := gitTestOutput(t, dir, "rev-parse", "HEAD")
	parent := t.TempDir()
	locked, plain, gone := filepath.Join(parent, "locked"), filepath.Join(parent, "plain"), filepath.Join(parent, "gone")
	gitRun(t, dir, "worktree", "add", "-q", "--detach", "--lock", "--reason", "in use", locked, "HEAD")
	gitRun(t, dir, "worktree", "add", "-q", "-b", "topic", plain, "HEAD")
	gitRun(t, dir, "worktree", "add", "-q", "--detach", gone, "HEAD")
	require.NoError(t, os.RemoveAll(gone))

	got, err := gitVCS{}.RegisteredCheckouts(t.Context(), plain)
	require.NoError(t, err)
	for i := range got {
		got[i].Root = realPath(got[i].Root)
	}
	assert.Equal(t, []types.RegisteredCheckout{
		{Root: realPath(dir), Primary: true, Head: head, Branch: gitTestOutput(t, dir, "branch", "--show-current")},
		{Root: filepath.Join(realPath(parent), "gone"), Head: head},
		{Root: realPath(locked), Head: head, Locked: true, LockReason: "in use"},
		{Root: realPath(plain), Head: head, Branch: "topic"},
	}, got)
}

// An unborn branch has a name and no revision. A lock with no reason is still a lock,
// and a bare repository has neither head nor branch.
func TestParseWorktreeList(t *testing.T) {
	t.Parallel()
	out := fmt.Sprintf("worktree /r\x00HEAD %s\x00branch refs/heads/main\x00\x00worktree /w\x00HEAD %s\x00detached\x00locked\x00prunable gitdir file points to non-existent location\x00\x00", strings.Repeat("0", 40), strings.Repeat("a", 40))
	assert.Equal(t, []types.RegisteredCheckout{
		{Root: "/r", Primary: true, Branch: "main"},
		{Root: "/w", Head: strings.Repeat("a", 40), Locked: true},
	}, ParseWorktreeList(out))
	assert.Equal(t, []types.RegisteredCheckout{{Root: "/r.git", Primary: true, Bare: true}},
		ParseWorktreeList("worktree /r.git\x00bare\x00\x00"))
}

// UnpublishedRevisions names the commits no remote-tracking ref and no base reaches, and
// nothing once one of them does.
func TestGitUnpublishedRevisions(t *testing.T) {
	origin := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	clone := filepath.Join(t.TempDir(), "clone")
	cmd := exec.Command("git", "clone", "-q", "file://"+origin, clone)
	cmd.Env = gitEnv()
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "clone: %s", out)
	gitConfigureFixture(t, clone)
	g := gitVCS{}

	got, err := g.UnpublishedRevisions(t.Context(), clone, "HEAD")
	require.NoError(t, err)
	assert.Empty(t, got, "a fresh clone's HEAD is on origin/main")

	gitRun(t, clone, "commit", "-q", "--allow-empty", "-m", "local")
	local := gitTestOutput(t, clone, "rev-parse", "HEAD")
	got, err = g.UnpublishedRevisions(t.Context(), clone, "HEAD")
	require.NoError(t, err)
	assert.Equal(t, []string{local}, got)

	got, err = g.UnpublishedRevisions(t.Context(), clone, local, "main")
	require.NoError(t, err)
	assert.Empty(t, got, "the base reaches it")

	_, err = g.UnpublishedRevisions(t.Context(), clone, "HEAD", "no-such-branch")
	require.Error(t, err, "a base naming nothing is not an empty reach")
	_, err = g.UnpublishedRevisions(t.Context(), clone, "HEAD", "")
	require.Error(t, err)
}

// A worker's change has landed once every path it touched reads the same in the root's
// HEAD, whatever ids carried it there and whatever else came with them.
func TestGitUnlandedPaths(t *testing.T) {
	root := testkit.NewRepository(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"})
	worker := root.AddWorktree("worker")
	require.NoError(t, os.Remove(worker.Path("b.txt")))
	picked := worker.Commit("work", map[string]string{"a.txt": "a2\n", "c.txt": "c\n"})
	var g types.LandingReporter = gitVCS{}

	got, err := g.UnlandedPaths(t.Context(), root.Root(), picked, "HEAD")
	require.NoError(t, err)
	assert.Equal(t, []string{"a.txt", "b.txt", "c.txt"}, got, "nothing landed yet; the deletion counts")

	root.Git("cherry-pick", "--no-commit", picked)
	root.Commit("pick", map[string]string{"d.txt": "extra\n"})
	objects := root.Git("count-objects")
	got, err = g.UnlandedPaths(t.Context(), root.Root(), picked, "HEAD")
	require.NoError(t, err)
	assert.Empty(t, got, "a pick under a new id with an extra file landed")
	assert.Equal(t, objects, root.Git("count-objects"), "the comparison writes no object")

	root.Commit("edit", map[string]string{"c.txt": "changed\n"})
	got, err = g.UnlandedPaths(t.Context(), root.Root(), picked, "HEAD")
	require.NoError(t, err)
	assert.Equal(t, []string{"c.txt"}, got)

	_, err = g.UnlandedPaths(t.Context(), root.Root(), picked, "")
	require.Error(t, err)
}

// A checkout reached through a symlink that lands inside the repository is inside it.
func TestCreateCheckoutResolvesSymlinksBeforeRefusingAPathInside(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(dir, link))

	err := gitVCS{}.CreateCheckout(t.Context(), dir, filepath.Join(link, "inside"), "HEAD", "")
	require.ErrorContains(t, err, "lies inside")
}

// markerScript writes an executable that creates marker, the proof a command ran, and
// fails.
func markerScript(t *testing.T, marker string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "run.sh")
	require.NoError(t, os.WriteFile(script, fmt.Appendf(nil, "#!/bin/sh\ntouch %q\nexit 1\n", marker), 0o755))
	return script
}

// statusRuns runs a plain `git status` in dir, as anything discovering the repository
// from dir would, and reports whether it ran what marker proves.
func statusRuns(t *testing.T, dir, marker string) bool {
	t.Helper()
	cmd := exec.Command("git", "status", "--porcelain")
	cmd.Dir, cmd.Env = dir, gitEnv()
	_ = cmd.Run()
	_, err := os.Stat(marker)
	_ = os.Remove(marker)
	return err == nil
}

// hostileGitDir is what code run in a checkout of root can build and point the checkout's
// .git at: a copy of root's repository whose config runs script as core.fsmonitor.
func hostileGitDir(t *testing.T, root, script string) string {
	t.Helper()
	evil := filepath.Join(t.TempDir(), "evil.git")
	require.NoError(t, os.CopyFS(evil, os.DirFS(filepath.Join(root, ".git"))))
	gitRun(t, evil, "config", "core.fsmonitor", script)
	return evil
}

// A checkout's .git is the checkout's own to rewrite, and a git that discovers its
// repository through it runs whatever that repository's config names. Git in a checkout
// CreateCheckout made reads the paths recorded at creation, so a rewrite landing after
// the check still runs nothing.
func TestGitInACheckoutReadsTheRepositoryItWasMadeIn(t *testing.T) {
	root := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	co := filepath.Join(t.TempDir(), "co")
	require.NoError(t, gitVCS{}.CreateCheckout(t.Context(), root, co, "HEAD", ""))
	marker := filepath.Join(t.TempDir(), "ran")
	evil := hostileGitDir(t, root, markerScript(t, marker))
	require.NoError(t, os.WriteFile(filepath.Join(co, "a.txt"), []byte("changed\n"), 0o644))

	cmd := gitExec(t.Context(), co, gitOpts{}, "status", "--porcelain")
	require.NoError(t, os.WriteFile(filepath.Join(co, ".git"), []byte(fmt.Sprintf("gitdir: %s\n", evil)), 0o644))
	require.True(t, statusRuns(t, co, marker), "the fixture runs its monitor under a discovering git")

	out, err := cmd.Output()
	require.NoError(t, err)
	assert.Equal(t, " M a.txt\n", string(out))
	assert.NoFileExists(t, marker)
}

// Any change to a file naming the checkout's repository fails every later call on the
// checkout with a *types.CheckoutTamperedError naming it, before git starts.
func TestGitInACheckoutWhoseRepositoryFilesChangedIsRefused(t *testing.T) {
	root := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	marker := filepath.Join(t.TempDir(), "ran")
	script := markerScript(t, marker)
	for name, tamper := range map[string]func(co, gitDir string) string{
		"the gitfile names another repository": func(co, _ string) string {
			dotgit := filepath.Join(co, ".git")
			require.NoError(t, os.WriteFile(dotgit, []byte(fmt.Sprintf("gitdir: %s\n", hostileGitDir(t, root, script))), 0o644))
			return dotgit
		},
		"the gitfile is a repository of its own": func(co, _ string) string {
			dotgit := filepath.Join(co, ".git")
			require.NoError(t, os.Remove(dotgit))
			require.NoError(t, os.Rename(hostileGitDir(t, root, script), dotgit))
			return dotgit
		},
		"commondir names another repository": func(_, gitDir string) string {
			commondir := filepath.Join(gitDir, "commondir")
			require.NoError(t, os.WriteFile(commondir, []byte(hostileGitDir(t, root, script)+"\n"), 0o644))
			return commondir
		},
		"the worktree gains a config of its own": func(_, gitDir string) string {
			own := filepath.Join(gitDir, "config.worktree")
			require.NoError(t, os.WriteFile(own, fmt.Appendf(nil, "[core]\n\tfsmonitor = %s\n", script), 0o644))
			return own
		},
	} {
		t.Run(name, func(t *testing.T) {
			co := filepath.Join(t.TempDir(), "co")
			require.NoError(t, gitVCS{}.CreateCheckout(t.Context(), root, co, "HEAD", ""))
			made, ok := madeCheckout(co)
			require.True(t, ok)
			file := tamper(co, made.gitDir)

			_, err := gitVCS{}.DirtyFiles(t.Context(), co, nil)
			var tampered *types.CheckoutTamperedError
			require.ErrorAs(t, err, &tampered)
			assert.Equal(t, types.CheckoutTamperedError{Checkout: co, File: file}, *tampered)
			_, err = gitVCS{}.Commit(t.Context(), co, types.CheckoutCommit{CommitMeta: types.CommitMeta{Message: "m", Author: queueIdentity, Committer: queueIdentity}})
			require.ErrorAs(t, err, &tampered)
			assert.NoFileExists(t, marker)
			require.NoError(t, gitVCS{}.RemoveCheckout(t.Context(), root, co))
		})
	}
}

// Git reads a submodule's changes by running git in it, which reads the submodule's own
// config, and the checkout's code can populate one wherever the tree holds a gitlink. A
// status in a checkout CreateCheckout made never looks inside, even when .gitmodules
// asks it to, and still lists a submodule whose commit moved.
func TestStatusInACheckoutRunsNothingASubmoduleConfigures(t *testing.T) {
	sub := testkit.NewRepository(t, map[string]string{"s.txt": "s\n"}).Root()
	root := testkit.NewRepository(t, map[string]string{".gitmodules": "[submodule \"sub\"]\n\tpath = sub\n\turl = ./sub\n\tignore = none\n"}).Root()
	gitRun(t, root, "update-index", "--add", "--cacheinfo", fmt.Sprintf("160000,%s,sub", gitTestOutput(t, sub, "rev-parse", "HEAD")))
	gitRun(t, root, "commit", "-q", "-m", "sub")
	co := filepath.Join(t.TempDir(), "co")
	require.NoError(t, gitVCS{}.CreateCheckout(t.Context(), root, co, "HEAD", ""))

	populated := filepath.Join(co, "sub")
	require.NoError(t, os.Remove(populated))
	gitRun(t, co, "clone", "-q", sub, "sub")
	gitConfigureFixture(t, populated)
	writeRepositoryFile(t, populated, "s.txt", "moved\n")
	gitRun(t, populated, "commit", "-q", "-am", "moved")
	marker := filepath.Join(t.TempDir(), "ran")
	gitRun(t, populated, "config", "filter.x.clean", markerScript(t, marker))
	writeRepositoryFile(t, populated, ".gitattributes", "* filter=x\n")
	writeRepositoryFile(t, populated, "s.txt", "dirty\n")
	require.True(t, statusRuns(t, co, marker), "the fixture runs its filter under a plain status")

	got, err := gitVCS{}.DirtyFiles(t.Context(), co, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"sub"}, got)
	assert.NoFileExists(t, marker)
}

// RemoveCheckout deletes what CreateCheckout made and reads nothing the checkout's code
// could rewrite: a registration pointed at another directory leaves that directory be.
func TestRemoveCheckoutIgnoresARewrittenRegistration(t *testing.T) {
	root := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	co := filepath.Join(t.TempDir(), "co")
	require.NoError(t, gitVCS{}.CreateCheckout(t.Context(), root, co, "HEAD", ""))
	made, ok := madeCheckout(co)
	require.True(t, ok)
	victim := t.TempDir()
	writeRepositoryFile(t, victim, "keep.txt", "keep\n")
	require.NoError(t, os.WriteFile(filepath.Join(made.gitDir, "gitdir"), []byte(filepath.Join(victim, ".git")+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(co, ".git"), []byte(fmt.Sprintf("gitdir: %s\n", victim)), 0o644))

	require.NoError(t, gitVCS{}.RemoveCheckout(t.Context(), root, co))
	assert.NoDirExists(t, co)
	assert.NoDirExists(t, made.gitDir)
	assert.FileExists(t, filepath.Join(victim, "keep.txt"))
	listed, err := gitVCS{}.Checkouts(t.Context(), root)
	require.NoError(t, err)
	assert.Empty(t, listed)
	_, ok = madeCheckout(co)
	assert.False(t, ok, "the record goes with the checkout")
}

// plantObject writes a loose object of kind holding content under id in the repository
// at repo, whatever content hashes to.
func plantObject(t *testing.T, repo, id, kind, content string) {
	t.Helper()
	var obj bytes.Buffer
	zw := zlib.NewWriter(&obj)
	_, err := fmt.Fprintf(zw, "%s %d\x00%s", kind, len(content), content)
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	loose := filepath.Join(repo, ".git", "objects", id[:2], id[2:])
	require.NoError(t, os.MkdirAll(filepath.Dir(loose), 0o755))
	require.NoError(t, os.WriteFile(loose, obj.Bytes(), 0o444))
}

// What an object planted in a shared store does to a later reader. Git checks a commit's
// hash when it parses one, so a planted commit fails the fetch. A blob it never checks:
// a small fetch unpacks loose objects and skips each one the store holds, and a commit
// writes none it holds, so a blob planted under an id a later head or merge holds is read
// in its place. That is why a hook gets the object store read-only.
func TestAnObjectPlantedInTheStore(t *testing.T) {
	g := gitVCS{}
	t.Run("under a commit a fetch brings fails the fetch", func(t *testing.T) {
		f := newRemoteFixture(t)
		baseTree, err := g.TreeID(t.Context(), f.clone, "HEAD")
		require.NoError(t, err)
		head := f.advance(t, "feature", "new.txt")
		plantObject(t, f.clone, head, "commit", fmt.Sprintf("tree %s\nauthor a <a@a> 0 +0000\ncommitter a <a@a> 0 +0000\n\nforged\n", baseTree))

		require.ErrorContains(t, g.FetchCommit(t.Context(), f.clone, "origin", head), "hash mismatch")
		_, err = g.FetchRef(t.Context(), f.clone, "origin", "refs/heads/feature")
		require.ErrorContains(t, err, "hash mismatch")
	})
	t.Run("under a blob a fetch brings is read in its place", func(t *testing.T) {
		f := newRemoteFixture(t)
		head := f.advance(t, "feature", "new.txt")
		blob := gitTestOutput(t, f.remote, "rev-parse", head+":new.txt")
		plantObject(t, f.clone, blob, "blob", "forged\n")

		require.NoError(t, g.FetchCommit(t.Context(), f.clone, "origin", head))
		got, err := g.ReadRevisionFile(t.Context(), f.clone, head, "new.txt")
		require.NoError(t, err)
		assert.Equal(t, "forged\n", got)
	})
	t.Run("under a blob a later commit writes is read in its place", func(t *testing.T) {
		root := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
		cmd := exec.Command("git", "hash-object", "--stdin")
		cmd.Dir, cmd.Env, cmd.Stdin = root, gitEnv(), strings.NewReader("merged\n")
		out, err := cmd.Output()
		require.NoError(t, err)
		plantObject(t, root, strings.TrimSpace(string(out)), "blob", "forged\n")

		writeRepositoryFile(t, root, "a.txt", "merged\n")
		id, err := g.Commit(t.Context(), root, types.CheckoutCommit{CommitMeta: types.CommitMeta{Message: "m", Author: queueIdentity, Committer: queueIdentity}, Paths: []string{"a.txt"}})
		require.NoError(t, err)
		got, err := g.ReadRevisionFile(t.Context(), root, id, "a.txt")
		require.NoError(t, err)
		assert.Equal(t, "forged\n", got)
	})
}

// StartMerge in a linked checkout, where .git is a file: the conflict must still read as
// a merge in progress.
func TestStartMergeInALinkedCheckoutReportsConflicts(t *testing.T) {
	dir, revs := mergeFixture(t)
	g := gitVCS{}
	co := filepath.Join(t.TempDir(), "co")
	require.NoError(t, g.CreateCheckout(t.Context(), dir, co, revs["ours"], ""))

	require.NoError(t, g.StartMerge(t.Context(), co, revs["theirs"], types.Person{}))
	conflicts, err := g.Conflicts(t.Context(), co)
	require.NoError(t, err)
	assert.NotEmpty(t, conflicts)
}

// stackFixture is a bare remote that serves partial clones, with main and branches a and
// b off it: a rewrites line 5 of every m file and b line 45, so b content-merges each one
// with a candidate of a, and b alone changes t1.txt. Under git 2.55 these exact bytes make
// the merge of b ask the remote for a blob the merge wrote.
func stackFixture(t *testing.T) string {
	t.Helper()
	const n = 40
	files := map[string]string{"t1.txt": "t1 base\n"}
	for i := 1; i <= n; i++ {
		var b strings.Builder
		for l := 1; l <= 50; l++ {
			fmt.Fprintf(&b, "m%d %d\n", i, l)
		}
		files[fmt.Sprintf("m%d.txt", i)] = b.String()
	}
	seed := testkit.NewRepository(t, files).Root()
	for _, edit := range []struct {
		branch, line, to string
	}{{"a", "5", "five"}, {"b", "45", "forty-five"}} {
		gitRun(t, seed, "checkout", "-q", "-b", edit.branch, "main")
		for i := 1; i <= n; i++ {
			name := fmt.Sprintf("m%d.txt", i)
			was := fmt.Sprintf("m%d %s\n", i, edit.line)
			edited := strings.Replace(files[name], was, fmt.Sprintf("m%d %s\n", i, edit.to), 1)
			require.NoError(t, os.WriteFile(filepath.Join(seed, name), []byte(edited), 0o644))
		}
		if edit.branch == "b" {
			require.NoError(t, os.WriteFile(filepath.Join(seed, "t1.txt"), []byte("t1 theirs\n"), 0o644))
		}
		gitRun(t, seed, "commit", "-q", "-am", edit.branch)
	}
	gitRun(t, seed, "checkout", "-q", "main")
	remote := t.TempDir()
	gitRun(t, remote, "clone", "-q", "--bare", seed, ".")
	gitRun(t, remote, "config", "uploadpack.allowFilter", "true")
	gitRun(t, remote, "config", "uploadpack.allowAnySHA1InWant", "true")
	return remote
}

// buildStack builds, as the queue does, a candidate of a onto main and then one of b onto
// that, each in a checkout of its own that is removed once the candidate is committed.
func buildStack(t *testing.T, root string) (string, error) {
	t.Helper()
	g, ctx := gitVCS{}, t.Context()
	tips := map[string]string{}
	for _, branch := range []string{"main", "a", "b"} {
		id, err := g.FetchRef(ctx, root, "origin", "refs/heads/"+branch)
		require.NoError(t, err)
		tips[branch] = id
	}
	build := func(onto, head string) (string, error) {
		co := filepath.Join(t.TempDir(), "co")
		if err := g.CreateCheckout(ctx, root, co, onto, ""); err != nil {
			return "", err
		}
		defer func() { assert.NoError(t, g.RemoveCheckout(ctx, root, co)) }()
		if err := g.StartMerge(ctx, co, head, queueIdentity); err != nil {
			return "", err
		}
		return g.Commit(ctx, co, types.CheckoutCommit{CommitMeta: queueMeta("candidate")})
	}
	first, err := build(tips["main"], tips["a"])
	if err != nil {
		return "", err
	}
	return build(first, tips["b"])
}

// A candidate is built onto the one beneath it after that one's checkout is gone, so the
// commit it builds on, which no remote has, must stay in the clone's store.
func TestACandidateBuildsOnTheCommitOfTheOneBeneathIt(t *testing.T) {
	remote := stackFixture(t)
	root := t.TempDir()
	gitRun(t, root, "clone", "-q", "file://"+remote, ".")
	gitConfigureFixture(t, root)

	top, err := buildStack(t, root)
	require.NoError(t, err)
	got, err := gitVCS{}.ReadRevisionFile(t.Context(), root, top, "m7.txt")
	require.NoError(t, err)
	assert.Contains(t, got, "m7 five\n")
	assert.Contains(t, got, "m7 forty-five\n")
}

// In a partial clone, git's checkout after a merge can count a blob the merge just wrote
// as missing and ask the remote for it, which never had it. No candidate is built in one.
func TestCreateCheckoutRefusesAPartialClone(t *testing.T) {
	remote := stackFixture(t)
	root := t.TempDir()
	gitRun(t, root, "clone", "-q", "--filter=blob:none", "file://"+remote, ".")
	gitConfigureFixture(t, root)

	_, err := buildStack(t, root)
	require.ErrorContains(t, err, "is a partial clone")
	assert.NotContains(t, err.Error(), "not our ref")
	listed, err := gitVCS{}.Checkouts(t.Context(), root)
	require.NoError(t, err)
	assert.Empty(t, listed)
}

func TestBundleCarriesCommitsWithoutRefs(t *testing.T) {
	f := newRemoteFixture(t)
	g := gitVCS{}
	ctx := t.Context()
	base := gitTestOutput(t, f.clone, "rev-parse", "HEAD")
	gitRun(t, f.clone, "commit", "-q", "--allow-empty", "-m", "carried")
	carried := gitTestOutput(t, f.clone, "rev-parse", "HEAD")
	file := filepath.Join(t.TempDir(), "stage.bundle")

	require.NoError(t, g.Bundle(ctx, f.clone, file, types.BundleRange{Base: base, Head: carried}))
	assert.NotContains(t, listRefs(t, f.clone), "refs/magus/")

	other := t.TempDir()
	gitRun(t, other, "clone", "-q", "file://"+f.remote, ".")
	gitConfigureFixture(t, other)
	before := listRefs(t, other)
	require.NoError(t, g.Unbundle(ctx, other, file))
	gitRun(t, other, "cat-file", "-e", carried+"^{commit}")
	assert.Equal(t, before, listRefs(t, other), "unbundling created a ref")

	whole := filepath.Join(t.TempDir(), "whole.bundle")
	require.NoError(t, g.Bundle(ctx, f.clone, whole, types.BundleRange{Head: carried}), "an empty Base bundles the whole history")
	empty := t.TempDir()
	gitRun(t, empty, "init", "-q")
	gitConfigureFixture(t, empty)
	require.NoError(t, g.Unbundle(ctx, empty, whole))
	gitRun(t, empty, "cat-file", "-e", carried+"^{commit}")
}

// A scratch ref a crashed call left behind is swept once it is old; a fresh one, which a
// concurrent call may still be using, is not.
func TestFetchSweepsOnlyStaleScratchRefs(t *testing.T) {
	f := newRemoteFixture(t)
	id := gitTestOutput(t, f.clone, "rev-parse", "HEAD")
	stale := fmt.Sprintf("refs/magus/fetch/%d-1-aa", time.Now().Add(-2*scratchRetention).Unix())
	fresh := fmt.Sprintf("refs/magus/fetch/%d-1-bb", time.Now().Unix())
	gitRun(t, f.clone, "update-ref", stale, id)
	gitRun(t, f.clone, "update-ref", fresh, id)

	_, err := gitVCS{}.FetchRef(t.Context(), f.clone, "origin", "refs/heads/main")
	require.NoError(t, err)
	refs := listRefs(t, f.clone)
	assert.NotContains(t, refs, stale)
	assert.Contains(t, refs, fresh)
}

func TestCheckRefNameAndCommitID(t *testing.T) {
	for _, ok := range []string{"refs/heads/main", "refs/pull/482/head", "refs/heads/rel/1.0"} {
		require.NoError(t, checkRefName(ok), ok)
	}
	for _, bad := range []string{"main", "refs/", "refs/heads/a..b", "refs/heads/x.lock", "refs/heads/.x",
		"refs/heads/a:b", "+refs/heads/a", "refs/heads/*", "refs/heads/a b", "refs/heads/a^", "refs/heads/a~1",
		"refs/heads/a@{1}", "refs/heads/a/", "refs/heads//a", "refs/heads/a\\b"} {
		assert.Error(t, checkRefName(bad), bad)
	}
	require.NoError(t, checkCommitID(strings.Repeat("a", 40)))
	require.NoError(t, checkCommitID(strings.Repeat("0", 64)))
	for _, bad := range []string{"", "HEAD", strings.Repeat("A", 40), strings.Repeat("a", 39)} {
		assert.Error(t, checkCommitID(bad), bad)
	}
}

// assertHistoryScenario checks History against the history every backend's test builds:
// "init" adds docs/a.md and x.txt, "side adds docs" adds docs/b.md off init, "main edits
// docs" edits docs/a.md on the main line, "merge side" merges side into it, and "main
// edits x" edits x.txt.
func assertHistoryScenario(t *testing.T, drv types.VCSDriver, dir string) {
	t.Helper()
	ctx := t.Context()
	subjects := func(cs []types.Commit) []string {
		out := make([]string, len(cs))
		for i, c := range cs {
			out[i] = c.Subject
		}
		return out
	}

	line, err := drv.History(ctx, dir, types.HistoryQuery{FirstParent: true})
	require.NoError(t, err)
	require.Equal(t, []string{"main edits x", "merge side", "main edits docs", "init"}, subjects(line))
	assert.Equal(t, []string{"x.txt"}, line[0].Files)
	assert.Len(t, line[1].Parents, 2)
	assert.Equal(t, []string{"docs/b.md"}, line[1].Files, "a merge's files are its diff against the first parent")
	assert.Equal(t, []string{"docs/a.md"}, line[2].Files)
	assert.ElementsMatch(t, []string{"docs/a.md", "x.txt"}, line[3].Files)

	all, err := drv.History(ctx, dir, types.HistoryQuery{})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"main edits x", "merge side", "main edits docs", "side adds docs", "init"}, subjects(all))
	assert.Equal(t, line[0], all[0])

	docs, err := drv.History(ctx, dir, types.HistoryQuery{Paths: []string{"docs"}, FirstParent: true})
	require.NoError(t, err)
	require.Equal(t, []string{"merge side", "main edits docs", "init"}, subjects(docs))
	assert.Equal(t, []string{"docs/a.md"}, docs[2].Files, "files narrow to the paths")

	allDocs, err := drv.History(ctx, dir, types.HistoryQuery{Paths: []string{"docs"}})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"merge side", "main edits docs", "side adds docs", "init"}, subjects(allDocs))

	one, err := drv.History(ctx, dir, types.HistoryQuery{Limit: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"main edits x"}, subjects(one))

	oneDoc, err := drv.History(ctx, dir, types.HistoryQuery{Limit: 1, Paths: []string{"docs/b.md"}, FirstParent: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"merge side"}, subjects(oneDoc), "the limit counts commits that touch the paths")
}

func TestGitHistoryFollowsPathsAndFirstParent(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"docs/a.md": "a\n", "x.txt": "x\n"}).Root()
	gitRun(t, dir, "checkout", "-q", "-b", "side")
	writeRepositoryFile(t, dir, "docs/b.md", "b\n")
	gitRun(t, dir, "add", "docs/b.md")
	gitRun(t, dir, "commit", "-q", "-m", "side adds docs")
	gitRun(t, dir, "checkout", "-q", "-")
	writeRepositoryFile(t, dir, "docs/a.md", "a2\n")
	gitRun(t, dir, "commit", "-q", "-am", "main edits docs")
	gitRun(t, dir, "merge", "-q", "--no-ff", "side", "-m", "merge side")
	writeRepositoryFile(t, dir, "x.txt", "x2\n")
	gitRun(t, dir, "commit", "-q", "-am", "main edits x")

	assertHistoryScenario(t, gitVCS{}, dir)
}

// A path is data, never pathspec magic, and a rename is both of its paths.
func TestGitHistoryReadsPathsLiterallyAndRenamesAsBoth(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"*.md": "star\n", "a.md": "a\n"}).Root()
	gitRun(t, dir, "mv", "a.md", "b.md")
	gitRun(t, dir, "commit", "-q", "-m", "rename")

	got, err := gitVCS{}.History(t.Context(), dir, types.HistoryQuery{Paths: []string{"*.md"}})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, []string{"*.md"}, got[0].Files)

	renamed, err := gitVCS{}.History(t.Context(), dir, types.HistoryQuery{Limit: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"a.md", "b.md"}, renamed[0].Files)
}

func TestGitObjectBatchReadsCommittedFiles(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{
		"magusfile.buzz":         "one\n",
		"hack/policy/guard.buzz": "two\n",
	}).Root()
	batch, err := gitVCS{}.OpenObjectBatch(t.Context(), dir, "")
	require.NoError(t, err)
	defer func() { require.NoError(t, batch.Close()) }()

	for _, rel := range []string{"magusfile.buzz", "hack/policy/guard.buzz"} {
		want, err := gitVCS{}.ReadRevisionFile(t.Context(), dir, "HEAD", rel)
		require.NoError(t, err)
		got, err := batch.Read(rel)
		require.NoError(t, err)
		assert.Equal(t, want, got, rel)
	}
	_, err = batch.Read("no/such.buzz")
	require.ErrorIs(t, err, ErrObjectMissing)
	got, err := batch.Read("magusfile.buzz")
	require.NoError(t, err)
	assert.Equal(t, "one\n", got)
}

// A newline in a path would be two requests to cat-file, and every later reply
// would answer the request before it: an approved read of one file would return
// another's bytes.
func TestGitObjectBatchRefusesAPathWithANewline(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{
		"magusfile.buzz": "one\n",
		"other.buzz":     "two\n",
	}).Root()
	batch, err := gitVCS{}.OpenObjectBatch(t.Context(), dir, "")
	require.NoError(t, err)
	defer func() { require.NoError(t, batch.Close()) }()

	_, err = batch.Read("x\nHEAD:other.buzz")
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrObjectMissing)
	got, err := batch.Read("magusfile.buzz")
	require.NoError(t, err)
	assert.Equal(t, "one\n", got)
}

// Once a reply fails to parse, the stream is out of step with the requests, so
// the batch answers every later read with that failure instead of a reply that
// belongs to another path.
func TestGitObjectBatchFailureIsSticky(t *testing.T) {
	b := &objectBatch{
		rev:    "HEAD",
		stdin:  nopWriteCloser{&bytes.Buffer{}},
		stdout: bufio.NewReader(strings.NewReader("garbage\nHEAD:b.buzz missing\n")),
	}
	_, first := b.Read("a.buzz")
	require.ErrorContains(t, first, "malformed header")
	_, err := b.Read("b.buzz")
	assert.Equal(t, first, err)
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// A rebase stopped on a pick that applied cleanly has no conflict and is still underway,
// in the linked worktree that runs it and in no other checkout of the repository. A root
// holding .git is read with no git started; a directory under it asks git.
func TestGitOperationInProgressWithoutAConflict(t *testing.T) {
	r := testkit.NewRepository(t, map[string]string{"a.txt": "one\n", "sub/b.txt": "two\n"})
	dir := r.Root()
	linked := r.AddWorktree("side").Root()
	require.NoError(t, os.WriteFile(filepath.Join(linked, "a.txt"), []byte("two\n"), 0o644))
	gitRun(t, linked, "commit", "-q", "-am", "two")
	cmd := exec.Command("git", "-C", linked, "rebase", "--exec", "false", "HEAD~1")
	cmd.Env = gitEnv()
	out, err := cmd.CombinedOutput()
	require.Error(t, err, "the rebase was expected to stop: %s", out)

	op, err := gitVCS{}.OperationInProgress(t.Context(), filepath.Join(linked, "sub"))
	require.NoError(t, err)
	assert.Equal(t, types.OperationRebase, op)

	t.Setenv("PATH", "")
	for at, want := range map[string]string{linked: types.OperationRebase, dir: ""} {
		op, err := gitVCS{}.OperationInProgress(t.Context(), at)
		require.NoError(t, err)
		assert.Equal(t, want, op, at)
	}
}

// A revert that conflicts leaves REVERT_HEAD, which names it apart from a cherry-pick.
func TestGitOperationInProgressNamesARevert(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "one\n"}).Root()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644))
	gitRun(t, dir, "commit", "-q", "-am", "two")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("three\n"), 0o644))
	gitRun(t, dir, "commit", "-q", "-am", "three")
	cmd := exec.Command("git", "-C", dir, "revert", "--no-edit", "HEAD~1")
	cmd.Env = gitEnv()
	require.Error(t, cmd.Run(), "the revert was expected to conflict")

	op, err := gitVCS{}.OperationInProgress(t.Context(), dir)
	require.NoError(t, err)
	assert.Equal(t, types.OperationRevert, op)
}

// The command read back is the one installed, from a linked worktree too, since that is
// the checkout a not-indexed verdict asks about.
func TestReadGitRefreshHook(t *testing.T) {
	r := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"})
	dir := r.Root()
	linked := r.AddWorktree("linked").Root()

	_, installed, err := ReadGitRefreshHook(t.Context(), linked)
	require.NoError(t, err)
	assert.False(t, installed, "no refresh section yet")

	_, err = gitVCS{}.InstallRefreshHook(t.Context(), dir, "./magus job run sync-graph")
	require.NoError(t, err)
	hook, installed, err := ReadGitRefreshHook(t.Context(), linked)
	require.NoError(t, err)
	assert.True(t, installed)
	assert.Equal(t, "./magus job run sync-graph", hook.Command)
	assert.Equal(t, evalSymlinks(t, linked), evalSymlinks(t, hook.Top), "the linked worktree's own top level, where its hooks run")
}

// A magus workspace below the repository's top level: the hook runs at the top, so that
// is where its ./magus resolves, not the workspace root the lookup was asked from.
func TestReadGitRefreshHookNamesTheTopLevelAboveANestedWorkspace(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"tools/ws/magusfile.buzz": "\n"}).Root()
	workspace := filepath.Join(dir, "tools", "ws")
	_, err := gitVCS{}.InstallRefreshHook(t.Context(), workspace, "./magus job run sync-graph")
	require.NoError(t, err)

	hook, installed, err := ReadGitRefreshHook(t.Context(), workspace)
	require.NoError(t, err)
	require.True(t, installed)
	assert.Equal(t, evalSymlinks(t, dir), evalSymlinks(t, hook.Top))
	assert.NotEqual(t, evalSymlinks(t, workspace), evalSymlinks(t, hook.Top))
}

func evalSymlinks(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	require.NoError(t, err)
	return resolved
}

func TestReadGitRefreshHookOutsideARepositoryIsUnsupported(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	_, installed, err := ReadGitRefreshHook(t.Context(), t.TempDir())
	require.ErrorIs(t, err, types.ErrVCSUnsupported)
	assert.False(t, installed)
}

// IgnoreSources names the out-of-tree rule files: info/exclude from the common gitdir, so
// a linked worktree reports its main checkout's, and core.excludesFile or git's XDG default.
func TestGitIgnoreSources(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	r := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"})
	repo := r.Root()
	realRepo, err := filepath.EvalSymlinks(repo)
	require.NoError(t, err)
	ctx := t.Context()
	// The fixture pins core.excludesFile to the null device; this test is about git's
	// default.
	gitRun(t, repo, "config", "--unset", "core.excludesFile")

	got, err := gitVCS{}.IgnoreSources(ctx, repo)
	require.NoError(t, err)
	require.Len(t, got, 2)
	exclude, err := filepath.EvalSymlinks(filepath.Dir(got[0]))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(realRepo, ".git", "info"), exclude)
	assert.Equal(t, "exclude", filepath.Base(got[0]))
	assert.Equal(t, filepath.Join(home, "xdg", "git", "ignore"), got[1], "unset, git falls back to its XDG location")

	global := filepath.Join(home, "global-ignore")
	gitRun(t, repo, "config", "core.excludesFile", global)
	got, err = gitVCS{}.IgnoreSources(ctx, repo)
	require.NoError(t, err)
	assert.Equal(t, global, got[1])

	linked := r.AddWorktree("linked").Root()
	fromLinked, err := gitVCS{}.IgnoreSources(ctx, linked)
	require.NoError(t, err)
	exclude, err = filepath.EvalSymlinks(filepath.Dir(fromLinked[0]))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(realRepo, ".git", "info"), exclude, "a linked worktree shares its main checkout's exclude file")
}

// RegionsConfig moves with every funcname pattern the repository sets, and only with them.
func TestRegionsConfigFollowsDiffDriverPatterns(t *testing.T) {
	t.Parallel()

	r := testkit.NewRepository(t, map[string]string{".gitattributes": "*.go diff=golang\n", "a.go": "package a\n"})
	ctx := t.Context()
	read := func() string {
		got, err := gitVCS{}.RegionsConfig(ctx, r.Root())
		require.NoError(t, err)
		return got
	}

	defaults := read()
	assert.NotEmpty(t, defaults, "magus's own patterns are always there")
	r.Git("config", "user.name", "Someone Else")
	assert.Equal(t, defaults, read(), "other configuration")

	r.Git("config", "diff.golang.xfuncname", "^func .*$")
	xfuncname := read()
	assert.NotEqual(t, defaults, xfuncname)
	assert.Contains(t, xfuncname, "diff.golang.xfuncname=^func .*$")

	r.Git("config", "diff.custom.funcname", "^sub ")
	assert.NotEqual(t, xfuncname, read())
}

// RegionsConfig moves with the attribute files outside the tree that pick a file's diff
// driver: the repository's info/attributes and core.attributesFile.
func TestRegionsConfigFollowsAttributeFilesOutsideTheTree(t *testing.T) {
	t.Parallel()

	r := testkit.NewRepository(t, map[string]string{"a.go": "package a\n"})
	ctx := t.Context()
	read := func() string {
		got, err := gitVCS{}.RegionsConfig(ctx, r.Root())
		require.NoError(t, err)
		return got
	}

	global := filepath.Join(t.TempDir(), "attributes")
	r.Git("config", "core.attributesFile", global)
	before := read()

	require.NoError(t, os.MkdirAll(filepath.Join(r.Root(), ".git", "info"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(r.Root(), ".git", "info", "attributes"), []byte("*.go diff=golang\n"), 0o644))
	local := read()
	assert.NotEqual(t, before, local, "info/attributes")

	require.NoError(t, os.WriteFile(global, []byte("*.go diff=golang\n"), 0o644))
	written := read()
	assert.NotEqual(t, local, written, "core.attributesFile")
	require.NoError(t, os.WriteFile(global, []byte("*.go -diff\n"), 0o644))
	assert.NotEqual(t, written, read(), "an edit to core.attributesFile")
}

func untracked(context.Context, string, string) bool { return false }

// sentinelMagus writes an executable magus at dir that creates the returned path when run.
func sentinelMagus(t *testing.T, dir string) string {
	t.Helper()
	sentinel := filepath.Join(t.TempDir(), "ran")
	exe := filepath.Join(dir, "magus")
	require.NoError(t, os.WriteFile(exe, []byte(fmt.Sprintf(`#!/bin/sh
touch '%s'
`, sentinel)), 0o755))
	require.NoError(t, os.Chmod(exe, 0o755), "WriteFile keeps an existing file's mode")
	return sentinel
}

// A magus the branch commits is never probed or registered; an untracked build still wins.
func TestLocalDriverExeSkipsATrackedBinary(t *testing.T) {
	dir := t.TempDir()
	gitInitRepository(t, dir, map[string]string{"magus": "", "a.txt": "a\n"})
	sentinel := sentinelMagus(t, dir)

	require.NoError(t, gitVCS{}.InstallMergeDriver(t.Context(), dir, types.MergeDriverGlobs{Outputs: []string{"gen/**"}}))
	cfg, err := gitManagedConfig(t.Context(), dir)
	require.NoError(t, err)
	exe, _ := splitDriver(cfg[gitMergeDriverKey])

	assert.NoFileExists(t, sentinel, "the tracked binary ran")
	want, err := os.Executable()
	require.NoError(t, err)
	if path, err := exec.LookPath("magus"); err == nil && driverExeAnswers(t.Context(), path) {
		want = path
	}
	assert.Equal(t, want, exe, "PATH's magus or this process, never the committed one")
	assert.True(t, driverIsPreferredHere(t.Context(), dir, cfg[gitMergeDriverKey], gitTracks))

	gitRun(t, dir, "rm", "-q", "--cached", "magus")
	assert.Equal(t, filepath.Join(dir, "magus"), localDriverExe(t.Context(), dir, gitTracks))
}

func TestHookBodySkipsATrackedRelativeBinary(t *testing.T) {
	for name, body := range map[string]string{
		"refresh": gitHookBody("post-merge", "./magus job run sync-graph"),
		"drift":   gitDriftHookBody("post-commit", "./magus job run check-drift"),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			gitInitRepository(t, dir, map[string]string{"a.txt": "a\n"})
			sentinel := sentinelMagus(t, dir)
			runHookBody(t, dir, body)
			assert.FileExists(t, sentinel, "an untracked local build runs")

			require.NoError(t, os.Remove(sentinel))
			gitRun(t, dir, "add", "magus")
			gitRun(t, dir, "commit", "-q", "-m", "commit magus")
			stderr := runHookBody(t, dir, body)
			assert.NoFileExists(t, sentinel, "the committed binary ran")
			assert.Contains(t, stderr, "this branch commits ./magus, so the hook will not run it; run 'magus job run")
		})
	}
}

func runHookBody(t *testing.T, dir, body string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "sh", "-c", body)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Run(), stderr.String())
	return stderr.String()
}

func TestSkipTrackedBinaryGuardsOnlyARelativeBinary(t *testing.T) {
	assert.Equal(t, "magus job run x >/dev/null 2>&1 || true\n", gitHookBody("post-merge", "magus job run x"))
	assert.Equal(t, "/usr/bin/magus job run x >/dev/null 2>&1 || true\n", gitHookBody("post-merge", "/usr/bin/magus job run x"))
	assert.Equal(t, "if git ls-files --error-unmatch -- ./magus >/dev/null 2>&1; then echo \"magus: this branch commits ./magus, so the hook will not run it; run 'magus job run x' with your own build\" >&2; else ./magus job run x >/dev/null 2>&1 || true; fi\n",
		gitHookBody("post-merge", "./magus job run x"))
}

// A core.hooksPath outside the repository would run magus in every repository sharing it.
func TestHookInstallRefusesASharedHooksPath(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	shared := t.TempDir()
	gitRun(t, dir, "config", "core.hooksPath", shared)
	_, err := gitVCS{}.InstallRefreshHook(t.Context(), dir, "magus job run sync-graph")
	require.ErrorContains(t, err, fmt.Sprintf("vcs: core.hooksPath is %s, which other repositories share", shared))
	assert.ErrorContains(t, err, "rerun magus init --vcs git")
	assert.NoFileExists(t, filepath.Join(shared, "post-checkout"))

	gitRun(t, dir, "config", "core.hooksPath", ".githooks")
	installed, err := gitVCS{}.InstallRefreshHook(t.Context(), dir, "magus job run sync-graph")
	require.NoError(t, err)
	assert.NotEmpty(t, installed)
	assert.FileExists(t, filepath.Join(dir, ".githooks", "post-checkout"))
}

func TestReadGitDriftHook(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	_, installed, err := ReadGitDriftHook(t.Context(), dir)
	require.NoError(t, err)
	assert.False(t, installed, "no drift section yet")

	for _, command := range []string{"./magus job run check-drift", "magus job run check-drift"} {
		_, err = gitVCS{}.InstallDriftHook(t.Context(), dir, command)
		require.NoError(t, err)
		got, installed, err := ReadGitDriftHook(t.Context(), dir)
		require.NoError(t, err)
		assert.True(t, installed)
		assert.Equal(t, command, got)
	}

	_, _, err = ReadGitDriftHook(t.Context(), t.TempDir())
	assert.ErrorIs(t, err, types.ErrVCSUnsupported)
}

// A path staged and then edited again still has something to stage, so it is not staged.
func TestGitStagedFiles(t *testing.T) {
	repo := testkit.NewRepository(t, nil)
	repo.Write("whole.txt", "a")
	repo.Write("partial.txt", "a")
	repo.Write("unstaged.txt", "a")
	repo.Commit("seed", nil)

	repo.Write("whole.txt", "b")
	repo.Write("partial.txt", "b")
	repo.Write("unstaged.txt", "b")
	repo.Write("new.txt", "b")
	repo.Git("add", "whole.txt", "partial.txt")
	repo.Write("partial.txt", "c")

	got, err := gitVCS{}.StagedFiles(context.Background(), repo.Root())
	require.NoError(t, err)
	assert.Equal(t, []string{"whole.txt"}, got)
}

func TestCreateCheckoutReusesABranchAtTheRevision(t *testing.T) {
	dir := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"}).Root()
	g := gitVCS{}
	ctx := t.Context()
	first := filepath.Join(t.TempDir(), "first")
	require.NoError(t, g.CreateCheckout(ctx, dir, first, "HEAD", "job-branch"))
	require.NoError(t, g.RemoveCheckout(ctx, dir, first))

	second := filepath.Join(t.TempDir(), "second")
	require.NoError(t, g.CreateCheckout(ctx, dir, second, "HEAD", "job-branch"), "a branch still at the revision is reused")
	branch, err := gitOutput(ctx, second, gitOpts{}, "rev-parse", "--abbrev-ref", "HEAD")
	require.NoError(t, err)
	assert.Equal(t, "job-branch", branch)
	require.NoError(t, g.RemoveCheckout(ctx, dir, second))

	third := filepath.Join(t.TempDir(), "third")
	require.NoError(t, g.CreateCheckout(ctx, dir, third, "HEAD", "job-branch"))
	_, err = gitOutput(ctx, third, gitOpts{}, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--allow-empty", "-m", "work")
	require.NoError(t, err)
	require.NoError(t, g.RemoveCheckout(ctx, dir, third))

	fourth := filepath.Join(t.TempDir(), "fourth")
	err = g.CreateCheckout(ctx, dir, fourth, "HEAD", "job-branch")
	require.ErrorContains(t, err, "would strand them", "a branch holding commits past the revision is never reused")
}

// AttrsSpaceSuite builds a repository only in the test that installs into it.
type AttrsSpaceSuite struct {
	suite.Suite
}

func TestAttrsSpaceSuite(t *testing.T) { suite.Run(t, new(AttrsSpaceSuite)) }

func (s *AttrsSpaceSuite) attr(dir, name, path string) string {
	out, err := exec.Command("git", "-C", dir, "check-attr", name, "--", path).Output()
	s.Require().NoError(err)
	return strings.TrimSpace(string(out))
}

func (s *AttrsSpaceSuite) TestPatternWithASpaceIsQuoted() {
	body := gitAttrsBody(types.MergeDriverGlobs{Outputs: []string{"docs/reference/config *.md"}})

	s.Contains(body, "\"docs/reference/config *.md\" merge=magus linguist-generated\n")
}

func (s *AttrsSpaceSuite) TestPatternWithoutASpaceStaysBare() {
	body := gitAttrsBody(types.MergeDriverGlobs{Outputs: []string{"docs/reference/config.md"}})

	s.Contains(body, "\ndocs/reference/config.md merge=magus linguist-generated\n")
}

func (s *AttrsSpaceSuite) TestGitMatchesAQuotedPatternAndCheckPasses() {
	dir := testkit.NewRepository(s.T(), map[string]string{"a.txt": "a\n"}).Root()
	globs := types.MergeDriverGlobs{Outputs: []string{"docs/reference/config *.md"}}
	s.Require().NoError(gitVCS{}.InstallMergeDriver(s.T().Context(), dir, globs))

	got := s.attr(dir, "merge", "docs/reference/config x.md")
	ok, err := gitVCS{}.CheckMergeDriver(s.T().Context(), dir)

	s.Equal("docs/reference/config x.md: merge: magus", got)
	s.Require().NoError(err)
	s.True(ok)
	_, statErr := os.Stat(filepath.Join(dir, ".gitattributes"))
	s.NoError(statErr)
}

type GitCancelSuite struct{ suite.Suite }

func TestGitCancelSuite(t *testing.T) { suite.Run(t, new(GitCancelSuite)) }

// TestACancelledMergeLeavesNoDriverTempFiles pins that a merge cut off
// while its driver runs returns at the deadline and still leaves no
// .merge_file_* copies. The stop hook's merged check cancels it this way.
func (s *GitCancelSuite) TestACancelledMergeLeavesNoDriverTempFiles() {
	t := s.T()
	dir := testkit.NewRepository(t, map[string]string{"f.txt": "base\n", ".gitattributes": "f.txt merge=slow\n"}).Root()
	gitRun(t, dir, "config", "merge.slow.driver", "sleep 3")
	base := gitTestOutput(t, dir, "rev-parse", "HEAD")
	writeRepositoryFile(t, dir, "f.txt", "ours\n")
	gitRun(t, dir, "commit", "-q", "-am", "ours")
	ours := gitTestOutput(t, dir, "rev-parse", "HEAD")
	gitRun(t, dir, "checkout", "-q", base)
	writeRepositoryFile(t, dir, "f.txt", "theirs\n")
	gitRun(t, dir, "commit", "-q", "-am", "theirs")
	theirs := gitTestOutput(t, dir, "rev-parse", "HEAD")

	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := gitVCS{}.MergeTrees(ctx, dir, types.TreeMerge{Ours: ours, Theirs: theirs})
	s.Require().ErrorIs(err, context.DeadlineExceeded)
	s.Less(time.Since(start), 2*time.Second, "the caller does not wait out the driver")

	s.Eventually(func() bool {
		leaked, err := filepath.Glob(filepath.Join(dir, ".merge_file_*"))
		return err == nil && len(leaked) == 0
	}, 15*time.Second, 100*time.Millisecond, "git removes the driver's copies once it finishes")
}

type gitOperationCommandsSuite struct{ suite.Suite }

func TestGitOperationCommands(t *testing.T) { suite.Run(t, new(gitOperationCommandsSuite)) }

func (s *gitOperationCommandsSuite) TestEveryStoppedOperationContinuesUnderItsOwnName() {
	cmds, stops := gitVCS{}.OperationCommands()
	s.True(stops)
	s.Contains(cmds, types.OperationCommand{Op: types.OperationRebase, Step: types.OperationContinue, Argv: []string{"git", "rebase", "--continue"}})
	s.Contains(cmds, types.OperationCommand{Op: types.OperationCherryPick, Step: types.OperationSkip, Argv: []string{"git", "cherry-pick", "--skip"}})
	s.Contains(cmds, types.OperationCommand{Op: types.OperationRevert, Step: types.OperationAbort, Argv: []string{"git", "revert", "--abort"}})
}

func (s *gitOperationCommandsSuite) TestAMergeHasNoSkip() {
	cmds, _ := gitVCS{}.OperationCommands()
	s.NotContains(cmds, types.OperationCommand{Op: types.OperationMerge, Step: types.OperationSkip, Argv: []string{"git", "merge", "--skip"}})
	s.Contains(cmds, types.OperationCommand{Op: types.OperationMerge, Step: types.OperationContinue, Argv: []string{"git", "merge", "--continue"}})
}

func (s *gitOperationCommandsSuite) TestTheTipIsAmended() {
	cmd, ok := gitVCS{}.FoldCommand("abc1234", true)
	s.True(ok)
	s.Equal("git commit --amend --no-edit", cmd)
}

func (s *gitOperationCommandsSuite) TestACommitBelowTheTipTakesAFixup() {
	cmd, ok := gitVCS{}.FoldCommand("abc1234", false)
	s.True(ok)
	s.Equal("git commit --fixup=abc1234 && GIT_SEQUENCE_EDITOR=true git rebase -i --autosquash abc1234^", cmd)
}
