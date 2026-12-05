package std

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs/source"
)

// The vcs accessors had no direct unit coverage at all: they were exercised only through
// interp integration tests, which run with a workspace on the context and a real checkout
// under the process cwd. That left the branch that matters least tested and most recently
// changed: what happens when there is NO VCS to ask.
//
// These pin the contract that replaced the empty-string sentinels: outside a checkout every
// accessor RAISES rather than handing back "", because "" is a value a branch name or a
// subject line can legitimately hold, and a caller that forgot to test for it would
// interpolate an empty commit into a version string with nothing to surface it.
//
// Note what "outside a checkout" means here, because it is not what it looks like:
// resolveVCS picks a DRIVER (git is on PATH), so it resolves even in a bare temp dir, and
// it is the git command that then fails. The v == nil branch needs git itself to be absent.
// So these run against a real driver failing on a non-repo, which is the path a user
// actually hits: building from a release tarball or a container context.

// chdirOutsideAnyRepository moves the process into a bare temp dir for the duration of the test,
// so nothing resolves a VCS by walking up from the magus checkout the tests run in.
func chdirOutsideAnyRepository(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
}

func TestVcsAccessorsRaiseWithNoVCS(t *testing.T) {
	chdirOutsideAnyRepository(t)
	ctx := context.Background()

	for name, call := range map[string]func() (string, error){
		"ref": func() (string, error) {
			ref, err := VCSRef(ctx, "")
			assert.Nil(t, ref, "no VCS is an error, not a checkout that names no ref")
			return "", err
		},
		"describe": func() (string, error) { return VCSDescribe(ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			v, err := call()
			require.Error(t, err, "an unavailable value must raise, not return \"\"")
			assert.Empty(t, v, "the zero value still comes back alongside the error")
			assert.Contains(t, err.Error(), "git",
				"the message must name the VCS it failed to read, not just fail")
		})
	}
}

// TestVcsCommitRaisesWithNoVCS covers the record-returning accessor. Its docs used to tell
// callers to test a FIELD (c.date == "") to discover there was no commit, which is the
// same sentinel problem one level in.
func TestVcsCommitRaisesWithNoVCS(t *testing.T) {
	chdirOutsideAnyRepository(t)

	c, err := VCSCommit(context.Background(), "")
	require.Error(t, err)
	assert.Empty(t, c.ID, "no half-populated record to sniff")
	assert.Contains(t, err.Error(), "git")
}

// TestVcsHistoryRaisesWithNoVCS: an empty history and an unreadable one are different
// answers, and only one of them means "this project has no commits".
func TestVcsHistoryRaisesWithNoVCS(t *testing.T) {
	chdirOutsideAnyRepository(t)

	got, err := VCSHistory(context.Background(), 5, nil, false)
	require.Error(t, err)
	assert.Nil(t, got)
}

// TestVcsHistoryPassesPathsAndLimitThrough runs a real git repository: the query reaches
// the driver whole, so paths narrow both the commits and their files, and limit 0 is
// every commit rather than none.
func TestVcsHistoryPassesPathsAndLimitThrough(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"docs/a.md": "docs/a.md", "other.txt": "other.txt"})
	dir := repo.Root()
	repo.Git("commit", "-q", "--amend", "-m", "both")
	repo.Commit("outside", map[string]string{"other.txt.2": "other.txt.2"})

	got, err := VCSHistory(WithCurrentWorkingDirectory(context.Background(), dir), 0, []string{"docs"}, true)
	require.NoError(t, err)
	require.Len(t, got, 1)
	// The revision's identity, author, date and parents are git's to stamp, not this test's to pin.
	assert.Equal(t, types.Commit{
		ID: got[0].ID, Short: got[0].Short, Author: got[0].Author, Date: got[0].Date, Parents: got[0].Parents,
		Subject: "both", Files: []string{"docs/a.md"},
	}, got[0])

	all, err := VCSHistory(WithCurrentWorkingDirectory(context.Background(), dir), 0, nil, false)
	require.NoError(t, err)
	assert.Len(t, all, 2)
}

