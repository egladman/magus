package vcs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/types"
)

type jjVCS struct{ declines[jjName] }

func (v jjVCS) Name() string     { return "jj" }
func (v jjVCS) Claims() []string { return []string{".jj"} }
func (v jjVCS) Base() string     { return "trunk()" }

// FastForward implements types.CheckoutFastForwarder with `jj new`. An empty
// working copy stands for its parent. One holding a change moves only to its
// own descendant, so the change stays an ancestor.
func (v jjVCS) FastForward(ctx context.Context, root, rev string) error {
	if err := checkRequiredRevsetRef(rev); err != nil {
		return err
	}
	empty, err := vcsOutput(ctx, root, "jj", "log", "-r", "@", "--no-graph", "-T", `if(empty, "empty")`)
	if err != nil {
		return fmt.Errorf("jj log -r @: %w", err)
	}
	head := "@"
	if empty != "" {
		head = "@-"
	}
	descends, err := v.IsAncestor(ctx, root, head, rev)
	if err != nil {
		return err
	}
	if !descends {
		return fmt.Errorf("jj: %s does not descend from %s in %s", rev, head, root)
	}
	return runVCS(ctx, "jj", root, []string{"new", "--", rev})
}

// BranchHeads implements types.BranchHeadReporter over local bookmarks. A
// conflicted bookmark has no one target, so it is not listed.
func (v jjVCS) BranchHeads(ctx context.Context, root string) (map[string]string, error) {
	listed, err := vcsOutputRaw(ctx, root, "jj", "bookmark", "list", "-T",
		`if(!remote && normal_target, normal_target.commit_id() ++ " " ++ name ++ "\n")`)
	if err != nil {
		return nil, fmt.Errorf("jj bookmark list: %w", err)
	}
	heads := map[string]string{}
	for _, line := range splitLines([]byte(listed)) {
		if id, name, ok := strings.Cut(line, " "); ok {
			heads[name] = id
		}
	}
	return withoutPins(heads), nil
}

// ReviewCommand diffs @ against its parent. jj has no staging step at all, its working
// copy being the change, so there is nothing to record before reading it back.
func (v jjVCS) ReviewCommand() string { return "jj diff --stat" }

// OperationCommands implements types.VCSIdentity and reports that jj never stops: a
// rebase or merge completes in one operation, as OperationInProgress says.
func (v jjVCS) OperationCommands() ([]types.OperationCommand, bool) { return nil, false }

// FoldCommand implements types.VCSIdentity. The regenerated files land in @, and squash
// moves them into rev and rebases what sits on it, wherever rev is.
func (v jjVCS) FoldCommand(rev string, _ bool) (string, bool) {
	return "jj squash --into " + rev, true
}

// ParentRef is the first parent of the working-copy commit. jj's working copy is
// itself a commit, so the interesting comparison is against @-, not @.
func (v jjVCS) ParentRef() string { return "@-" }

// RegisteredCheckouts implements types.CheckoutReporter from `jj workspace list`,
// the primary workspace first. It does not snapshot the working copy, so a
// Head is the workspace's commit as of its last jj command. jj reports no path
// for a workspace whose directory is gone, so that one is left out.
func (v jjVCS) RegisteredCheckouts(ctx context.Context, dir string) ([]types.RegisteredCheckout, error) {
	listed, err := vcsOutputRaw(ctx, dir, "jj", "workspace", "list", "--ignore-working-copy", "-T", `target.commit_id() ++ "\t" ++ root ++ "\n"`)
	if err != nil {
		return nil, fmt.Errorf("jj workspace list: %w", err)
	}
	var all []types.RegisteredCheckout
	for _, line := range splitLines([]byte(listed)) {
		// The output is trimmed, so a last line with no root has no tab either.
		head, root, _ := strings.Cut(line, "\t")
		if root == "" {
			continue
		}
		// Only the primary holds the store itself.
		info, err := os.Stat(filepath.Join(root, ".jj", "repo"))
		co := types.RegisteredCheckout{Root: root, Head: head, Primary: err == nil && info.IsDir()}
		if co.Primary {
			all = append([]types.RegisteredCheckout{co}, all...)
			continue
		}
		all = append(all, co)
	}
	return all, nil
}

// UnpublishedRevisions implements types.CheckoutReporter with one revset. An
// empty commit with no description holds nothing, so it is left out: every new
// workspace sits on one.
func (v jjVCS) UnpublishedRevisions(ctx context.Context, dir, rev string, bases ...string) ([]string, error) {
	if err := checkRequiredRevsetRef(rev); err != nil {
		return nil, err
	}
	revset := fmt.Sprintf(`::(%s) ~ ::remote_bookmarks() ~ root() ~ (empty() & description(exact:""))`, rev)
	for _, base := range bases {
		// A base may be a revset, as the default trunk() is, so its commit is
		// what joins this one.
		c, err := v.FindCommit(ctx, dir, base)
		if err != nil {
			return nil, err
		}
		revset += " ~ ::" + c.ID
	}
	out, err := vcsOutput(ctx, dir, "jj", "log", "--ignore-working-copy", "-r", revset, "--no-graph", "-T", `commit_id ++ "\n"`)
	if err != nil {
		return nil, fmt.Errorf("jj log %s: %w", revset, err)
	}
	return splitLines([]byte(out)), nil
}

// IsSecondaryCheckout reports whether dir is a secondary `jj workspace add`
// checkout: the primary workspace holds its store in a .jj/repo DIRECTORY, while a
// secondary workspace's .jj/repo is a FILE pointing at that primary store, so
// descending in re-exposes the same repository.
func (v jjVCS) IsSecondaryCheckout(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, ".jj", "repo"))
	return err == nil && !info.IsDir()
}

func (v jjVCS) Root(ctx context.Context, dir string) (string, error) {
	cmd := vcsExec(ctx, "jj", "workspace", "root")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// CreateCheckout implements types.CheckoutProvisioner with `jj workspace add`, whose
// working-copy commit starts empty on rev. jj has no current branch to put it on, so the
// workspace takes branch as its name and `<branch>@` names its working copy. The source's
// .jj records the workspace's directory beside the name it was registered under, which
// `jj workspace list` omits.
func (v jjVCS) CreateCheckout(ctx context.Context, root, dir, rev, branch string) error {
	if err := checkRequiredRevsetRef(rev); err != nil {
		return err
	}
	if err := checkNewCheckout(root, dir); err != nil {
		return err
	}
	name := branch
	if name == "" {
		name = "magus-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	if err := runVCS(ctx, "jj", root, []string{"workspace", "add", "--name", name, "--revision", rev, "--", dir}); err != nil {
		return err
	}
	return recordMadeCheckout(ctx, filepath.Join(root, ".jj"), checkoutRecord{Dir: filepath.Clean(dir), Resolved: realPath(dir), Name: name})
}

// DiscardCheckout implements types.CheckoutProvisioner. A workspace is
// named for the job, not a bookmark, so nothing is left to delete.
func (v jjVCS) DiscardCheckout(ctx context.Context, root, dir, _ string) error {
	return v.RemoveCheckout(ctx, root, dir)
}

// RemoveCheckout implements types.CheckoutProvisioner: it forgets the
// workspace, which leaves its commits in the store, then deletes the directory.
func (v jjVCS) RemoveCheckout(ctx context.Context, root, dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("vcs: checkout %q is not an absolute path", dir)
	}
	meta := filepath.Join(root, ".jj")
	rec, ok, err := madeCheckoutAt(meta, dir)
	switch {
	case err != nil:
		return err
	case !ok:
		return fmt.Errorf("vcs: %s is not a checkout CreateCheckout made", dir)
	}
	return removeAside(rec.Dir, func() error {
		if err := runVCS(ctx, "jj", root, []string{"workspace", "forget", "--", rec.Name}); err != nil {
			return err
		}
		return forgetMadeCheckout(ctx, meta, rec)
	})
}