// A detached checkout names no ref, and says so with null: "" and "HEAD" both read as a
// branch to a caller that does not know git.
func TestVcsRefIsNullOnADetachedCheckout(t *testing.T) {
	repo := testkit.NewRepository(t, nil)
	ctx := WithCurrentWorkingDirectory(context.Background(), repo.Root())

	ref, err := VCSRef(ctx, "")
	require.NoError(t, err)
	require.NotNil(t, ref)
	assert.Equal(t, "main", *ref)

	repo.Git("switch", "-q", "--detach")
	ref, err = VCSRef(ctx, "")
	require.NoError(t, err)
	assert.Nil(t, ref)
}

// gitTopicRepository makes dir a git repository whose branch topic adds file on top of main.
func gitTopicRepository(t *testing.T, topic, file string) *testkit.Repo {
	t.Helper()
	repo := testkit.NewRepository(t, nil)
	repo.Git("switch", "-q", "-c", topic)
	repo.Commit("add "+file, map[string]string{file: file})
	return repo
}

// A dir argument reads the repository holding it, not the one holding the cwd: a guard
// rule runs in the hook process's checkout while the caller pushes from its own.
func TestVcsDirArgumentsReadTheRepositoryHoldingDir(t *testing.T) {
	hookRepo := gitTopicRepository(t, "alpha", "a.txt")
	callerRepo := gitTopicRepository(t, "beta", "b.txt")
	hook, caller := hookRepo.Root(), callerRepo.Root()
	relative, err := filepath.Rel(hook, caller)
	require.NoError(t, err)
	ctx := WithCurrentWorkingDirectory(context.Background(), hook)

	for name, dir := range map[string]string{"absolute": caller, "relative to the cwd": relative} {
		t.Run(name, func(t *testing.T) {
			ref, err := VCSRef(ctx, dir)
			require.NoError(t, err)
			require.NotNil(t, ref)
			assert.Equal(t, "beta", *ref)

			files, err := VCSChangedFiles(ctx, "main", dir)
			require.NoError(t, err)
			require.Len(t, files, 1)
			assert.Equal(t, "b.txt", files[0].Value)
			assert.Equal(t, canonical(t, caller), canonical(t, files[0].Base))

			regions, err := VCSRegions(ctx, "main", dir)
			require.NoError(t, err)
			require.Len(t, regions, 1)
			assert.Equal(t, "b.txt", regions[0].File.Path)
		})
	}

	ref, err := VCSRef(ctx, "")
	require.NoError(t, err)
	require.NotNil(t, ref)
	assert.Equal(t, "alpha", *ref, "no dir still reads the cwd's repository")
	files, err := VCSChangedFiles(ctx, "main", "")
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, "a.txt", files[0].Value)
}

// dirBackend builds, for one VCS, a repository whose named ref "topic" adds b.txt on top of
// a first revision that parent names.
type dirBackend struct {
	name, bin, parent, base string
	init                    func(t *testing.T, dir string)
}