// Checkouts implements types.CheckoutProvisioner from the source's record.
func (v jjVCS) Checkouts(_ context.Context, root string) ([]string, error) {
	return madeCheckoutDirs(filepath.Join(root, ".jj"))
}

// StrandedRevisions implements types.CheckoutProvisioner from bookmarks: a commit no
// bookmark, local or remote, and no base reaches. The working-copy commit counts only once
// it holds a change or a description, since jj abandons an empty one on forget.
func (v jjVCS) StrandedRevisions(ctx context.Context, dir string, bases ...string) ([]string, error) {
	if err := checkRequiredRevsetRef(bases...); err != nil {
		return nil, err
	}
	reach := "bookmarks() | remote_bookmarks() | root()"
	for _, b := range bases {
		reach += " | " + b
	}
	revset := fmt.Sprintf("::@ ~ ::(%s) ~ (@ & empty() & description(exact:\"\"))", reach)
	out, err := vcsOutput(ctx, dir, "jj", "log", "--no-graph", "-r", revset, "-T", `commit_id ++ "\n"`)
	if err != nil {
		return nil, fmt.Errorf("jj log -r %q: %w", revset, err)
	}
	return splitLines([]byte(out)), nil
}

func (v jjVCS) ChangedFiles(ctx context.Context, dir, base string) ([]string, error) {
	if err := checkRef(base); err != nil {
		return nil, err
	}
	root, _, err := repositoryPathPrefix(ctx, v, dir)
	if err != nil {
		return nil, err
	}
	// Run from the workspace ROOT. See DirtyFiles for why; the same rebasing applies here,
	// and this method feeds `magus affected`, where a mis-based path means a project is
	// silently not rebuilt.
	cmd := vcsExec(ctx, "jj", "diff", "--name-only", "--from", base)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("jj diff: %w", err)
	}
	return splitLines(out), nil
}

// ChangedSince implements RevisionDiffer. jj's working copy is a commit, so
// `diff --from rev` sees every edit. It runs from the root: see DirtyFiles.
func (v jjVCS) ChangedSince(ctx context.Context, dir, rev string, paths []string) ([]string, error) {
	if err := checkRef(rev); err != nil {
		return nil, err
	}
	root, prefix, err := repositoryPathPrefix(ctx, v, dir)
	if err != nil {
		return nil, err
	}
	args := []string{"diff", "--name-only", "--from", rev}
	if len(paths) > 0 {
		args = append(args, "--")
		for _, p := range paths {
			args = append(args, prefix+p)
		}
	}
	out, err := vcsOutput(ctx, root, "jj", args...)
	if err != nil {
		return nil, fmt.Errorf("jj diff: %w", err)
	}
	return splitStatusLines(out), nil
}

// ListRevisionFiles implements types.RevisionLister via `jj file list`. "" is
// `@-`, as for ReadRevisionFile. It runs from root, where its paths are
// root-relative.
func (v jjVCS) ListRevisionFiles(ctx context.Context, root, rev, subdir string) ([]string, error) {
	if rev == "" {
		rev = "@-"
	}
	if err := checkRef(rev); err != nil {
		return nil, err
	}
	out, err := vcsOutput(ctx, root, "jj", "file", "list", "-r", rev, "--", fmt.Sprintf("root:%q", subdir))
	if err != nil {
		return nil, fmt.Errorf("jj file list -r %s: %w", rev, err)
	}
	files := splitLines([]byte(out))
	for i, f := range files {
		files[i] = filepath.ToSlash(f)
	}
	slices.Sort(files)
	return files, nil
}

func (v jjVCS) DiffCommands(ctx context.Context, dir, base string) (types.DiffCommandHints, error) {
	cmd := vcsExec(ctx, "jj", "log", "-r", "@", "--no-graph", "-T", "commit_id")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return types.DiffCommandHints{}, fmt.Errorf("jj log: %w", err)
	}
	sha := strings.TrimSpace(string(out))
	return types.DiffCommandHints{
		CLI: fmt.Sprintf("jj diff --from %s --to %s", base, sha),
		// GUI omitted: jj diff --tool requires a named tool we can't assume.
	}, nil
}

// jjCommitTemplate emits the NUL-delimited fields parseCommit expects: commit_id
// (the agnostic id; jj's stable change_id is intentionally not surfaced), short
// id, author name/email, the record date as RFC 3339 (the committer timestamp),
// parents, and the description. \0 is the field delimiter.
const jjCommitTemplate = `commit_id ++ "\0" ++ commit_id.short() ++ "\0" ++ ` +
	`author.name() ++ "\0" ++ author.email() ++ "\0" ++ ` +
	`committer.timestamp().format("%Y-%m-%dT%H:%M:%S%:z") ++ "\0" ++ ` +
	`parents.map(|c| c.commit_id()).join(" ") ++ "\0" ++ description`

func (v jjVCS) FindCommit(ctx context.Context, dir, rev string) (types.Commit, error) {
	if rev == "" {
		rev = "@"
	}
	if err := checkRef(rev); err != nil {
		return types.Commit{}, err
	}
	out, err := vcsOutput(ctx, dir, "jj", "log", "-r", rev, "--no-graph", "-T", jjCommitTemplate)
	if err != nil {
		return types.Commit{}, fmt.Errorf("jj log %s: %w", rev, err)
	}
	c := parseCommit(out)
	if c.ID == "" {
		return types.Commit{}, fmt.Errorf("jj: no commit for %q", rev)
	}
	return c, nil
}

// jjHistoryTemplate follows jjCommitTemplate with each changed path marked by a leading
// "F", which no commit_id (lowercase hex) starts with, so the next record is unambiguous.
// A rename lists its old path too, as git's --no-renames does.
const jjHistoryTemplate = jjCommitTemplate + ` ++ "\0" ++ self.diff().files().map(|f| ` +
	`if(f.status() == "renamed", "F" ++ f.source().path() ++ "\0") ++ "F" ++ f.path() ++ "\0").join("")`

// jjDiffEntryTemplate is jjHistoryTemplate's per-path half for `jj diff -T`.
const jjDiffEntryTemplate = `if(status == "renamed", "F" ++ source.path() ++ "\0") ++ "F" ++ path ++ "\0"`

// History implements types.VCSDriver in one `jj log` from the workspace root, where paths
// print root-relative. root() is jj's empty virtual base, not a recorded revision. A
// merge's self.diff() is against its merged parents, so each merge diffs from its first
// parent instead, and for the same reason the log takes no path filter: historyTouching
// narrows.
func (v jjVCS) History(ctx context.Context, dir string, q types.HistoryQuery) ([]types.Commit, error) {
	root, err := v.Root(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("locate repository root: %w", err)
	}
	revs := "::@"
	if q.FirstParent {
		revs = "first_ancestors(@)"
	}
	args := []string{"log", "-r", revs + " ~ root()", "--no-graph", "-T", jjHistoryTemplate}
	if q.Limit > 0 && len(q.Paths) == 0 {
		args = append(args, "-n", strconv.Itoa(q.Limit))
	}
	out, err := vcsOutput(ctx, root, "jj", args...)
	if err != nil {
		return nil, fmt.Errorf("jj log: %w", err)
	}
	return historyTouching(parseJJHistory(out), q, func(c types.Commit) ([]string, error) {
		if len(c.Parents) < 2 {
			return keepUnder(c.Files, q.Paths), nil
		}
		diff := append([]string{"diff", "--from", c.Parents[0], "--to", c.ID, "-T", jjDiffEntryTemplate},
			jjRootPaths(q.Paths)...)
		files, err := vcsOutput(ctx, root, "jj", diff...)
		if err != nil {
			return nil, fmt.Errorf("jj diff --from %s --to %s: %w", c.Parents[0], c.ID, err)
		}
		return jjMarkedPaths(strings.Split(files, commitDelim)), nil
	})
}

// parseJJHistory reads jjHistoryTemplate records: the commit fields, then its marked paths.
func parseJJHistory(out string) []types.Commit {
	fields := strings.Split(out, commitDelim)
	var commits []types.Commit
	for i := 0; i+numCommitFields <= len(fields); {
		c := parseCommit(strings.Join(fields[i:i+numCommitFields], commitDelim))
		if c.ID == "" {
			break
		}
		i += numCommitFields
		j := i
		for j < len(fields) && strings.HasPrefix(fields[j], "F") {
			j++
		}
		c.Files = jjMarkedPaths(fields[i:j])
		i = j
		commits = append(commits, c)
	}
	return commits
}

// jjMarkedPaths strips the "F" marker from each marked field and drops the rest.
func jjMarkedPaths(fields []string) []string {
	var out []string
	for _, f := range fields {
		if p, ok := strings.CutPrefix(f, "F"); ok {
			out = append(out, p)
		}
	}
	return out
}

// Describe reports "": jj has no native tag-describe (tags live in the colocated
// git backend, with no first-class jj command for the git-describe shape). Per the
// interface contract a backend without the concept returns "" rather than faking
// it; a jj user needing tag info reaches for vcs\cmd().
func (v jjVCS) Describe(_ context.Context, _ string) (string, error) {
	return "", nil
}

// Tags reports none. jj models named pointers as bookmarks, not tags, and its
// Describe already answers tag questions with ""; returning bookmarks here
// would quietly answer a different question than the caller asked.
func (v jjVCS) Tags(_ context.Context, _, _ string) ([]types.VCSTag, error) {
	return nil, nil
}

func (v jjVCS) Metadata(ctx context.Context, dir string) (types.VCSMeta, error) {
	// ShortHash is the short commit_id (a prefix of Hash), not change_id, so it
	// stays consistent with Hash and the agnostic Commit.ID model.
	shortHash, err := vcsOutput(ctx, dir, "jj", "log", "-r", "@", "--no-graph", "-T", "commit_id.short()")
	if err != nil {
		return types.VCSMeta{}, err
	}
	hash, _ := vcsOutput(ctx, dir, "jj", "log", "-r", "@", "--no-graph", "-T", "commit_id")
	branch, _ := vcsOutput(ctx, dir, "jj", "log", "-r", "@", "--no-graph", "-T", `if(bookmarks, bookmarks, "")`)
	commitDate, _ := vcsOutput(ctx, dir, "jj", "log", "-r", "@", "--no-graph", "-T",
		`committer.timestamp().format("%Y-%m-%d %H:%M:%S %z")`)
	// Don't swallow the dirty-probe error: a failed diff must not be reported as a
	// clean tree.
	dirtyOut, err := vcsOutput(ctx, dir, "jj", "diff", "--name-only")
	if err != nil {
		return types.VCSMeta{}, fmt.Errorf("jj diff: %w", err)
	}
	return types.VCSMeta{
		Short:      shortHash,
		ID:         hash,
		Ref:        branch,
		CommitDate: commitDate,
		IsDirty:    dirtyOut != "",
	}, nil
}

// Ref implements types.VCSDriver with Metadata's bookmark query alone. Like every jj
// command it snapshots the working copy first, as Metadata's queries do.
func (v jjVCS) Ref(ctx context.Context, dir string) (string, error) {
	return vcsOutput(ctx, dir, "jj", "log", "-r", "@", "--no-graph", "-T", `if(bookmarks, bookmarks, "")`)
}

// Dirty reports whether the working copy (optionally scoped to paths) has
// changes, via `jj diff --name-only`. Non-empty output = dirty.
func (v jjVCS) Dirty(ctx context.Context, dir string, paths []string) (bool, error) {
	files, err := v.DirtyFiles(ctx, dir, paths)
	return len(files) > 0, err
}

// DirtyFiles implements types.VCSDriver. jj needs no status-prefix strip: `diff
// --name-only` already reports bare paths, which is why it is also the backend a
// prefix-GUESSING parser corrupted: it has no prefix to find, so anything that looked like
// one was part of the filename.
//
// It runs from the workspace ROOT, not from dir, because jj resolves paths against the
// CWD and offers no --root-relative equivalent (`-R` does not change it either, measured
// on jj 0.44). From a subdirectory it answers "../root.txt" and "a.txt" where git and hg
// answer "root.txt" and "sub/a.txt", and callers stamp the repository root as the base,
// so those names then address different files. Moving the CWD costs no scoping: jj reports
// the whole workspace from any directory, exactly as git and hg do, so only the base
// changes. Caller pathspecs are dir-relative by contract, so they are rebased to match.
func (v jjVCS) DirtyFiles(ctx context.Context, dir string, paths []string) ([]string, error) {
	root, prefix, err := repositoryPathPrefix(ctx, v, dir)
	if err != nil {
		return nil, err
	}
	args := []string{"diff", "--name-only"}
	if len(paths) > 0 {
		args = append(args, "--")
		for _, p := range paths {
			args = append(args, prefix+p)
		}
	}
	out, err := vcsOutput(ctx, root, "jj", args...)
	if err != nil {
		return nil, fmt.Errorf("jj diff: %w", err)
	}
	return splitStatusLines(out), nil
}

// DirtyDiff implements types.VCSDriver: the working copy's own changes. --git so the output
// is a unified diff rather than jj's default colorized summary. No context flag: jj's
// spelling has moved across releases, and the caller bounds the size anyway.
func (v jjVCS) DirtyDiff(ctx context.Context, dir string, paths []string) (string, error) {
	root, prefix, err := repositoryPathPrefix(ctx, v, dir)
	if err != nil {
		return "", err
	}
	// From the root for the same reason DirtyFiles is: the a/ and b/ headers inside the
	// diff carry the same cwd-relative paths, so a diff produced in a subdirectory names
	// files that do not exist from the reader's position.
	args := []string{"diff", "--git"}
	if len(paths) > 0 {
		args = append(args, "--")
		for _, p := range paths {
			args = append(args, prefix+p)
		}
	}
	out, err := vcsOutputRaw(ctx, root, "jj", args...)
	if err != nil {
		return "", fmt.Errorf("jj diff: %w", err)
	}
	return out, nil
}

// RangeDiff returns the unified diff from base to head.
//
// Implemented here and not only for git because jj is probed FIRST in the builtin list, so a
// colocated repository resolves to this backend: a git-only range diff would report the capability
// missing to exactly the users who have both.
//
// --git for the reason DirtyDiff passes it: the review parses a unified body, and jj's
// native format is not one. From the workspace root for the reason ChangedFiles and DirtyDiff are,
// which is that the a/ and b/ headers otherwise name paths relative to a subdirectory nobody is
// standing in.
//
// --from is NOT base itself: `jj diff --from X --to Y` is a plain two-tree diff, the same
// naive form git's three dots and hg's ancestor() revset both exist to avoid. Measured with
// a fork of a single file: `--from base --to head` reported base's own new file as a
// deletion from head, the naive two-point failure git's RangeDiff doc describes.
// `heads(::base & ::head)` is jj's spelling of the merge base (the head of the revisions
// that are ancestors of BOTH base and head), the same computation git's three-dot form and
// hg's ancestor() perform; diffing from there to head is what makes the answer symmetric.
// Verified against jj 0.44.0, including the fast-forward case (base is itself the fork
// point, so the revset resolves to base unchanged) and an unresolvable base (still an
// error, not an empty diff).
func (v jjVCS) RangeDiff(ctx context.Context, dir, base, head string, paths []string) (string, error) {
	// checkRevsetRef, not checkRef: both refs are interpolated into the heads(::base &
	// ::head) revset below, where a boolean operator or a paren rewrites it.
	if err := checkRequiredRevsetRef(base, head); err != nil {
		return "", err
	}
	root, prefix, err := repositoryPathPrefix(ctx, v, dir)
	if err != nil {
		return "", err
	}
	forkPoint := fmt.Sprintf("heads(::%s & ::%s)", base, head)
	args := []string{"diff", "--git", "--from", forkPoint, "--to", head}
	if len(paths) > 0 {
		// Prefixed for the reason DirtyDiff prefixes: the command runs from the workspace root,
		// so a path relative to the caller's directory would name the wrong file.
		args = append(args, "--")
		for _, pth := range paths {
			args = append(args, prefix+pth)
		}
	}
	out, err := vcsOutputRaw(ctx, root, "jj", args...)
	if err != nil {
		return "", fmt.Errorf("jj diff --from %s --to %s: %w", base, head, err)
	}
	return out, nil
}