func dirBackends() []dirBackend {
	run := func(t *testing.T, dir, bin string, args ...string) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s %v: %s", bin, args, out)
	}
	write := func(t *testing.T, dir, name string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644))
	}
	return []dirBackend{
		{"git", "git", "HEAD~1", "origin/main", func(t *testing.T, dir string) {
			run(t, dir, "git", "init", "-q", "-b", "main")
			write(t, dir, "a.txt")
			run(t, dir, "git", "add", ".")
			run(t, dir, "git", "commit", "-qm", "a")
			run(t, dir, "git", "switch", "-q", "-c", "topic")
			write(t, dir, "b.txt")
			run(t, dir, "git", "add", ".")
			run(t, dir, "git", "commit", "-qm", "b")
		}},
		{"hg", "hg", ".^", "default", func(t *testing.T, dir string) {
			run(t, dir, "hg", "init")
			write(t, dir, "a.txt")
			run(t, dir, "hg", "commit", "-qAm", "a", "-u", "test")
			run(t, dir, "hg", "branch", "-q", "topic")
			write(t, dir, "b.txt")
			run(t, dir, "hg", "commit", "-qAm", "b", "-u", "test")
		}},
		{"sl", "sl", ".^", "remote/main", func(t *testing.T, dir string) {
			run(t, dir, "sl", "init", ".")
			require.NoError(t, os.WriteFile(filepath.Join(dir, ".sl", "config"),
				[]byte("[ui]\nusername = Magus Test <magus@example.com>\n"), 0o644))
			write(t, dir, "a.txt")
			run(t, dir, "sl", "commit", "-qAm", "a")
			run(t, dir, "sl", "bookmark", "topic")
			write(t, dir, "b.txt")
			run(t, dir, "sl", "commit", "-qAm", "b")
		}},
		{"jj", "jj", "@-", "trunk()", func(t *testing.T, dir string) {
			run(t, dir, "jj", "git", "init")
			write(t, dir, "a.txt")
			run(t, dir, "jj", "commit", "-m", "a")
			write(t, dir, "b.txt")
			run(t, dir, "jj", "describe", "-m", "b")
			run(t, dir, "jj", "bookmark", "create", "topic", "-r", "@")
		}},
	}
}

// Every backend honors dir: from a cwd in a git repository, a dir in another VCS's
// repository answers with that VCS's ref, changed files and default base. A backend whose
// binary is absent skips.
func TestVcsDirReadsEachBackendsRepository(t *testing.T) {
	for _, kv := range [][2]string{
		{"GIT_AUTHOR_NAME", "t"}, {"GIT_AUTHOR_EMAIL", "t@t"},
		{"GIT_COMMITTER_NAME", "t"}, {"GIT_COMMITTER_EMAIL", "t@t"},
		{"HGRCPATH", os.DevNull}, {"JJ_USER", "t"}, {"JJ_EMAIL", "t@t"},
		{"MAGUS_VCS_NAME", ""}, {"MAGUS_VCS_BASE_REF", ""},
	} {
		t.Setenv(kv[0], kv[1])
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	hook := gitTopicRepository(t, "alpha", "a.txt").Root()
	ctx := WithCurrentWorkingDirectory(context.Background(), hook)
	for _, b := range dirBackends() {
		t.Run(b.name, func(t *testing.T) {
			if _, err := exec.LookPath(b.bin); err != nil {
				t.Skipf("%s not available", b.bin)
			}
			t.Setenv(fmt.Sprintf("MAGUS_VCS_%s_BASE_REF", strings.ToUpper(b.name)), "")
			dir := filepath.Join(t.TempDir(), b.name)
			require.NoError(t, os.Mkdir(dir, 0o755))
			b.init(t, dir)

			ref, err := VCSRef(ctx, dir)
			require.NoError(t, err)
			require.NotNil(t, ref)
			assert.Equal(t, "topic", *ref)

			files, err := VCSChangedFiles(ctx, b.parent, dir)
			require.NoError(t, err)
			require.Len(t, files, 1)
			assert.Equal(t, "b.txt", files[0].Value)

			base, err := VCSBase(ctx, dir)
			require.NoError(t, err)
			assert.Equal(t, b.base, base)
		})
	}
}

// A dir that does not exist raises instead of falling back to the cwd's repository, which
// would answer for a checkout the caller did not name.
func TestVcsDirArgumentsRaiseForAMissingDir(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	ctx := WithCurrentWorkingDirectory(context.Background(), t.TempDir())
	missing := filepath.Join(t.TempDir(), "gone")

	ref, err := VCSRef(ctx, missing)
	require.ErrorContains(t, err, "vcs.ref: dir")
	assert.Nil(t, ref)
	files, err := VCSChangedFiles(ctx, "", missing)
	require.ErrorContains(t, err, "vcs.changedFiles: dir")
	assert.Nil(t, files)
	regions, err := VCSRegions(ctx, "", missing)
	require.ErrorContains(t, err, "vcs.regions: dir")
	assert.Nil(t, regions)
	base, err := VCSBase(ctx, missing)
	require.ErrorContains(t, err, "vcs.base: dir")
	assert.Empty(t, base)
	_, err = VCSBase(ctx, "")
	require.NoError(t, err, "with no dir, base never raises")
}

func canonical(t *testing.T, dir string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	return resolved
}

// A repository's first commit is made on an unborn branch.
// vcs\ref raises there.
func TestVcsRefRaisesOnAnUnbornBranch(t *testing.T) {
	repo := testkit.NewRepository(t, nil)
	repo.Git("update-ref", "-d", "refs/heads/main")

	ref, err := VCSRef(WithCurrentWorkingDirectory(context.Background(), repo.Root()), "")
	require.Error(t, err)
	assert.Nil(t, ref)
}

// TestVcsIsDirtyRaisesWhenTheProbeFails is the most important one here. is_dirty is the
// drift-gate primitive (a generate target asks it "did my output change?"), and it used to
// answer false when the git status probe FAILED. That is a gate reporting clean after a
// check that never ran, which is the one thing a gate must never do quietly.
//
// The v == nil case (no git at all) still returns false, deliberately: that is a known
// state which genuinely answers the question. Only a failed probe raises.
func TestVcsIsDirtyRaisesWhenTheProbeFails(t *testing.T) {
	chdirOutsideAnyRepository(t)

	_, err := VCSIsDirty(context.Background(), nil)
	require.Error(t, err, "a failed status probe must not read as a clean tree")
	assert.Contains(t, err.Error(), "status")
}

// A git that dies reading its configuration names the file only on stderr, so MGS3002
// has to carry that text: under landlock it was an unreadable ~/.gitconfig, and the
// message said only "read git status". A directory fails the same way, with the same
// "unable to access" warning, and needs no landlock: git skips a file that access(2)
// already calls unreadable, which landlock's denial of open(2) never is.
func TestVcsIsDirtySaysWhyGitFailed(t *testing.T) {
	t.Chdir(testkit.NewRepository(t, nil).Root())
	unreadable := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", unreadable)

	_, err := VCSIsDirty(context.Background(), nil)
	require.ErrorIs(t, err, types.VCSUnavailable)
	assert.Contains(t, err.Error(), unreadable)
}

// TestVcsNameNeverRaises: name is the detection half of the pair and must stay answerable
// without a catch, the same split as os.env and os.lookupEnv, and what lets the accessors
// above afford to raise.
//
// It reports the resolved DRIVER, so in this bare temp dir it is still "git": the driver
// resolved, the repository is what is missing. Asking it whether a directory is a checkout
// would be a different question, and this is not it.
func TestVcsNameNeverRaises(t *testing.T) {
	chdirOutsideAnyRepository(t)

	_, err := VCSName(context.Background())
	require.NoError(t, err, "detection must never raise; that is its whole job")
}

// TestResolveVCSDoesNotCacheAnError pins that a failed vcs.Resolve (here: an
// unresolvable explicit VCS name from a misconfigured MAGUS_VCS_NAME) is not
// remembered as "no VCS" for the cwd. resolveVCS keys its cache on cwd alone, so
// before the fix the first call's error still set vcsCwdKey, and every later call
// for the same cwd short-circuited to the stale (nil, "") even after whatever
// caused the failure was gone.
func TestResolveVCSDoesNotCacheAnError(t *testing.T) {
	chdirOutsideAnyRepository(t)
	ctx := context.Background()

	t.Setenv("MAGUS_VCS_NAME", "totally-bogus-vcs-name")
	v, base := resolveVCS(ctx)
	require.Nil(t, v, "an unknown explicit VCS name must not resolve a driver")
	assert.Empty(t, base)

	// Clear the bad name; the SAME cwd must resolve normally now (git, per
	// TestVcsNameNeverRaises' note that resolution succeeds even in a bare temp
	// dir). Before the fix this returned the poisoned cached (nil, "") forever.
	t.Setenv("MAGUS_VCS_NAME", "")
	v, _ = resolveVCS(ctx)
	assert.NotNil(t, v, "a transient resolve error must not be cached as \"no VCS\" for this cwd")
}

func TestOsWhichRaisesForAMissingCommand(t *testing.T) {
	ctx := context.Background()

	t.Run("resolves a real command", func(t *testing.T) {
		got, err := ProcWhich(ctx, "sh")
		require.NoError(t, err)
		assert.NotEmpty(t, got)
	})

	t.Run("raises for a missing one", func(t *testing.T) {
		// Previously "", so a caller that skipped the equality check passed the empty
		// string straight into an exec or a path join.
		got, err := ProcWhich(ctx, "definitely-no-such-cmd-zzz")
		require.Error(t, err)
		assert.Empty(t, got)
		assert.Contains(t, err.Error(), "not on PATH")
	})
}

func TestFsExistsDistinguishesAbsenceFromDenial(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	t.Run("reports a real file", func(t *testing.T) {
		p := dir + "/present.txt"
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o644))
		got, err := FsExists(ctx, p)
		require.NoError(t, err)
		assert.True(t, got)
	})

	t.Run("absence is false, not an error", func(t *testing.T) {
		// The distinction the sandbox change turns on: genuinely absent still answers
		// the question, so it stays a plain false. Only a DENIED path raises, because
		// then the question was never answered at all.
		got, err := FsExists(ctx, dir+"/definitely-absent.txt")
		require.NoError(t, err)
		assert.False(t, got)
	})
}