// RangeFiles implements types.RangeReporter: RangeDiff's fork point and range, names only,
// run from the workspace root so the paths are repository-relative.
func (v jjVCS) RangeFiles(ctx context.Context, dir, base, head string, paths []string) ([]string, error) {
	if err := checkRequiredRevsetRef(base, head); err != nil {
		return nil, err
	}
	root, err := v.Root(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("locate repository root: %w", err)
	}
	args := append([]string{"diff", "--name-only", "--from", fmt.Sprintf("heads(::%s & ::%s)", base, head), "--to", head},
		jjRootPaths(paths)...)
	out, err := vcsOutput(ctx, root, "jj", args...)
	if err != nil {
		return nil, fmt.Errorf("jj diff --name-only --from %s --to %s: %w", base, head, err)
	}
	return splitLines([]byte(out)), nil
}

// MissingCommits implements types.RangeReporter; see missingCommits.
func (v jjVCS) MissingCommits(ctx context.Context, dir, branch, head string) (int, error) {
	return missingCommits(ctx, v, dir, branch, head)
}

// RangeCommits implements types.RangeReporter. jj's base..head is git's: ancestors of
// head that are not ancestors of base, and `jj log` lists newest first.
func (v jjVCS) RangeCommits(ctx context.Context, dir, base, head string, paths []string) ([]types.Commit, error) {
	if err := checkRequiredRevsetRef(base, head); err != nil {
		return nil, err
	}
	args := append([]string{"log", "-r", fmt.Sprintf("%s..%s", base, head), "--no-graph", "-T", jjCommitTemplate + ` ++ "\0"`},
		jjRootPaths(paths)...)
	out, err := vcsOutput(ctx, dir, "jj", args...)
	if err != nil {
		return nil, fmt.Errorf("jj log %s..%s: %w", base, head, err)
	}
	return parseCommits(out), nil
}

// jjRootPaths spells repository-relative paths as literal root: filesets after `--`, or
// nothing when there are none.
func jjRootPaths(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	out := []string{"--"}
	for _, p := range paths {
		out = append(out, "root:"+strconv.Quote(p))
	}
	return out
}

// IsAncestor implements types.AncestryReporter. `::descendant` includes descendant itself,
// and an unknown revision fails the log rather than matching nothing.
func (v jjVCS) IsAncestor(ctx context.Context, dir, ancestor, descendant string) (bool, error) {
	if err := checkRequiredRevsetRef(ancestor, descendant); err != nil {
		return false, err
	}
	out, err := vcsOutput(ctx, dir, "jj", "log", "-r", fmt.Sprintf("%s & ::%s", ancestor, descendant), "--no-graph", "-T", "commit_id")
	if err != nil {
		return false, fmt.Errorf("jj log %s & ::%s: %w", ancestor, descendant, err)
	}
	return out != "", nil
}

// ConflictResolver for jj. The mapping is NOT a transliteration of the git one, because
// jj's conflict model differs at the root: an operation never pauses. `jj rebase` and a
// merge both complete, recording conflicts INSIDE the resulting commit, and the working
// copy materializes them with markers. There is no in-progress operation to conclude and
// no index to stage against.
//
// Verified against jj 0.44.0 rather than inferred; each method notes what was observed.
var _ types.ConflictResolver = jjVCS{}

// parseJJConflicts turns `jj resolve --list` output into conflicted paths.
//
// The format is "<path><spaces><description>", where the description names the arity and
// says so when a side is a deletion:
//
//	f.txt       2-sided conflict
//	gone.txt    2-sided conflict including 1 deletion
//
// That trailing clause is why jj needs no second command to classify a conflict, unlike
// hg (which needs `status -nd`): the deletion is reported inline.
//
// Paths may contain spaces, so the split is on the RUN of whitespace before the
// description rather than on the first space. The description always begins with a digit
// ("2-sided"), which is what anchors the split.
func parseJJConflicts(out string) []types.Conflict {
	var conflicts []types.Conflict
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		idx := strings.Index(line, "  ")
		if idx <= 0 {
			continue
		}
		path := strings.TrimSpace(line[:idx])
		desc := strings.TrimSpace(line[idx:])
		if path == "" || desc == "" {
			continue
		}
		kind := types.ConflictKindContent
		if strings.Contains(desc, "deletion") {
			kind = types.ConflictKindDeleted
		}
		conflicts = append(conflicts, types.Conflict{Path: path, Kind: kind})
	}
	return conflicts
}

// Conflicts implements types.ConflictResolver. A revision with no conflicts is an ERROR
// exit for jj ("No conflicts found at this revision"), not empty output, so the error is
// swallowed into the empty result the interface asks for.
// The discriminator reads STDERR, not stdout, and that is the whole correctness of it.
// vcsOutputRaw returns ("", err) on any failure, so testing `out` (which is stdout) tests
// the empty string every time: `strings.Contains(out, "No conflicts") || out == ""` is
// unconditionally true on the error path, leaving the real-failure branch below it
// unreachable. jj missing from PATH, not a jj repo, a cancelled context and a permission
// error would all report "no conflicts", and `magus vcs resolve` would call the merge
// settled. jj writes its "No conflicts found" notice to stderr, which cmd.Output() captures
// into ExitError.Stderr.
func (v jjVCS) Conflicts(ctx context.Context, root string) ([]types.Conflict, error) {
	out, err := vcsOutputRaw(ctx, root, "jj", "resolve", "--list")
	if err != nil {
		// Distinguishing "no conflicts" from a real failure by message is unpleasant, but
		// the alternative is failing every clean tree.
		var ee *exec.ExitError
		if errors.As(err, &ee) && strings.Contains(string(ee.Stderr), "No conflicts") {
			return nil, nil
		}
		return nil, fmt.Errorf("jj resolve --list: %w", err)
	}
	return parseJJConflicts(out), nil
}

// KeepIncoming implements types.ConflictResolver, with a caveat the interface cannot
// express: jj has NO incoming side.
//
// git's "theirs" is the commit being replayed at a paused rebase. jj never pauses, so a
// conflicted commit just has parents, and `jj log -r @-` returns them in jj's own sort
// order rather than the order they were merged; there is no second-parent-is-theirs
// convention to lean on. Verified: merging sideA then sideB lists sideB first.
//
// Restoring from any parent clears the markers, and jj then reports the path resolved
// with no marking step. That is what this needs to do: the caller regenerates the file
// before recording it, so which side seeds the content does not survive the operation.
// The parent is taken deterministically (jj's own ordering) so two runs agree.
func (v jjVCS) KeepIncoming(ctx context.Context, root string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	out, err := vcsOutputRaw(ctx, root, "jj", "log", "-r", "@-", "--no-graph", "-T", `commit_id.short() ++ "\n"`)
	if err != nil {
		return fmt.Errorf("jj log -r @-: %w", err)
	}
	parents := splitStatusLines(out)
	if len(parents) == 0 {
		return fmt.Errorf("jj: no parent revision to restore conflicted paths from")
	}
	argv := append([]string{"restore", "--from", parents[0], "--"}, paths...)
	cmd := vcsExec(ctx, "jj", argv...)
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("jj restore: %w", withOutput(err, string(out)))
	}
	return nil
}