// The per-backend prefix stripping lives in the drivers, where each one knows its own format
// instead of being keyed on its NAME: a switch on the name silently gives any backend
// outside it git's parsing. vcs.TestParityDirtyFilesReturnsPaths pins the rule against every
// real binary; there is nothing for std to strip.

// vcs.regions is the job footprint handed to scripts, so it must name the declaration a new
// function adds as itself, which a hunk header gets wrong.
func TestVcsRegionsNamesEachChangedDeclaration(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{
		".gitattributes": "*.go diff=golang\n",
		"a.go":           "package a\n\nfunc One() int {\n\treturn 1\n}\n",
	})
	repo.Write("a.go", "package a\n\nfunc One() int {\n\treturn 2\n}\n\nfunc Two() int {\n\treturn One()\n}\n")

	got, err := VCSRegions(WithCurrentWorkingDirectory(context.Background(), repo.Root()), "main", "")
	require.NoError(t, err)
	var placed []string
	for _, r := range got {
		placed = append(placed, fmt.Sprintf("%s %s %d-%d %s", r.File.Path, r.Side, r.Lines[0], r.Lines[1], r.Declaration))
	}
	assert.Equal(t, []string{
		"a.go old 4-4 func One() int {",
		"a.go new 4-6 func One() int {",
		"a.go new 7-8 func Two() int {",
	}, placed)
}

func TestVcsCommitsRaisesWithNoVCS(t *testing.T) {
	chdirOutsideAnyRepository(t)

	got, err := VCSCommits(context.Background(), "", "")
	require.Error(t, err)
	assert.Nil(t, got)
}

func TestVcsCommitsListsWhatTheBranchAddsWithBodies(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"a.txt": "a"})
	repo.Git("checkout", "-q", "-b", "topic")
	repo.Commit("first", map[string]string{"b.txt": "b"})
	repo.Git("commit", "-q", "--allow-empty", "-m", "second", "-m", "a body line")

	got, err := VCSCommits(WithCurrentWorkingDirectory(context.Background(), repo.Root()), "main", "")
	require.NoError(t, err)
	var seen []string
	for _, c := range got {
		seen = append(seen, fmt.Sprintf("%s|%s", c.Subject, strings.TrimSpace(c.Body)))
	}
	assert.Equal(t, []string{"second|a body line", "first|"}, seen)
}

// vcs.cmd asks the lease gate before it runs anything, with the directory the command
// would run in, so a worker cannot reach past lease-vcs through the escape hatch. Not
// parallel: the job store resolves the per-repository state directory from the environment.
func TestVcsCmdAsksTheLeaseGate(t *testing.T) {
	testkit.Isolate(t)
	dir := testkit.NewRepository(t, nil).Root()

	ws := types.WithWorkspace(WithCurrentWorkingDirectory(t.Context(), dir), &ledgerWorkspace{cacheDir: t.TempDir(), root: dir})
	_, err := MagusPutJob(ws, "worker", job.Put{Agent: job.Instructed("ship it"), State: new(job.StateRunning), ReadOnly: new(true)})
	require.NoError(t, err)
	var asked []string
	refusal := errors.New("lease-vcs: refused")
	var gitEnv []string
	withVCSLeaseGate(t, func(_ context.Context, row job.Job, backend string, args []string, at string, env []string) error {
		asked = append(asked, fmt.Sprintf("%s %s %s %s", row.ID, backend, strings.Join(args, " "), at))
		for _, kv := range env {
			if strings.HasPrefix(kv, "GIT_DIR=") || strings.HasPrefix(kv, "GIT_INDEX_FILE=") {
				gitEnv = append(gitEnv, kv)
			}
		}
		return refusal
	})

	_, err = VCSCommand(leased(t, ws, "worker"), []string{"push", "origin", "main"}, types.VCSCommandOptions{Quiet: true})
	require.ErrorIs(t, err, refusal)
	assert.Equal(t, []string{"worker git push origin main " + dir}, asked)

	res, err := VCSCommand(ws, []string{"status", "--porcelain"}, types.VCSCommandOptions{Quiet: true})
	require.NoError(t, err, "no acting lease, so the gate is not asked")
	assert.True(t, res.OK)
	assert.Len(t, asked, 1)

	gitEnv = nil
	t.Setenv("GIT_INDEX_FILE", "/from/the/process")
	err = OsWithEnv(leased(t, ws, "worker"), map[string]string{"GIT_DIR": "/from/with_env"},
		cbFunc(func(ctx context.Context) error {
			_, err := VCSCommand(ctx, []string{"commit", "-m", "x"}, types.VCSCommandOptions{Quiet: true})
			return err
		}))
	require.ErrorIs(t, err, refusal)
	assert.Equal(t, []string{"GIT_INDEX_FILE=/from/the/process", "GIT_DIR=/from/with_env"}, gitEnv,
		"the gate reads the environment the child starts with: the process's, then os\\with_env's")
}

// A hung `git worktree remove` is what the reclaim chunk's deadline has to cut off: a fake
// git that sleeps stands in for it.
func TestVcsCmdTimeoutCutsOffAHungBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake git is a shell script")
	}
	root := testkit.NewRepository(t, nil).Root()
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nexec sleep 30\n"), 0o755))
	t.Setenv("PATH", strings.Join([]string{bin, os.Getenv("PATH")}, string(os.PathListSeparator)))

	start := time.Now()
	_, err := VCSCommand(WithCurrentWorkingDirectory(t.Context(), root), []string{"worktree", "remove", "wt"},
		types.VCSCommandOptions{Quiet: true, AllowFailure: true, TimeoutMs: 300})
	require.ErrorContains(t, err, "killed after its 300ms timeoutMs")
	assert.Less(t, time.Since(start), 10*time.Second, "the hung git was killed, not waited out")
}

// declinesIgnoredFiles is a driver whose backend declines IgnoredFileReporter.
type declinesIgnoredFiles struct{ types.VCSDriver }

func (declinesIgnoredFiles) Name() string { return "fake" }

func (declinesIgnoredFiles) IgnoredFiles(context.Context, string, []string) ([]string, error) {
	return nil, &types.VCSUnsupportedError{VCS: "fake", Capability: types.CapIgnoredFileReporter}
}