// MarkResolved implements types.ConflictResolver as a NO-OP, and that is correct rather
// than unimplemented. jj has no index and no resolve state: it snapshots the working copy
// automatically, and a file that no longer carries conflict markers is resolved.
// Verified: after restoring one side, `jj resolve --list` stopped reporting the path
// without anything being marked.
func (v jjVCS) MarkResolved(_ context.Context, _ string, _ []string) error { return nil }

// RemoveConflicts implements types.ConflictResolver by deleting the files. jj snapshots
// the deletion on its next command, which both resolves the conflict and records the
// removal; verified by removing a conflicted path and seeing it leave `resolve --list`
// and appear as D in `jj status`. No untrack step is needed or wanted: `jj file untrack`
// would stop tracking a path that is supposed to stay deleted.
func (v jjVCS) RemoveConflicts(_ context.Context, root string, paths []string) error {
	for _, p := range paths {
		if err := os.Remove(filepath.Join(root, filepath.FromSlash(p))); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("jj: remove %q: %w", p, err)
		}
	}
	return nil
}

// IgnoredPaths implements types.ConflictResolver, and is the one method jj cannot answer
// faithfully. The interface asks whether the ignore RULES cover a path whether or not it
// is tracked; git needs `check-ignore --no-index` precisely because the default answers
// "not ignored" for anything tracked. jj exposes no equivalent: `jj file list` reports
// tracked paths, so it cannot distinguish a tracked file that rules would now ignore.
//
// Reporting nothing ignored is the safe direction: a caller uses this to decide whether a
// generated file that one side deleted should stay deleted, and answering "not ignored"
// keeps the file, which is recoverable. The opposite error deletes something wanted.
func (v jjVCS) IgnoredPaths(_ context.Context, _ string, _ []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

// IgnoredFiles derives the answer, since jj cannot list what it ignores.
// jj tracks every file it does not ignore, so an existing path with nothing
// tracked at or under it is ignored. `file list` reads @, which snapshots.
func (v jjVCS) IgnoredFiles(ctx context.Context, dir string, paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	root, prefix, err := repositoryPathPrefix(ctx, v, dir)
	if err != nil {
		return nil, err
	}
	var tracked []string
	for _, chunk := range gitPathChunks(paths) {
		args := []string{"file", "list", "--"}
		for _, p := range chunk {
			args = append(args, prefix+p)
		}
		out, err := vcsOutput(ctx, root, "jj", args...)
		if err != nil {
			return nil, fmt.Errorf("jj file list: %w", err)
		}
		tracked = append(tracked, splitLines([]byte(out))...)
	}
	var ignored []string
	for _, p := range paths {
		full := prefix + strings.TrimSuffix(p, "/")
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(full))); err != nil {
			continue
		}
		if !slices.ContainsFunc(tracked, func(t string) bool { return t == full || strings.HasPrefix(t, full+"/") }) {
			ignored = append(ignored, p)
		}
	}
	return ignored, nil
}

// ConfiguredRemote implements types.RemoteConfigReporter for a COLOCATED workspace only,
// where `jj git init` wrote a .git beside .jj and jj's remotes are that repository's.
//
// A non-colocated workspace keeps its store inside .jj and is reported unsupported
// rather than traversed, deliberately: no fixture here describes that layout and CI
// installs only git, so any path this walked would be a guess.
func (v jjVCS) ConfiguredRemote(dir string) (string, error) {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		return "", types.ErrVCSUnsupported
	}
	if u := gitConfigRemote(gitCommonDir(dir)); u != "" {
		return u, nil
	}
	return "", types.ErrVCSUnsupported
}

// RemoteURL implements types.RemoteReporter. `jj git remote list` prints one "<name> <url>"
// line per remote; name defaults to "origin", matching git. A repository without the named
// remote yields ErrVCSUnsupported, and callers degrade to no link; a listing that fails is
// a real error.
func (v jjVCS) RemoteURL(ctx context.Context, dir, name string) (string, error) {
	name = cmp.Or(name, "origin")
	if err := checkRemoteName(name); err != nil {
		return "", err
	}
	out, err := vcsOutput(ctx, dir, "jj", "git", "remote", "list")
	if err != nil {
		return "", fmt.Errorf("jj git remote list: %w", err)
	}
	for _, line := range splitLines([]byte(out)) {
		if remote, url, ok := strings.Cut(line, " "); ok && remote == name {
			if url = strings.TrimSpace(url); url != "" {
				return url, nil
			}
		}
	}
	return "", types.ErrVCSUnsupported
}

// DefaultRef implements types.DefaultRefReporter by naming the bookmark at trunk().
//
// trunk() is jj's own answer to "the primary line of development" (it is what Base()
// already returns), but the interface asks for a NAME, not a revset, so that a committed
// artifact can put it in a URL. The bookmark sitting on that revision is that name, and it
// comes back without a remote prefix ("main"), matching what git's DefaultRef returns.
//
// A repository where trunk() resolves to nothing, or carries no bookmark, yields
// ErrVCSUnsupported rather than a ref that would resolve to nothing for the reader.
func (v jjVCS) DefaultRef(ctx context.Context, dir string) (string, error) {
	out, err := vcsOutput(ctx, dir, "jj", "log", "-r", "trunk()", "--no-graph", "-T", "bookmarks")
	if err != nil || out == "" {
		return "", types.ErrVCSUnsupported
	}
	// bookmarks renders a LIST; trunk() normally carries one, but take the first rather
	// than handing back "main main@origin" as if it were a single name.
	name := strings.TrimSuffix(strings.Fields(out)[0], "*")
	if i := strings.IndexByte(name, '@'); i > 0 {
		name = name[:i] // strip a remote-qualified form ("main@origin")
	}
	if name == "" {
		return "", types.ErrVCSUnsupported
	}
	return name, nil
}

// RevTime implements types.RevTimeReporter with the same committer timestamp
// jjCommitTemplate already carries for FindCommit's Date field, parsed by the same
// parseWhen commit.go uses; verified live against jj 0.44.0.
//
// The lookup error is discarded, mirroring git's and hg's RevTime: `jj log -r <rev>` for a
// revision this clone lacks (or an unresolvable revset) exits non-zero with nothing on
// stdout (jj writes "Revision `...` doesn't exist" to stderr), which is the ordinary "you
// have never fetched this" answer, not a probe failure. The one error left is a date jj
// printed that did not parse.
func (v jjVCS) RevTime(ctx context.Context, dir, rev string) (time.Time, bool, error) {
	if err := checkRequiredRevsetRef(rev); err != nil {
		return time.Time{}, false, err
	}
	out, _ := vcsOutput(ctx, dir, "jj", "log", "-r", rev, "--no-graph", "-T",
		`committer.timestamp().format("%Y-%m-%dT%H:%M:%S%:z")`)
	if out == "" {
		return time.Time{}, false, nil
	}
	t := parseWhen(out)
	if t.IsZero() {
		return time.Time{}, false, fmt.Errorf("jj log -r %s: parse %q: unrecognized date format", rev, out)
	}
	return t, true, nil
}

// TrackedFiles implements types.TrackedFileReporter, listing the paths recorded in the
// PARENT commit (@-) rather than in the working copy.
//
// That `-r @-` is the whole subtlety, and it is what makes jj's answer mean the same thing
// as git's. jj has no "untracked but present" state: it auto-snapshots the working copy, so
// a file written a second ago is already in @ and a bare `jj file list` calls it tracked.
// Both callers of this interface ask it about DECLARED OUTPUTS, to tell a committed
// artifact from a pure build product, and against @ every generated file answers "tracked"
// the moment a target writes it, which is precisely the distinction they need and the
// opposite of the truth.
//
// @- is the last closed commit, so this answers "recorded in history", which is what git's
// ls-files approximates by requiring a deliberate `git add`. A repository whose @- is the
// root commit reports nothing tracked, which is correct rather than a failure.
//
// An argument matching nothing is absent rather than an error: jj exits 0, like
// git's ls-files and unlike hg's and sl's `files`.
//
// Run from the workspace ROOT with rebased pathspecs, for the reason DirtyFiles is: jj
// resolves and reports paths against the CWD, so from a subdirectory this would answer
// "../root.txt" where every caller expects repository-relative paths.
func (v jjVCS) TrackedFiles(ctx context.Context, dir string, paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	root, prefix, err := repositoryPathPrefix(ctx, v, dir)
	if err != nil {
		return nil, err
	}
	var tracked []string
	for _, chunk := range gitPathChunks(paths) {
		args := []string{"file", "list", "-r", "@-", "--"}
		for _, p := range chunk {
			args = append(args, prefix+p)
		}
		out, err := vcsOutput(ctx, root, "jj", args...)
		if err != nil {
			return nil, fmt.Errorf("jj file list: %w", err)
		}
		tracked = append(tracked, splitLines([]byte(out))...)
	}
	return tracked, nil
}

// jjChurnTemplate emits the stream parseChangesByCommit reads: a NUL sentinel opening each
// commit, then its NUL-separated id, author and committer date, then one git-shaped
// --name-status line per file.
//
// jj names its statuses in words, so the template translates them to git's letters. The
// five-way if is spelled out rather than derived from the word's first letter because
// "removed" and "renamed" share one, and a delete read as a rename records the deleted path
// as one that still exists.
//
// "modified" is matched EXPLICITLY and anything else emits "?", the letter parseNameStatus
// skips. The final branch used to be "M", so a status jj gained after this was written
// (or one this translation never covered) was recorded as an edit to the path, which is a
// guess dressed as a fact. Skipping loses the line, which is the documented behavior for
// a line magus cannot read.
//
// Source and target are always both emitted: parseNameStatus reads the second for a rename
// or a copy (the path that exists afterwards) and the first for everything else, where jj
// reports the same path twice anyway.
const jjChurnTemplate = `"\0" ++ commit_id ++ "\0" ++ author.name() ++ "\0" ++ ` +
	`committer.timestamp().format("%Y-%m-%dT%H:%M:%S%:z") ++ "\n" ++ ` +
	`diff.files().map(|f| if(f.status() == "renamed", "R", ` +
	`if(f.status() == "copied", "C", if(f.status() == "added", "A", ` +
	`if(f.status() == "removed", "D", if(f.status() == "modified", "M", "?"))))) ++ ` +
	`"\t" ++ f.source().path() ++ "\t" ++ f.target().path()).join("\n") ++ "\n"`

// ChangesByCommit implements types.ChurnReporter. `::@` is the ancestors of the working-copy
// commit, and jj log is newest-first by default, unlike hg and sl, whose revset order is
// ascending and needs an explicit reverse().
//
// since bounds the scan by committer date through jj's own `committer_date(after:...)`
// revset function, which takes the RFC 3339 string directly.
//
// The subtree filter is applied here rather than through a pathspec: jj's `-- <path>`
// narrows which commits appear but the template's diff.files() still lists the whole
// commit, the same trap hg and sl have.
func (v jjVCS) ChangesByCommit(ctx context.Context, dir string, commits int, since string) ([]types.CommitChange, error) {
	if commits <= 0 {
		commits = 1
	}
	root, prefix, err := repositoryPathPrefix(ctx, v, dir)
	if err != nil {
		return nil, err
	}
	revset := "::@"
	if since != "" {
		if err := checkRef(since); err != nil {
			return nil, err
		}
		revset = fmt.Sprintf("::@ & committer_date(after:%q)", since)
	}
	out, err := vcsOutput(ctx, root, "jj", "log", "-r", revset, "--no-graph",
		"-n", fmt.Sprintf("%d", commits), "-T", jjChurnTemplate)
	if err != nil {
		return nil, fmt.Errorf("jj log: %w", err)
	}
	return keepSubtree(parseChangesByCommit(out), prefix), nil
}

// CheckoutID is the operation-log head. The working-copy parent (@-) lives in
// that operation's view, and the view is not a text file, so the head's name
// is the id a commit moves. A clean `jj diff` writes no new operation
// (measured on jj 0.45); a dirty one writes one, which is why a caller that
// records this id reads it again after status.
//
// Heads live in the shared store. A secondary workspace's .jj/repo is a file
// naming that store, and a commit in either workspace moves the same head.
func (jjVCS) CheckoutID(dir string) (string, bool) {
	repo, ok := jjRepositoryDir(dir)
	if !ok {
		return "", false
	}
	entries, err := os.ReadDir(filepath.Join(repo, "op_heads", "heads"))
	if err != nil || len(entries) == 0 {
		return "", false
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.ContainsAny(name, " \n") {
			return "", false
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return "", false
	}
	slices.Sort(names)
	return strings.Join(names, ","), true
}

// jjRepositoryDir is the store directory. A primary workspace keeps it at .jj/repo;
// a secondary workspace's .jj/repo is a file whose contents name the primary
// store, relative to the .jj directory.
func jjRepositoryDir(dir string) (string, bool) {
	repo := filepath.Join(dir, ".jj", "repo")
	info, err := os.Lstat(repo)
	if err != nil {
		return "", false
	}
	if info.IsDir() {
		return repo, true
	}
	b, err := os.ReadFile(repo)
	if err != nil {
		return "", false
	}
	target := strings.TrimSpace(string(b))
	if target == "" {
		return "", false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, ".jj", target)
	}
	target = filepath.Clean(target)
	info, err = os.Stat(target)
	if err != nil || !info.IsDir() {
		return "", false
	}
	return target, true
}

// ReadRevisionFile implements types.RevisionFileReader via `jj file show -r <rev>`.
//
// "" is `@-`, NOT `@` as everywhere else in this driver. jj's working copy IS a commit and
// is snapshotted continuously, so `@` holds the edit in progress; asking it for a file
// hands back the working copy, which is precisely what a caller asking for the committed
// revision is trying to avoid. `@-`, its parent, is what git spells HEAD and hg spells `.`.
// The parity suite caught this: git and sl passed, jj returned the working copy.
//
// Every other `@` in this file is deliberate: the working-copy commit IS the subject of a
// status or a log there. This is the one question about the side that is NOT being edited.
//
// `file show`, not the older `cat`: this driver already speaks modern jj elsewhere
// (bookmarks rather than branches), and `cat` is the spelling that was renamed away.
func (v jjVCS) ReadRevisionFile(ctx context.Context, root, rev, path string) (string, error) {
	if rev == "" {
		rev = "@-"
	}
	if err := checkRef(rev); err != nil {
		return "", err
	}
	cmd := vcsExec(ctx, "jj", "file", "show", "-r", rev, path)
	cmd.Dir = root
	return revFileOutput(cmd, fmt.Sprintf("jj file show -r %s %s", rev, path))
}

// ExportRevision implements types.RevisionExporter through a throwaway jj WORKSPACE.
//
// jj has no `archive` or `export` command, and materializing a revision file by file
// through `jj file show` would be one subprocess per path, unusable on a tree of any size.
// `jj workspace add -r <rev>` checks the revision out into a directory in a single command,
// which is the bulk primitive the other backends get from archive.
//
// Two consequences the other implementations do not have:
//
//   - The new workspace carries its own .jj directory, which belongs to no commit and is
//     skipped when copying out.
//   - jj RECORDS the workspace in the repository, so it has to be forgotten again or the
//     repo accumulates one entry per export. The forget runs unconditionally, including on
//     the failure paths, and uses a context detached from cancellation so a cancelled export
//     still cleans up after itself.
func (v jjVCS) ExportRevision(ctx context.Context, dir, rev, dstDir string) error {
	if rev == "" {
		rev = "@"
	}
	if err := checkRef(rev); err != nil {
		return err
	}
	root, prefix, err := repositoryPathPrefix(ctx, v, dir)
	if err != nil {
		return err
	}
	staging, err := xdg.ScratchCheckoutDir("jj-export")
	if err != nil {
		return fmt.Errorf("jj workspace add: %w", err)
	}
	// jj refuses to create a workspace in a directory that already exists, so name the
	// target inside the scratch dir rather than as it.
	target := filepath.Join(staging, "tree")
	// The scratch dir's random name makes the workspace name unique, so concurrent exports
	// of the same repository cannot collide on it.
	name := "magus-export-" + filepath.Base(staging)
	defer func() {
		_ = os.RemoveAll(staging)
		clean := context.WithoutCancel(ctx)
		cmd := exec.CommandContext(clean, "jj", "workspace", "forget", name)
		cmd.Dir = root
		_ = cmd.Run()
	}()

	if err := runVCS(ctx, "jj", root, []string{"workspace", "add",
		"-r", rev, "--sparse-patterns", "full", "--name", name, target}); err != nil {
		return err
	}

	return copySubtree(target, prefix, dstDir)
}