func TestVcsIgnoredFilesReturnsWhatTheRulesCover(t *testing.T) {
	root := testkit.NewRepository(t, nil).Root()
	require.NoError(t, os.WriteFile(filepath.Join(root, ".gitignore"), []byte("installed/\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "installed"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "installed", "a.js"), nil, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "kept.txt"), nil, 0o644))
	ctx := WithCurrentWorkingDirectory(t.Context(), t.TempDir())

	got, err := VCSIgnoredFiles(ctx, []string{"installed", "kept.txt"}, root)
	require.NoError(t, err)
	assert.Equal(t, []string{"installed"}, got)
}

func TestVcsIgnoredFilesRaisesForABackendThatDeclines(t *testing.T) {
	got, err := ignoredFiles(t.Context(), declinesIgnoredFiles{}, "", []string{"a"})
	require.Error(t, err, "an empty answer would read as nothing being ignored")
	assert.Nil(t, got)
	var unsupported *types.VCSUnsupportedError
	require.ErrorAs(t, err, &unsupported)
	assert.Equal(t, types.CapIgnoredFileReporter, unsupported.Capability)
}

func TestVcsIgnoredFilesRaisesForAMissingDir(t *testing.T) {
	ctx := WithCurrentWorkingDirectory(t.Context(), t.TempDir())

	got, err := VCSIgnoredFiles(ctx, []string{"a"}, filepath.Join(t.TempDir(), "gone"))
	require.ErrorContains(t, err, "vcs.ignoredFiles: dir")
	assert.Nil(t, got)
}

// fetchCall is one call the stubbed fetch received.
type fetchCall struct {
	url, ref, dir string
}

type VCSFetchSuite struct {
	suite.Suite
	commit string
	calls  []fetchCall
}

func TestVCSFetchSuite(t *testing.T) { suite.Run(t, new(VCSFetchSuite)) }

func (s *VCSFetchSuite) SetupTest() {
	s.commit = strings.Repeat("a", 40)
	s.calls = nil
}

// stubFetch records each call in place of a fetch, since the real one speaks only https.
// It answers with the ref as the commit id, or a fixed id for a ref that is not one.
func (s *VCSFetchSuite) stubFetch() {
	fetch := fetchSource
	s.T().Cleanup(func() { fetchSource = fetch })
	fetchSource = func(_ context.Context, url, ref, dir string) (types.Commit, error) {
		s.calls = append(s.calls, fetchCall{url: url, ref: ref, dir: dir})
		if source.IsCommitID(ref) {
			return types.Commit{ID: ref}, nil
		}
		return types.Commit{ID: strings.Repeat("b", 40)}, nil
	}
}

func (s *VCSFetchSuite) update() context.Context {
	return types.WithCharms(context.Background(), []string{types.CharmUpdate})
}

func (s *VCSFetchSuite) out() string { return filepath.Join(s.T().TempDir(), "out") }

// fetch calls VCSFetch, which never raises: a failure is the Result's error.
func (s *VCSFetchSuite) fetch(ctx context.Context, url, ref, dir string) types.Result[types.Commit] {
	res, err := VCSFetch(ctx, url, ref, dir)
	s.Require().NoError(err)
	return res
}

func (s *VCSFetchSuite) requireFailure(res types.Result[types.Commit], want string) {
	s.Require().NotNil(res.Error, "the call succeeded")
	s.Contains(res.Error.Message, want)
	s.Empty(res.Value.ID)
}

func (s *VCSFetchSuite) TestFetchesACommitIDIntoDirUnderTheTargetsDirectory() {
	s.stubFetch()
	cwd := s.T().TempDir()
	ctx := WithCurrentWorkingDirectory(context.Background(), cwd)

	res := s.fetch(ctx, "https://example.invalid/llama.cpp.git", s.commit, "third_party/llama.cpp")

	s.Require().Nil(res.Error)
	s.Equal(s.commit, res.Value.ID)
	s.Equal([]fetchCall{{
		url: "https://example.invalid/llama.cpp.git",
		ref: s.commit,
		dir: filepath.Join(cwd, "third_party", "llama.cpp"),
	}}, s.calls)
}

func (s *VCSFetchSuite) TestRefusesABranchWithoutTheUpdateCharm() {
	s.stubFetch()

	res := s.fetch(context.Background(), "https://example.invalid/repo.git", "refs/heads/master", s.out())

	s.requireFailure(res, "vcs.fetch: refs/heads/master names a ref, which can move")
	s.requireFailure(res, "update charm")
	s.Empty(s.calls, "the fetch ran without the charm")
}

func (s *VCSFetchSuite) TestRefusesATagWithoutTheUpdateCharm() {
	s.stubFetch()

	res := s.fetch(context.Background(), "https://example.invalid/repo.git", "refs/tags/b12977", s.out())

	s.requireFailure(res, "update charm")
	s.Empty(s.calls)
}

func (s *VCSFetchSuite) TestRefusesHEADWithoutTheUpdateCharm() {
	s.stubFetch()

	res := s.fetch(context.Background(), "https://example.invalid/repo.git", "HEAD", s.out())

	s.requireFailure(res, "update charm")
	s.Empty(s.calls)
}

func (s *VCSFetchSuite) TestFetchesATagUnderTheUpdateCharm() {
	s.stubFetch()

	res := s.fetch(s.update(), "https://example.invalid/repo.git", "refs/tags/b12977", s.out())

	s.Require().Nil(res.Error)
	s.Equal(strings.Repeat("b", 40), res.Value.ID, "the commit the tag named, for the caller to pin")
	s.Len(s.calls, 1)
}

func (s *VCSFetchSuite) TestFetchesHEADUnderTheUpdateCharm() {
	s.stubFetch()

	res := s.fetch(s.update(), "https://example.invalid/repo.git", "HEAD", s.out())

	s.Require().Nil(res.Error)
	s.Len(s.calls, 1)
}

func (s *VCSFetchSuite) TestFetchesIntoADirTheSandboxLetsItWrite() {
	s.stubFetch()
	dir := s.out()
	policy := &sandbox.Policy{
		FS: filesystem.Ruleset{Rules: []filesystem.Rule{{Path: filesystem.ResolveRulePath(filepath.Dir(dir)), Write: true}}},
	}

	res := s.fetch(sandbox.WithPolicy(context.Background(), policy), "https://example.invalid/repo.git", s.commit, dir)

	s.Require().Nil(res.Error)
	s.Len(s.calls, 1)
}

func (s *VCSFetchSuite) TestRefusesADirTheSandboxDoesNotLetItWrite() {
	s.stubFetch()
	policy := &sandbox.Policy{
		FS: filesystem.Ruleset{Rules: []filesystem.Rule{{Path: s.T().TempDir(), Write: true}}},
	}

	res := s.fetch(sandbox.WithPolicy(context.Background(), policy), "https://example.invalid/repo.git", s.commit, s.out())

	s.requireFailure(res, "vcs.fetch")
	s.Empty(s.calls, "the fetch ran past a sandbox refusal")
}

func (s *VCSFetchSuite) TestRefusesAURLThatIsNotHTTPS() {
	remote := testkit.NewRepository(s.T(), map[string]string{"README.md": "one\n"})
	dir := s.out()

	res := s.fetch(context.Background(), "file://"+remote.Root(), remote.Head(), dir)

	s.requireFailure(res, "vcs.fetch")
	s.requireFailure(res, "only https is fetched")
	s.NoDirExists(dir)
}

func (s *VCSFetchSuite) TestRefusesAShortNameUnderTheUpdateCharm() {
	res := s.fetch(s.update(), "https://example.invalid/repo.git", "master", s.out())

	s.requireFailure(res, "refs/heads/master or refs/tags/master")
}

func (s *VCSFetchSuite) TestRefusesADirThatHoldsAFile() {
	dir := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "kept.txt"), []byte("mine\n"), 0o644))

	res := s.fetch(context.Background(), "https://example.invalid/repo.git", s.commit, dir)

	s.requireFailure(res, "it is not empty")
}