// StartMerge implements types.MergeStarter, and the mapping is not a transliteration of the
// others because jj's model differs at the root: an operation never PAUSES. `jj new @ <ref>`
// creates a commit with both as parents and completes immediately, recording any conflicts
// inside that commit, where jj's own resolve machinery reports them.
//
// So "a merge in progress" for jj means "the working-copy commit has two parents", and that
// is exactly the state Conflicts already reads. A caller's sequence (start, inspect
// conflicts, regenerate, conclude) works unchanged; what differs is that nothing is
// blocked in the meantime.
//
// A working copy that is ALREADY a merge is refused, for the same reason the other backends
// refuse one: its conflicts would otherwise be mistaken for this merge's.
func (v jjVCS) StartMerge(ctx context.Context, root, ref string, as types.Person) error {
	if err := checkRef(ref); err != nil {
		return err
	}
	if as != (types.Person{}) && (as.Name == "" || as.Email == "") {
		return errors.New("vcs: acting as someone needs a name and an email")
	}
	underway, err := v.mergeInProgress(ctx, root)
	if err != nil {
		return err
	}
	if underway {
		return fmt.Errorf("jj new @ %s: the working copy is already a merge, conclude or abandon it first", ref)
	}
	cmd := vcsExec(ctx, "jj", "new", "@", ref)
	cmd.Dir = root
	if as != (types.Person{}) {
		cmd.Env = append(os.Environ(), "JJ_USER="+as.Name, "JJ_EMAIL="+as.Email)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("jj new @ %s: %w", ref, withOutput(err, string(out)))
	}
	return nil
}

// mergeInProgress reports whether the working-copy commit has more than one parent, which is
// jj's equivalent of an in-progress merge.
func (v jjVCS) mergeInProgress(ctx context.Context, root string) (bool, error) {
	out, err := vcsOutput(ctx, root, "jj", "log", "-r", "@-", "--no-graph", "-T", `commit_id ++ "\n"`)
	if err != nil {
		return false, fmt.Errorf("jj log -r @-: %w", err)
	}
	return len(splitLines([]byte(out))) > 1, nil
}

// OperationInProgress implements types.OperationReporter and always answers "": a jj
// rebase or merge completes in one operation and records any conflict in the commit. A
// merge working copy does not count; it lasts as long as the user builds on it, and
// reporting it would keep anything built from the tree stale that long.
func (jjVCS) OperationInProgress(context.Context, string) (string, error) { return "", nil }

// AbortMerge implements types.MergeStarter by abandoning the merge commit. `jj abandon @`
// removes it and moves the working copy back onto its first parent, which is the state
// StartMerge found.
//
// Unlike sl's abort (a whole-tree revert that would silently discard uncommitted work when
// there is no merge), this touches only the commit it created, and refuses when the working
// copy is not a merge at all.
func (v jjVCS) AbortMerge(ctx context.Context, root string) error {
	underway, err := v.mergeInProgress(ctx, root)
	if err != nil {
		return err
	}
	if !underway {
		return errors.New("jj: the working copy is not a merge, so there is nothing to abort")
	}
	cmd := vcsExec(ctx, "jj", "abandon", "@")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("jj abandon @: %w", withOutput(err, string(out)))
	}
	return nil
}

// Preserve returns the working-copy commit id, because jj has already done the work.
//
// jj snapshots the working copy on every command and tracks files automatically, so what
// git calls untracked is already inside @ (verified 2026-09-08: an unknown file appears in
// `jj diff` with no action taken). Nothing for magus to mint, and this reads and writes
// nothing, so the no-cost invariant holds trivially.
func (v jjVCS) Preserve(ctx context.Context, dir string) (string, error) {
	dirty, err := v.Dirty(ctx, dir, nil)
	if err != nil {
		return "", fmt.Errorf("jj preserve: %w", err)
	}
	if !dirty {
		return "", nil
	}
	cmd := vcsExec(ctx, "jj", "log", "-r", "@", "--no-graph", "-T", "commit_id")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("jj preserve: log: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// PrunePreserved drops nothing, because Preserve minted nothing.
//
// The handle is @'s own commit id, kept in jj's operation log and expired on jj's own
// schedule; deleting from there would discard the working-copy history the backend
// maintains for its undo.
func (v jjVCS) PrunePreserved(context.Context, string, time.Time) ([]string, error) {
	return nil, nil
}

// Pin implements types.CheckoutManager with the bookmark name. jj abandons nothing a
// bookmark leaves, so moving it backwards or sideways strands no commit.
func (v jjVCS) Pin(ctx context.Context, dir, name, rev string) (string, error) {
	if err := checkRefName("refs/" + name); err != nil {
		return "", err
	}
	if err := checkRequiredRevsetRef(rev); err != nil {
		return "", err
	}
	return jjPin(ctx, dir, name, rev)
}

// jjPin resolves revset to one commit and points the bookmark name at it.
func jjPin(ctx context.Context, dir, name, revset string) (string, error) {
	id, err := vcsOutput(ctx, dir, "jj", "log", "--no-graph", "-r", revset, "-T", "commit_id")
	if err != nil {
		return "", fmt.Errorf("jj pin %s: log -r %s: %w", name, revset, err)
	}
	if id == "" || strings.ContainsAny(id, "\n") {
		return "", fmt.Errorf("jj pin %s: %s names %d revisions, not one", name, revset, len(splitLines([]byte(id))))
	}
	if err := runVCS(ctx, "jj", dir, []string{"bookmark", "set", "--allow-backwards", "-r", id, "--", name}); err != nil {
		return "", fmt.Errorf("jj pin %s: %w", name, err)
	}
	return id, nil
}

// PinUncommitted implements types.CheckoutManager. jj snapshots the working copy into @,
// so @ holds the uncommitted work. An empty undescribed @ is discarded by jj, so its
// parent is pinned. Otherwise a duplicate of @ is: a bookmark on @ itself follows its
// rewrites, past a later discard.
func (v jjVCS) PinUncommitted(ctx context.Context, dir, name string) (string, error) {
	if err := checkRefName("refs/" + name); err != nil {
		return "", err
	}
	working, err := vcsOutput(ctx, dir, "jj", "log", "--no-graph", "-r", `@ ~ (empty() & description(exact:""))`, "-T", "commit_id")
	if err != nil {
		return "", fmt.Errorf("jj pin %s: log -r @: %w", name, err)
	}
	if working == "" {
		return jjPin(ctx, dir, name, "@-")
	}
	if held, same := jjPinHoldsCopy(ctx, dir, name); same {
		return held, nil
	}
	cmd := vcsExec(ctx, "jj", "duplicate", "-r", "@")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("jj pin %s: duplicate: %w", name, withOutput(err, string(out)))
	}
	// jj prints "Duplicated <commit> as <change> <commit> <description>".
	_, copied, ok := strings.Cut(string(out), " as ")
	fields := strings.Fields(copied)
	if !ok || len(fields) < 2 {
		return "", fmt.Errorf("jj pin %s: duplicate printed no new commit: %s", name, strings.TrimSpace(string(out)))
	}
	if err := checkRevsetRef(fields[1]); err != nil {
		return "", err
	}
	return jjPin(ctx, dir, name, fields[1])
}

// jjPinHoldsCopy reports whether the bookmark name already holds a commit with @'s
// parents and tree, so pinning again would only add a duplicate.
func jjPinHoldsCopy(ctx context.Context, dir, name string) (string, bool) {
	held, err := vcsOutput(ctx, dir, "jj", "log", "--no-graph", "-r", fmt.Sprintf("present(bookmarks(exact:%q))", name), "-T", "commit_id")
	if err != nil || held == "" || strings.Contains(held, "\n") {
		return "", false
	}
	parents := func(rev string) string {
		out, _ := vcsOutput(ctx, dir, "jj", "log", "--no-graph", "-r", fmt.Sprintf("parents(%s)", rev), "-T", `commit_id ++ "\n"`)
		return out
	}
	if parents(held) != parents("@") {
		return "", false
	}
	diff, err := vcsOutput(ctx, dir, "jj", "diff", "--from", held, "--to", "@", "--name-only")
	return held, err == nil && diff == ""
}

// Unreferenced implements types.CheckoutManager: a commit jj keeps is a visible one, and
// one it abandoned or never had is not.
func (v jjVCS) Unreferenced(ctx context.Context, dir string, revs ...string) ([]string, error) {
	var loose []string
	for _, rev := range revs {
		if err := checkRequiredRevsetRef(rev); err != nil {
			return nil, err
		}
		out, err := vcsOutput(ctx, dir, "jj", "log", "--no-graph", "-r", fmt.Sprintf("present(%s)", rev), "-T", `if(hidden, "hidden", "visible")`)
		if err != nil {
			return nil, fmt.Errorf("jj log -r present(%s): %w", rev, err)
		}
		if out != "visible" {
			loose = append(loose, rev)
		}
	}
	return loose, nil
}

// jjMergeTool is the merge tool the jj backend registers in the repository's config, as
// `jj config list` prints it. jj passes the ancestor, both sides, the marker length, the
// path and a separate output file, which it fills with its own conflict markers first
// (merge-tool-edits-conflict-markers), so a driver that exits 1 without writing leaves
// the conflict exactly as it was. ui.merge-editor is left to the user: magus runs only
// through `jj resolve --tool magus`.
var jjMergeTool = []struct{ key, value string }{
	{"merge-tools.magus.program", `"magus"`},
	{"merge-tools.magus.merge-args", `["vcs", "merge-driver", "$base", "$left", "$right", "$marker_length", "$path", "$output"]`},
	{"merge-tools.magus.merge-conflict-exit-codes", `[1]`},
	{"merge-tools.magus.merge-tool-edits-conflict-markers", `true`},
}

// InstallMergeDriver implements types.MergeDriverInstaller by registering jjMergeTool in
// the repository's config through `jj config set --repo`, which knows where this jj keeps
// it (outside the working copy since jj 0.2x). The globs select nothing here: jj has no
// per-path tool setting, and RunMergeDriver names the files at resolve time.
func (v jjVCS) InstallMergeDriver(ctx context.Context, root string, _ types.MergeDriverGlobs) error {
	for _, kv := range jjMergeTool {
		cmd := vcsExec(ctx, "jj", "config", "set", "--repo", kv.key, kv.value)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("jj config set --repo %s: %w", kv.key, withOutput(err, string(out)))
		}
	}
	return nil
}

// EnsureMergeDriver implements types.MergeDriverInstaller. Only auto-resolution has a use
// for the tool on jj (a declared output is settled by `magus vcs resolve` with no tool),
// so without auto-resolve globs it registers nothing and reads nothing.
func (v jjVCS) EnsureMergeDriver(ctx context.Context, root string, globs types.MergeDriverGlobs) (bool, error) {
	if len(globs.AutoResolve) == 0 {
		return false, nil
	}
	current, err := v.repositoryMergeTool(ctx, root)
	if err != nil {
		return false, err
	}
	if current == jjMergeToolListing() {
		return false, nil
	}
	return true, v.InstallMergeDriver(ctx, root, globs)
}

// CheckMergeDriver implements types.MergeDriverInstaller: the tool is in the repository's
// config exactly as jjMergeTool registers it.
func (v jjVCS) CheckMergeDriver(ctx context.Context, root string) (bool, error) {
	current, err := v.repositoryMergeTool(ctx, root)
	return err == nil && current == jjMergeToolListing(), err
}

// MergeDriverCommand implements types.MergeDriverInstaller with the program and arguments
// the effective config holds, "" when no magus tool is registered.
func (v jjVCS) MergeDriverCommand(ctx context.Context, root string) (string, error) {
	out, err := vcsOutput(ctx, root, "jj", "config", "list", "merge-tools.magus")
	if err != nil {
		return "", fmt.Errorf("jj config list merge-tools.magus: %w", err)
	}
	var program string
	var args []string
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(line, " = ")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "merge-tools.magus.program":
			program, _ = strconv.Unquote(value)
		case "merge-tools.magus.merge-args":
			for _, arg := range strings.Split(strings.Trim(value, "[]"), ", ") {
				if s, err := strconv.Unquote(arg); err == nil {
					args = append(args, s)
				}
			}
		}
	}
	if program == "" {
		return "", nil
	}
	return strings.Join(append([]string{program}, args...), " "), nil
}

// RunMergeDriver implements types.MergeDriverInstaller: `jj resolve --tool magus`, one
// path at a time, because jj stops a batch at the first file a tool leaves unchanged. A
// file the driver does not settle, or one jj's tools cannot take (more than two sides),
// stays conflicted; any other failure is an error carrying what jj said.
//
// The tool is passed on the command line, naming the magus the git backend would
// register (driverExe), so a resolve works whether or not the repository registered one.
func (v jjVCS) RunMergeDriver(ctx context.Context, root string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	var config []string
	for _, kv := range jjMergeTool {
		value := kv.value
		if kv.key == "merge-tools.magus.program" {
			value = strconv.Quote(driverExe(ctx, root, jjTracks))
		}
		config = append(config, "--config", fmt.Sprintf("%s=%s", kv.key, value))
	}
	for _, p := range paths {
		argv := slices.Concat(config, []string{"resolve", "--tool", "magus", "--", "root-file:" + strconv.Quote(p)})
		cmd := vcsExec(ctx, "jj", argv...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err == nil {
			continue
		}
		said := string(out)
		if strings.Contains(said, "unchanged or empty") || strings.Contains(said, "At most 2 sides are supported") {
			continue
		}
		return fmt.Errorf("jj resolve --tool magus %s: %w", p, withOutput(err, said))
	}
	return nil
}

// jjTracks is jj's tracksFunc, read from the working-copy commit as last snapshotted:
// a snapshot would start tracking an unignored local build, the one case that must not
// count.
func jjTracks(ctx context.Context, root, rel string) bool {
	cmd := vcsExec(ctx, "jj", "file", "list", "--ignore-working-copy", "-r", "@", "--", "root-file:"+strconv.Quote(rel))
	cmd.Dir = root
	out, err := cmd.Output()
	return err != nil || strings.TrimSpace(string(out)) != ""
}

// repositoryMergeTool is the magus tool as the repository's own config holds it, one sorted
// "key = value" line per key.
func (v jjVCS) repositoryMergeTool(ctx context.Context, root string) (string, error) {
	cmd := vcsExec(ctx, "jj", "config", "list", "--repo", "merge-tools.magus")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("jj config list --repo merge-tools.magus: %w", err)
	}
	var lines []string
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n"), nil
}

func jjMergeToolListing() string {
	lines := make([]string, len(jjMergeTool))
	for i, kv := range jjMergeTool {
		lines[i] = fmt.Sprintf("%s = %s", kv.key, kv.value)
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}
