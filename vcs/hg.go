package vcs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/types"
)

type hgVCS struct{ declines[hgName] }

func (v hgVCS) Name() string     { return "hg" }
func (v hgVCS) Claims() []string { return []string{".hg"} }

// FastForward implements types.CheckoutFastForwarder. An update deactivates a
// bookmark it does not name, so an active bookmark is moved and named again.
func (v hgVCS) FastForward(ctx context.Context, root, rev string) error {
	descends, err := hgIsAncestor(ctx, "hg", root, ".", rev)
	if err != nil {
		return err
	}
	if !descends {
		return fmt.Errorf("hg: %s does not descend from the head of %s", rev, root)
	}
	active, err := vcsOutput(ctx, root, "hg", "log", "-r", ".", "--template", "{activebookmark}")
	if err != nil {
		return fmt.Errorf("hg log -r .: %w", err)
	}
	if err := runVCS(ctx, "hg", root, []string{"update", "--check", "--rev", rev}); err != nil {
		return err
	}
	if active == "" {
		return nil
	}
	if err := runVCS(ctx, "hg", root, []string{"bookmark", "--force", "--rev", rev, "--", active}); err != nil {
		return err
	}
	return runVCS(ctx, "hg", root, []string{"update", "--rev", active})
}

// BranchHeads implements types.BranchHeadReporter. A job's branch is a
// bookmark, which wins over a named branch of the same name, as a revset does.
func (v hgVCS) BranchHeads(ctx context.Context, root string) (map[string]string, error) {
	heads, err := hgHeads(ctx, "hg", root, "branches", "--closed", "-T", "{node} {branch}\n")
	if err != nil {
		return nil, err
	}
	bookmarks, err := hgHeads(ctx, "hg", root, "bookmarks", "-T", "{node} {bookmark}\n")
	if err != nil {
		return nil, err
	}
	maps.Copy(heads, withoutPins(bookmarks))
	return heads, nil
}

// hgHeads reads "<id> <name>" lines from a listing hg or Sapling prints.
func hgHeads(ctx context.Context, prog, root string, args ...string) (map[string]string, error) {
	listed, err := vcsOutputRaw(ctx, root, prog, args...)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", prog, args[0], err)
	}
	heads := map[string]string{}
	for _, line := range splitLines([]byte(listed)) {
		if id, name, ok := strings.Cut(line, " "); ok {
			heads[name] = id
		}
	}
	return heads, nil
}

// Base is the "default" BRANCH, not "tip".
//
// tip is the newest commit in the repository, which after any commit of your own is your
// own commit, so ChangedFiles compared the checkout against itself and `magus affected`
// reported nothing affected, building nothing. Measured: working on a named branch,
// `hg status --rev tip` returns empty where `--rev default` correctly names the changed
// file.
//
// default is the mainline every hg repository has (`hg init` creates it and it cannot be
// renamed), so it is the direct analogue of git's origin/main and sl's remote/main: a
// fixed name for the line of development, rather than a pointer at whatever is newest. It
// is a strict improvement rather than a trade: on a named branch it is correct where tip
// was wrong, and for work committed straight onto default the two are equivalent, since
// both then name the same commit.
func (v hgVCS) Base() string { return "default" }

// ReviewCommand diffs the working copy against its parent. Mercurial has no index, so
// what is about to be committed IS the working copy, `hg add` having only marked the file
// tracked rather than recorded its content.
func (v hgVCS) ReviewCommand() string { return "hg diff --stat" }

// ParentRef is the first parent of the working directory. `p1(.)` names it
// explicitly; a bare `.^` is p1 too but reads as a typo next to git's form.
func (v hgVCS) ParentRef() string { return "p1(.)" }

// IsSecondaryCheckout reports whether dir is an `hg share` checkout: the share
// extension writes .hg/sharedpath naming the source repo's store, so the working
// copy re-exposes the shared repo's files. A standalone repo has no sharedpath.
func (v hgVCS) IsSecondaryCheckout(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".hg", "sharedpath"))
	return err == nil
}

func (v hgVCS) Root(ctx context.Context, dir string) (string, error) {
	cmd := vcsExec(ctx, "hg", "root")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (v hgVCS) ChangedFiles(ctx context.Context, dir, base string) ([]string, error) {
	if err := checkRef(base); err != nil {
		return nil, err
	}
	cmd := vcsExec(ctx, "hg", "status",
		"--no-status", "--added", "--modified", "--removed", "--rev", base)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("hg status: %w", err)
	}
	return splitLines(out), nil
}

// ChangedSince implements RevisionDiffer. `status --rev` compares rev with
// the working directory, unknown files included.
func (v hgVCS) ChangedSince(ctx context.Context, dir, rev string, paths []string) ([]string, error) {
	return statusSince(ctx, v, "hg", dir, rev, paths)
}

// ListRevisionFiles implements types.RevisionLister via `hg files`.
func (v hgVCS) ListRevisionFiles(ctx context.Context, root, rev, subdir string) ([]string, error) {
	return mercurialRevisionFiles(ctx, "hg", root, rev, subdir)
}

// mercurialRevisionFiles is ListRevisionFiles for the Mercurial family. It runs from root, so
// the cwd-relative paths files prints are root-relative. files exits 1 when
// nothing matches, which is an empty listing.
func mercurialRevisionFiles(ctx context.Context, bin, root, rev, subdir string) ([]string, error) {
	if rev == "" {
		rev = "."
	}
	if err := checkRef(rev); err != nil {
		return nil, err
	}
	cmd := vcsExec(ctx, bin, "files", "-r", rev, "--", "path:"+subdir)
	cmd.Dir = root
	out, err := cmd.Output()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && len(out) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s files -r %s: %w", bin, rev, err)
	}
	files := splitLines(out)
	for i, f := range files {
		files[i] = filepath.ToSlash(f)
	}
	slices.Sort(files)
	return files, nil
}

// statusSince is ChangedSince for the two backends that speak Mercurial's
// status. A pattern makes both print cwd-relative paths, and sl refuses
// --root-relative beside one, so it runs from the root as jj's does.
func statusSince(ctx context.Context, v types.VCSDriver, bin, dir, rev string, paths []string) ([]string, error) {
	if err := checkRef(rev); err != nil {
		return nil, err
	}
	root, prefix, err := repositoryPathPrefix(ctx, v, dir)
	if err != nil {
		return nil, err
	}
	args := []string{"status", "--rev", rev}
	if len(paths) > 0 {
		args = append(args, "--")
		for _, p := range paths {
			args = append(args, fmt.Sprintf("glob:%s%s", prefix, p))
		}
	}
	out, err := vcsOutputRaw(ctx, root, bin, args...)
	if err != nil {
		return nil, fmt.Errorf("%s status: %w", bin, err)
	}
	return trimStatusColumns(splitStatusLines(out), 2), nil
}

func (v hgVCS) DiffCommands(ctx context.Context, dir, base string) (types.DiffCommandHints, error) {
	out, err := vcsExec(ctx, "hg", "-R", dir, "log", "-r", ".", "--template", "{node}").Output()
	if err != nil {
		return types.DiffCommandHints{}, fmt.Errorf("hg log: %w", err)
	}
	sha := strings.TrimSpace(string(out))
	return types.DiffCommandHints{
		CLI: fmt.Sprintf("hg diff -r %s -r %s", base, sha),
		// GUI omitted: hg extdiff requires the extdiff extension; can't assume it's enabled.
	}, nil
}

func (v hgVCS) Bisect(ctx context.Context, dir string, opts types.BisectOptions) (types.Culprit, error) {
	return hgBisect{bin: "hg"}.bisect(ctx, dir, opts)
}

// hgBisect drives `bisect` for the Mercurial family. Sapling shares the command
// line, so bin names the executable and prefixes its errors.
type hgBisect struct{ bin string }

func (v hgBisect) bisect(ctx context.Context, dir string, opts types.BisectOptions) (types.Culprit, error) {
	if err := checkRef(opts.Good); err != nil {
		return types.Culprit{}, err
	}
	if err := checkRef(opts.Bad); err != nil {
		return types.Culprit{}, err
	}
	if opts.Good == "" {
		sha, err := v.commitBeforeTime(ctx, dir, opts.GoodBefore)
		if err != nil {
			return types.Culprit{}, err
		}
		opts.Good = sha
	}
	if err := v.isAncestor(ctx, dir, opts.Good); err != nil {
		return types.Culprit{}, fmt.Errorf("good commit %q is not an ancestor of current revision: %w", opts.Good, err)
	}
	bad := opts.Bad
	if bad == "" {
		bad = "."
	}

	if err := v.start(ctx, dir, bad, opts.Good); err != nil {
		return types.Culprit{}, fmt.Errorf("%s bisect start: %w", v.bin, err)
	}
	defer func() { _ = v.reset(context.WithoutCancel(ctx), dir) }()

	if err := v.run(ctx, dir, opts.TestCmd); err != nil {
		slog.WarnContext(ctx, v.bin+" bisect run exited with error", attr.Error(err))
	}

	sha, err := v.culprit(ctx, dir)
	if err != nil {
		return types.Culprit{}, err
	}
	info, _ := v.commitInfo(ctx, dir, sha)
	return types.Culprit{ID: sha, Info: info}, nil
}

func (v hgVCS) Metadata(ctx context.Context, dir string) (types.VCSMeta, error) {
	shortHash, err := vcsOutput(ctx, dir, "hg", "log", "-r", ".", "--template", "{short(node)}")
	if err != nil {
		return types.VCSMeta{}, err
	}
	hash, _ := vcsOutput(ctx, dir, "hg", "log", "-r", ".", "--template", "{node}")
	branch, _ := vcsOutput(ctx, dir, "hg", "branch")
	commitDate, _ := vcsOutput(ctx, dir, "hg", "log", "-r", ".", "--template", "{date|isodate}")
	// Don't swallow the dirty-probe error: a failed status must not be reported as
	// a clean tree.
	dirtyOut, err := vcsOutput(ctx, dir, "hg", "status")
	if err != nil {
		return types.VCSMeta{}, fmt.Errorf("hg status: %w", err)
	}
	return types.VCSMeta{
		Short:      shortHash,
		ID:         hash,
		Ref:        branch,
		CommitDate: commitDate,
		IsDirty:    dirtyOut != "",
	}, nil
}

// Ref implements types.VCSDriver with Metadata's `hg branch` alone. An empty repository
// answers "default" here as Metadata does, since `hg log -r .` resolves to the null
// revision rather than failing.
func (v hgVCS) Ref(ctx context.Context, dir string) (string, error) {
	return vcsOutput(ctx, dir, "hg", "branch")
}

// Dirty reports whether the working directory (optionally scoped to paths) has
// changes, via `hg status`. Non-empty output = dirty.
func (v hgVCS) Dirty(ctx context.Context, dir string, paths []string) (bool, error) {
	files, err := v.DirtyFiles(ctx, dir, paths)
	return len(files) > 0, err
}

// DirtyFiles implements types.VCSDriver, returning repo-relative paths. Mercurial prints
// one status column and a space before each.
func (v hgVCS) DirtyFiles(ctx context.Context, dir string, paths []string) ([]string, error) {
	args := []string{"status"}
	if len(paths) > 0 {
		args = append(args, "--")
		args = append(args, hgGlobs(paths)...)
	}
	out, err := vcsOutputRaw(ctx, dir, "hg", args...)
	if err != nil {
		return nil, fmt.Errorf("hg status: %w", err)
	}
	return trimStatusColumns(splitStatusLines(out), 2), nil
}

// DirtyDiff implements types.VCSDriver: uncommitted changes against the working parent.
func (v hgVCS) DirtyDiff(ctx context.Context, dir string, paths []string) (string, error) {
	// --git because Mercurial's own format renders a RENAME as a full delete plus a full add:
	// a renamed 2000-line file arrives as 4000 changed lines whose content did not change at
	// all. Every consumer here reads this as "what a person has to review", so that is not a
	// formatting preference: it is the ranking, the line counts, and the hunks a read receipt
	// is keyed by, all describing work nobody did. git format states the rename in three lines
	// and carries copy, mode, and binary markers Mercurial's format drops.
	//
	// It also puts hg on the same dialect as the other three backends. Sapling already emits
	// this format and jj is asked for it explicitly.
	args := []string{"diff", "--git", "-U", "1"}
	if len(paths) > 0 {
		args = append(args, "--")
		args = append(args, hgGlobs(paths)...)
	}
	out, err := vcsOutputRaw(ctx, dir, "hg", args...)
	if err != nil {
		return "", fmt.Errorf("hg diff: %w", err)
	}
	return out, nil
}

// RangeDiff implements types.RangeReporter via `hg diff -r "ancestor(base,head)" -r
// head`. Mercurial's ancestor() revset function is the two revisions' merge base, so
// diffing FROM there TO head is the symmetric difference the interface promises: what head
// added since it diverged, never base's own changes since the fork. Verified against
// Mercurial 7.2.3 with a repository forked into two single-file branches: `hg diff -r base
// -r head` (the naive two-point form) reported base's own new file as a deletion, and the
// ancestor-based form did not.
//
// --git for the reason DirtyDiff sets it. No -U flag, unlike DirtyDiff's -U1: this is a
// reviewed range rather than a diff squeezed into a CI log, so Mercurial's default context
// applies, matching git's and jj's RangeDiff.
func (v hgVCS) RangeDiff(ctx context.Context, dir, base, head string, paths []string) (string, error) {
	// checkRevsetRef, not checkRef: both refs are interpolated INTO the ancestor()
	// expression below, where a comma or a paren rewrites it rather than naming a revision.
	if err := checkRequiredRevsetRef(base, head); err != nil {
		return "", err
	}
	args := []string{"diff", "--git", "-r", fmt.Sprintf("ancestor(%s,%s)", base, head), "-r", head}
	if len(paths) > 0 {
		args = append(args, "--")
		args = append(args, hgGlobs(paths)...)
	}
	out, err := vcsOutputRaw(ctx, dir, "hg", args...)
	if err != nil {
		return "", fmt.Errorf("hg diff ancestor(%s,%s)-%s: %w", base, head, head, err)
	}
	return out, nil
}

// Describe returns the working revision's latest reachable tag (Mercurial's
// {latesttag}), with a -dirty suffix for a modified tree. A repo with no tags
// reports "" (Mercurial's "null" sentinel is normalized away), matching the
// interface's "no describe available" contract.
func (v hgVCS) Describe(ctx context.Context, dir string) (string, error) {
	tag, err := vcsOutput(ctx, dir, "hg", "log", "-r", ".", "--template", "{latesttag}")
	if err != nil {
		return "", err
	}
	if tag == "" || tag == "null" {
		return "", nil
	}
	if dirty, _ := vcsOutput(ctx, dir, "hg", "status"); dirty != "" {
		tag += "-dirty"
	}
	return tag, nil
}

// Tags lists tags newest-first. hg always reports a synthetic "tip" tag (a
// moving pointer at the newest revision rather than a marker anyone set), so it
// is filtered out; leaving it in would make every repository look freshly tagged.
func (v hgVCS) Tags(ctx context.Context, dir, pattern string) ([]types.VCSTag, error) {
	out, err := vcsOutput(ctx, dir, "hg", "tags", "--template", "{tag}\t{date|rfc3339date}\t{node}\n")
	if err != nil {
		return nil, err
	}
	tags, err := parseTags(out, pattern)
	if err != nil {
		return nil, err
	}
	kept := tags[:0]
	for _, t := range tags {
		if t.Name != "tip" {
			kept = append(kept, t)
		}
	}
	return kept, nil
}

// hgCommitTemplate emits the NUL-delimited fields parseCommit expects: node,
// short node, author name/email, the record date (RFC 3339), parents, and the
// full message. \0 is the field delimiter Mercurial converts to NUL.
//
// Parents are {p1node} {p2node} and NOT `{parents % "{node} "}`, which reports NOTHING for
// ordinary linear history: Mercurial's `parents` keyword filters through meaningfulparents,
// so it lists nodes only for a merge or after a non-linear update. Every plain hg commit
// would come back with Parents nil, which reads as a root commit at the Buzz boundary, and
// makes `len(Parents) > 1` merge detection permanently false. {p2node} is all zeros off a
// merge and parseCommit's parents() already drops an all-zero id. Verified against both hg
// and sl, which is what lets the two share this constant: sl's `parents` keyword DOES report
// linear parents, so the trap is invisible from the Sapling side.
const hgCommitTemplate = `{node}\0{node|short}\0{person(author)}\0{email(author)}\0{date|rfc3339date}\0{p1node} {p2node}\0{desc}`

func (v hgVCS) FindCommit(ctx context.Context, dir, rev string) (types.Commit, error) {
	if rev == "" {
		rev = "."
	}
	if err := checkRef(rev); err != nil {
		return types.Commit{}, err
	}
	out, err := vcsOutput(ctx, dir, "hg", "log", "-r", rev, "--template", hgCommitTemplate)
	if err != nil {
		return types.Commit{}, fmt.Errorf("hg log %s: %w", rev, err)
	}
	c := parseCommit(out)
	if c.ID == "" {
		return types.Commit{}, fmt.Errorf("hg: no commit for %q", rev)
	}
	return c, nil
}

// History implements types.VCSDriver; see hgHistory.
func (v hgVCS) History(ctx context.Context, dir string, q types.HistoryQuery) ([]types.Commit, error) {
	return hgHistory(ctx, v, "hg", dir, q)
}

// hgHistoryTemplate follows hgCommitTemplate with a file count and each file, so a record
// parses by counting and no byte of a message or a path can end one early.
const hgHistoryTemplate = hgCommitTemplate + `\0{files|count}\0{files % "{file}\0"}`

// hgHistory is History for hg and Sapling in one `log`. _firstancestors is the
// revset behind hg's --follow-first: private by name, and the only first-parent walk
// either CLI offers. null goes because an empty repository's "." is the null revision.
//
// A merge's {files} is not its diff against the first parent, so each merge asks
// `status --change`, which is, from the root so both programs print root-relative paths.
// For the same reason the log takes no path filter, which would judge a merge by {files}:
// historyTouching narrows instead.
func hgHistory(ctx context.Context, v types.VCSDriver, prog, dir string, q types.HistoryQuery) ([]types.Commit, error) {
	revs := "::."
	if q.FirstParent {
		revs = "_firstancestors(.)"
	}
	args := []string{"log", "-r", fmt.Sprintf("reverse(%s - null)", revs), "--template", hgHistoryTemplate}
	if q.Limit > 0 && len(q.Paths) == 0 {
		args = append(args, "-l", strconv.Itoa(q.Limit))
	}
	out, err := vcsOutput(ctx, dir, prog, args...)
	if err != nil {
		return nil, fmt.Errorf("%s log: %w", prog, err)
	}
	commits, err := parseHgHistory(out)
	if err != nil {
		return nil, fmt.Errorf("%s log: %w", prog, err)
	}
	root := ""
	return historyTouching(commits, q, func(c types.Commit) ([]string, error) {
		if len(c.Parents) < 2 {
			return keepUnder(c.Files, q.Paths), nil
		}
		if root == "" {
			if root, err = v.Root(ctx, dir); err != nil {
				return nil, fmt.Errorf("vcs: locate repository root: %w", err)
			}
		}
		st := append([]string{"status", "--no-status", "--added", "--modified", "--removed", "--change", c.ID},
			hgRootPaths(q.Paths)...)
		files, err := vcsOutput(ctx, root, prog, st...)
		if err != nil {
			return nil, fmt.Errorf("%s status --change %s: %w", prog, c.ID, err)
		}
		return splitLines([]byte(files)), nil
	})
}

// parseHgHistory reads hgHistoryTemplate records: the commit fields, a file count, then
// that many paths.
func parseHgHistory(out string) ([]types.Commit, error) {
	fields := strings.Split(strings.TrimSuffix(out, commitDelim), commitDelim)
	var commits []types.Commit
	for i := 0; i+numCommitFields < len(fields); {
		c := parseCommit(strings.Join(fields[i:i+numCommitFields], commitDelim))
		i += numCommitFields
		n, err := strconv.Atoi(fields[i])
		if err != nil || n < 0 || i+1+n > len(fields) {
			return nil, fmt.Errorf("unreadable file count %q after commit %s", fields[i], c.ID)
		}
		if n > 0 {
			c.Files = fields[i+1 : i+1+n]
		}
		i += 1 + n
		commits = append(commits, c)
	}
	return commits, nil
}

// keepUnder narrows repository-relative files to those at or under one of paths, the way
// a literal path filter reads a directory; no paths keeps every file.
func keepUnder(files, paths []string) []string {
	if len(paths) == 0 {
		return files
	}
	var out []string
	for _, f := range files {
		if slices.ContainsFunc(paths, func(p string) bool {
			p = strings.TrimSuffix(p, "/")
			return p == "" || p == "." || f == p || strings.HasPrefix(f, p+"/")
		}) {
			out = append(out, f)
		}
	}
	return out
}

// isAncestor, commitBeforeTime and commitInfo run via `hg -R dir` so they target
// the repository under bisect, not the process cwd: the dir-scoping the VCSDriver
// contract requires for correctness under concurrent runs.
func (v hgBisect) isAncestor(ctx context.Context, dir, sha string) error {
	out, err := vcsExec(ctx, v.bin, "-R", dir, "log",
		"-r", fmt.Sprintf("(%s) and (ancestors(.) or .)", sha),
		"--template", "{node}").Output()
	if err != nil {
		return fmt.Errorf("%s log: %w", v.bin, err)
	}
	if strings.TrimSpace(string(out)) == "" {
		return fmt.Errorf("%s: %s is not an ancestor of current revision", v.bin, sha)
	}
	return nil
}

func (v hgBisect) commitBeforeTime(ctx context.Context, dir string, t time.Time) (string, error) {
	// The date() predicate requires a date string, not an epoch integer.
	revset := fmt.Sprintf("max(date('<%s'))", t.UTC().Format("2006-01-02 15:04:05"))
	out, err := vcsExec(ctx, v.bin, "-R", dir, "log", "-r", revset, "--template", "{node}").Output()
	if err != nil {
		return "", fmt.Errorf("%s log: %w", v.bin, err)
	}
	sha := strings.TrimSpace(string(out))
	if sha == "" {
		return "", errors.New("no commit found before the last passing run")
	}
	return sha, nil
}

func (v hgBisect) commitInfo(ctx context.Context, dir, sha string) (string, error) {
	out, err := vcsExec(ctx, v.bin, "-R", dir, "log", "-r", sha,
		"--template", "{desc|firstline}  ({author|user}, {date|shortdate})").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (v hgBisect) start(ctx context.Context, dir, bad, good string) error {
	run := func(args ...string) error {
		cmd := vcsExec(ctx, v.bin, args...)
		cmd.Dir = dir
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		return cmd.Run()
	}
	if err := run("bisect", "--reset"); err != nil {
		return err
	}
	if err := run("bisect", "--bad", bad); err != nil {
		return err
	}
	return run("bisect", "--good", good)
}

func (v hgBisect) run(ctx context.Context, dir, shellCommand string) error {
	cmd := vcsExec(ctx, v.bin, "bisect", "--command", shellCommand)
	cmd.Dir = dir
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func (v hgBisect) reset(ctx context.Context, dir string) error {
	cmd := vcsExec(ctx, v.bin, "bisect", "--reset")
	cmd.Dir = dir
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func (v hgBisect) culprit(ctx context.Context, dir string) (string, error) {
	out, err := vcsExec(ctx, v.bin, "-R", dir, "log",
		"-r", "bisect(bad)", "--template", "{node}\n").Output()
	if err != nil {
		return "", fmt.Errorf("%s log bisect(bad): %w", v.bin, err)
	}
	sha := strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0]
	if sha == "" {
		return "", fmt.Errorf("%s bisect(bad) returned no revision", v.bin)
	}
	return sha, nil
}

// hgMetaDir is the metadata directory whose lock serializes writes to .hg/hgrc.
func hgMetaDir(root string) string { return filepath.Join(root, ".hg") }

func hgrcPath(root string) string { return filepath.Join(root, ".hg", "hgrc") }

// InstallMergeDriver writes [merge-patterns] and [merge-tools] to .hg/hgrc.
func (v hgVCS) InstallMergeDriver(ctx context.Context, root string, globs types.MergeDriverGlobs) error {
	_, err := v.writeMergeDriver(ctx, root, globs)
	return err
}

func (v hgVCS) writeMergeDriver(ctx context.Context, root string, globs types.MergeDriverGlobs) (bool, error) {
	return lockedWrite(ctx, hgMetaDir(root), func() (bool, error) {
		return writeHgMergeDriverSection(root, hgrcPath(root), globs, WriteJudge(ctx, root))
	})
}

// RunMergeDriver implements types.MergeDriverInstaller: hg ran the merge tool during the
// merge, so a conflict still standing is one it did not settle.
func (hgVCS) RunMergeDriver(context.Context, string, []string) error { return nil }

// MergeDriverCommand implements types.MergeDriverInstaller; see hgMergeDriverCommand.
func (v hgVCS) MergeDriverCommand(ctx context.Context, root string) (string, error) {
	return hgMergeDriverCommand(ctx, "hg", root)
}

// CheckMergeDriver reports whether .hg/hgrc holds the magus merge-driver section. A torn
// section is an error.
func (v hgVCS) CheckMergeDriver(_ context.Context, root string) (bool, error) {
	return managedSectionPresent(hgrcPath(root), generatedMarkers)
}

// EnsureMergeDriver implements types.MergeDriverInstaller. hgrc holds the glob list
// inline, so a byte comparison of the rendered section answers both questions the git
// side needs two checks for: registered at all, and registered for the current globs.
func (v hgVCS) EnsureMergeDriver(ctx context.Context, root string, globs types.MergeDriverGlobs) (bool, error) {
	if len(globs.Outputs) == 0 && len(globs.AutoResolve) == 0 {
		return false, nil
	}
	return v.writeMergeDriver(ctx, root, globs)
}

// InstallRefreshHook implements types.RefreshHookInstaller with an hg `update` hook,
// which fires after the working directory moves (checkout, pull-update). The hook never
// fails the hg command. It returns ["update"] when it changed .hg/hgrc and nil when the
// hook was already current. Installs are serialized per repository, and a torn managed
// section in .hg/hgrc is an error.
func (v hgVCS) InstallRefreshHook(ctx context.Context, root, command string) ([]string, error) {
	changed, err := lockedWrite(ctx, hgMetaDir(root), func() (bool, error) {
		return writeHgRefreshSection(root, hgrcPath(root), "hg", command, WriteJudge(ctx, root))
	})
	if err != nil {
		return nil, err
	}
	if !changed {
		return nil, nil
	}
	return []string{"update"}, nil
}

// ReadHgRefreshHook returns the command InstallRefreshHook gave the refresh hook of the hg
// repository at root, read from .hg/hgrc. ok is false when none is installed. A root with
// no .hg directory is [types.ErrVCSUnsupported].
func ReadHgRefreshHook(root string) (command string, ok bool, err error) {
	if err := requireDir(hgMetaDir(root)); err != nil {
		return "", false, err
	}
	return readHgRefreshHook(hgrcPath(root))
}

// ReadHgDriftHook is ReadHgRefreshHook for the drift hooks InstallDriftHook writes.
func ReadHgDriftHook(root string) (command string, ok bool, err error) {
	if err := requireDir(hgMetaDir(root)); err != nil {
		return "", false, err
	}
	return readHgDriftHook(hgrcPath(root))
}

// InstallDriftHook implements types.DriftHookInstaller with hg's `commit` and `outgoing`
// hooks (see hgDriftHooks). Neither hook can fail the hg command. It returns their
// labels when it changed .hg/hgrc and nil when they were already current. Installs are
// serialized per repository, and a torn managed section in .hg/hgrc is an error.
func (v hgVCS) InstallDriftHook(ctx context.Context, root, command string) ([]string, error) {
	changed, err := lockedWrite(ctx, hgMetaDir(root), func() (bool, error) {
		return writeHgDriftSection(root, hgrcPath(root), "hg", command, WriteJudge(ctx, root))
	})
	if err != nil {
		return nil, err
	}
	if !changed {
		return nil, nil
	}
	return slices.Clone(hgDriftHooks), nil
}

// ConflictResolver (below) is implemented for hg so `magus vcs resolve` is not a
// git-only command. The mapping is close because Mercurial models resolution
// explicitly: it keeps a resolve state per path, which is exactly the
// mark-resolved step the interface names.
//
// The assertion is compile-time on purpose: the interface is reached by type assertion
// at the call site, so dropping a method would not fail the build, it would silently
// demote hg back to "resolve this merge by hand".
var _ types.ConflictResolver = hgVCS{}

// hgPathChunks splits paths so a long conflict list cannot overflow the argv limit.
// Mercurial takes pathspecs the same way git does, so it needs the same guard.
func hgPathChunks(paths []string) [][]string {
	var chunks [][]string
	for start := 0; start < len(paths); start += gitArgChunkSize {
		chunks = append(chunks, paths[start:min(start+gitArgChunkSize, len(paths))])
	}
	return chunks
}

func runHgBatched(ctx context.Context, root string, args []string, paths []string) error {
	for _, chunk := range hgPathChunks(paths) {
		argv := append([]string{}, args...)
		argv = append(argv, "--")
		argv = append(argv, chunk...)
		cmd := vcsExec(ctx, "hg", argv...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("hg %s: %w", strings.Join(args, " "), withOutput(err, string(out)))
		}
	}
	return nil
}

// parseHgConflicts turns `hg resolve --list` output into unresolved paths.
//
// The format is one "<status> <path>" line per file: U unresolved, R resolved. Only U
// is a conflict; R lines are paths this command (or the user) already settled and must
// not be re-resolved.
//
// Every U is reported as ConflictKindContent, and that is a real limitation rather than
// a simplification: `resolve --list` does not distinguish a content conflict from a
// modify/delete, so the kind a caller needs to settle ConflictKindDeleted is not in this
// output. hgConflictKinds refines it from `hg status` afterwards.
func parseHgConflicts(out string) []types.Conflict {
	var conflicts []types.Conflict
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if len(line) < 3 || line[1] != ' ' {
			continue
		}
		if line[0] != 'U' {
			continue
		}
		if p := strings.TrimSpace(line[2:]); p != "" {
			conflicts = append(conflicts, types.Conflict{Path: p, Kind: types.ConflictKindContent})
		}
	}
	return conflicts
}

// parseHgRemovalCandidates reads `hg debugmergestate` and returns the conflicted paths
// whose OTHER side carries no content: Mercurial's modify/delete, the shape a
// regeneration cannot settle and no merge tool is invoked for.
//
// `hg resolve --list` cannot answer this: it reports every unresolved path as plain "U",
// with no arity or deletion clause (jj's list, by contrast, says "including 1 deletion").
// The merge state is the only place the distinction is recorded:
//
//	file: gone.txt (state "u")
//	  other path: gone.txt (node 0000000000000000000000000000000000000000)
//	  extra: merge-removal-candidate = yes
//
// Keyed on merge-removal-candidate rather than the null node id because it is the
// explicit statement of the same fact and survives a hash-length change.
//
// debugmergestate is a DEBUG command, so its output is not a stability promise. A parse
// that finds nothing therefore degrades to "no deletions", leaving every path a content
// conflict, the same answer this code gave before the probe existed, and the safe one:
// a content conflict that is really a delete fails loudly at resolution, where treating a
// content conflict as a delete would remove a file nobody asked to remove.
func parseHgRemovalCandidates(out string) map[string]bool {
	removal := map[string]bool{}
	var current string
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "file: "); ok {
			if i := strings.Index(rest, " (state"); i > 0 {
				current = rest[:i]
			} else {
				current = strings.TrimSpace(rest)
			}
			continue
		}
		if current != "" && strings.Contains(line, "merge-removal-candidate = yes") {
			removal[current] = true
		}
	}
	return removal
}

// hgDeletedPaths reports which of paths the merge left without content on the other side.
func hgDeletedPaths(ctx context.Context, root string, paths []string) map[string]bool {
	out, err := vcsOutputRaw(ctx, root, "hg", "debugmergestate")
	if err != nil {
		return map[string]bool{} // best effort: every path stays ConflictKindContent
	}
	removal := parseHgRemovalCandidates(out)
	deleted := make(map[string]bool, len(paths))
	for _, p := range paths {
		if removal[p] {
			deleted[p] = true
		}
	}
	return deleted
}

// Conflicts implements types.ConflictResolver. No merge in progress is not an error:
// `resolve --list` prints nothing, which parses to no conflicts.
func (v hgVCS) Conflicts(ctx context.Context, root string) ([]types.Conflict, error) {
	out, err := vcsOutputRaw(ctx, root, "hg", "resolve", "--list")
	if err != nil {
		return nil, fmt.Errorf("hg resolve --list: %w", err)
	}
	conflicts := parseHgConflicts(out)
	if len(conflicts) == 0 {
		return nil, nil
	}
	paths := make([]string, 0, len(conflicts))
	for _, c := range conflicts {
		paths = append(paths, c.Path)
	}
	deleted := hgDeletedPaths(ctx, root, paths)
	for i := range conflicts {
		if deleted[conflicts[i].Path] {
			conflicts[i].Kind = types.ConflictKindDeleted
		}
	}
	return conflicts, nil
}

// KeepIncoming implements types.ConflictResolver. `:other` is Mercurial's merge tool
// that takes the incoming side wholesale, the counterpart of git's `checkout --theirs`.
// `--tool` with an internal tool re-runs resolution for the named paths without opening
// anything interactive.
//
// It deliberately does NOT mark anything resolved: `resolve --tool` leaves the path
// unresolved so the caller can regenerate first and record that instead. Mercurial marks
// on `resolve --mark`, which is MarkResolved's job.
func (v hgVCS) KeepIncoming(ctx context.Context, root string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	if err := runHgBatched(ctx, root, []string{"resolve", "--tool", ":other"}, paths); err == nil {
		return nil
	}
	// A path the incoming side deleted has no other-side content to take; fall back to
	// the surviving side, matching git's ours-after-theirs ordering.
	for _, p := range paths {
		if err := runHgBatched(ctx, root, []string{"resolve", "--tool", ":other"}, []string{p}); err == nil {
			continue
		}
		if err := runHgBatched(ctx, root, []string{"resolve", "--tool", ":local"}, []string{p}); err != nil {
			return fmt.Errorf("hg resolve %q: the merge left content on neither side, resolve it by hand: %w", p, err)
		}
	}
	return nil
}

// MarkResolved implements types.ConflictResolver, recording the working-tree content as
// the resolution. Mercurial has no index, so unlike git's `add` this only clears the
// resolve state; the content is already in the working copy.
func (v hgVCS) MarkResolved(ctx context.Context, root string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	return runHgBatched(ctx, root, []string{"resolve", "--mark"}, paths)
}

// RemoveConflicts implements types.ConflictResolver. `--mark` runs first because
// Mercurial refuses to forget a path that is still unresolved, and the removal is the
// resolution here.
func (v hgVCS) RemoveConflicts(ctx context.Context, root string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	if err := runHgBatched(ctx, root, []string{"resolve", "--mark"}, paths); err != nil {
		return err
	}
	return runHgBatched(ctx, root, []string{"remove", "--force"}, paths)
}

// IgnoredPaths implements types.ConflictResolver. It asks about the RULES, not about
// tracking: `hg debugignore <path>` answers for a path whether or not it is tracked,
// which is the question a conflicted-but-now-ignored generated file poses. A tracked
// path is never reported by `status --ignored`, so that command cannot answer it.
func (v hgVCS) IgnoredPaths(ctx context.Context, root string, paths []string) (map[string]bool, error) {
	ignored := make(map[string]bool, len(paths))
	for _, p := range paths {
		out, err := vcsOutputRaw(ctx, root, "hg", "debugignore", p)
		if err != nil {
			// debugignore exits non-zero when no rule matches on some versions; that is
			// the "not ignored" answer, not a failure to report.
			continue
		}
		if strings.Contains(out, "is ignored") {
			ignored[p] = true
		}
	}
	return ignored, nil
}

// The capabilities below bring hg level with git and sl. Every command was verified
// against Mercurial 7.x rather than ported from sapling.go on the assumption that a fork
// keeps its parent's behavior: Sapling and Mercurial diverge in both directions, and the
// notes on the individual methods say where. What hg declines is in unsupported.go.

// RemoteURL implements types.RemoteReporter; see hgRemoteURL.
func (v hgVCS) RemoteURL(ctx context.Context, dir, name string) (string, error) {
	return hgRemoteURL(ctx, "hg", dir, name)
}

// RangeFiles implements types.RangeReporter; see hgRangeFiles.
func (v hgVCS) RangeFiles(ctx context.Context, dir, base, head string, paths []string) ([]string, error) {
	return hgRangeFiles(ctx, "hg", dir, base, head, paths)
}

// MissingCommits implements types.RangeReporter; see missingCommits.
func (v hgVCS) MissingCommits(ctx context.Context, dir, branch, head string) (int, error) {
	return missingCommits(ctx, v, dir, branch, head)
}

// RangeCommits implements types.RangeReporter; see hgRangeCommits.
func (v hgVCS) RangeCommits(ctx context.Context, dir, base, head string, paths []string) ([]types.Commit, error) {
	return hgRangeCommits(ctx, "hg", dir, base, head, paths)
}

// IsAncestor implements types.AncestryReporter; see hgIsAncestor.
func (v hgVCS) IsAncestor(ctx context.Context, dir, ancestor, descendant string) (bool, error) {
	return hgIsAncestor(ctx, "hg", dir, ancestor, descendant)
}

// ConfiguredRemote implements types.RemoteConfigReporter by reading `[paths] default`
// out of .hg/hgrc, where `hg paths default` above reads it from.
//
// Deliberately the narrower answer: hg layers user and system config over the
// repository's file, so a default declared there is invisible here. That costs identity
// nothing, since a per-user path cannot be what two clones share.
func (v hgVCS) ConfiguredRemote(dir string) (string, error) {
	if u := configSectionValue(filepath.Join(dir, ".hg", "hgrc"), "paths", "default"); u != "" {
		return u, nil
	}
	return "", types.ErrVCSUnsupported
}

// DefaultRef implements types.DefaultRefReporter. Mercurial's primary line of development
// is the branch literally named "default" (it is created by `hg init` and cannot be
// renamed), so unlike git there is nothing to look up. It is still CONFIRMED to resolve
// rather than returned blind: a repository whose history is entirely on named branches can
// have no revision on default, and answering with a ref that resolves to nothing would put
// a dead link in a committed artifact.
func (v hgVCS) DefaultRef(ctx context.Context, dir string) (string, error) {
	_, err := vcsOutput(ctx, dir, "hg", "log", "-r", "default", "-l", "1", "--template", "{node}")
	var ee *exec.ExitError
	if errors.As(err, &ee) && strings.Contains(string(ee.Stderr), "unknown revision") {
		return "", types.ErrVCSUnsupported
	}
	if err != nil {
		return "", fmt.Errorf("hg log -r default: %w", err)
	}
	return "default", nil
}

// RevTime implements types.RevTimeReporter with the same {date|rfc3339date} filter
// hgCommitTemplate already carries for FindCommit's Date field, parsed by the same
// parseWhen commit.go uses; verified live against Mercurial 7.2.3 rather than assumed from
// that shared template.
//
// The lookup error is discarded, mirroring git's RevTime: `hg log -r <rev>` for a revision
// this clone lacks aborts non-zero with nothing on stdout (Mercurial writes "abort: unknown
// revision" to stderr), which is the ordinary "you have never fetched this" answer a base
// branch gives in a fresh clone, not a probe failure. The one error left is a date hg
// printed that did not parse.
func (v hgVCS) RevTime(ctx context.Context, dir, rev string) (time.Time, bool, error) {
	if err := checkRequiredRevsetRef(rev); err != nil {
		return time.Time{}, false, err
	}
	out, _ := vcsOutput(ctx, dir, "hg", "log", "-r", rev, "--template", "{date|rfc3339date}")
	if out == "" {
		return time.Time{}, false, nil
	}
	t := parseWhen(out)
	if t.IsZero() {
		return time.Time{}, false, fmt.Errorf("hg log -r %s: parse %q: unrecognized date format", rev, out)
	}
	return t, true, nil
}

// TrackedFiles implements types.TrackedFileReporter. `hg files -- <paths>` prints the
// subset those pathspecs match in the manifest.
//
// Exit status 1 means "no pathspec in this batch matched a tracked file" and is a RESULT,
// not a failure: Mercurial and Sapling agree here and git does not, since `git ls-files`
// exits 0 for the same question. Treating it as an error would fail the most ordinary
// answer this method gives, and only for some inputs: the call is batched, so a long path
// list would fail exactly when one chunk happened to hold no tracked path.
func (v hgVCS) TrackedFiles(ctx context.Context, dir string, paths []string) ([]string, error) {
	var tracked []string
	for _, chunk := range gitPathChunks(paths) {
		args := append([]string{"files", "--"}, chunk...)
		cmd := vcsExec(ctx, "hg", args...)
		cmd.Dir = dir
		out, err := cmd.Output()
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) && ee.ExitCode() == 1 {
				continue // nothing in this batch is tracked
			}
			return nil, fmt.Errorf("hg files: %w", err)
		}
		tracked = append(tracked, splitLines(out)...)
	}
	return tracked, nil
}

// IgnoredFiles implements types.IgnoredFileReporter, returning the given paths the ignore
// rules cover, AS GIVEN.
//
// It shares IgnoredPaths' probe rather than calling `hg status --ignored`, because that
// command answers a different question than the interface asks: given a directory it
// EXPANDS it, so `status --ignored -- genx` reports "genx/a.o" where the contract says to
// echo "genx". A caller testing set membership against its own input would miss every
// directory it passed. Verified on Mercurial 7.x; Sapling behaves the same way.
//
// Sharing the probe also means the two cannot drift into disagreeing: the defect the git
// pair had, where its IgnoredFiles and IgnoredPaths returned opposite answers for a
// tracked-but-ignored path.
func (v hgVCS) IgnoredFiles(ctx context.Context, dir string, paths []string) ([]string, error) {
	ignored, err := v.IgnoredPaths(ctx, dir, paths)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if ignored[p] {
			out = append(out, p)
		}
	}
	return out, nil
}

// hgChurnTemplate opens each commit with its NUL-separated node, author and record date,
// then lists that commit's files as git-shaped --name-status lines, the stream shape
// parseChangesByCommit reads, with the leading NUL sentinel supplied by the template itself.
const hgChurnTemplate = `\0{node}\0{person(author)}\0{date|rfc3339date}\n` + hgChurnFileTail

// hgChurnFileTail lists a changeset's files as git-shaped --name-status lines. Shared with
// Sapling, whose churn template is byte-identical here, the way hgCommitTemplate already
// is: Sapling kept Mercurial's template language, so a divergence between the two would be
// a typo rather than a difference either backend needs.
//
// Mercurial groups a changeset's paths by what happened to them instead of tagging each
// path, so the status letter comes from WHICH keyword emitted the path rather than from the
// path itself. {files} would be shorter but carries no status at all, and a bare path is a
// line parseNameStatus skips: churn would read as zero files touched, silently.
//
// These keywords do not detect renames, which the ChurnReporter contract allows: a rename
// arrives as a delete plus an add, costing lineage but staying correct.
const hgChurnFileTail = `{file_mods % "M\t{file}\n"}{file_adds % "A\t{file}\n"}{file_dels % "D\t{file}\n"}`

// ChangesByCommit implements types.ChurnReporter; see hgChangesByCommit.
func (v hgVCS) ChangesByCommit(ctx context.Context, dir string, commits int, since string) ([]types.CommitChange, error) {
	return hgChangesByCommit(ctx, v, "hg", hgChurnTemplate, dir, commits, since)
}

// hgArchivalMeta is the provenance file `hg archive` injects into every export. It belongs
// to no commit, so leaving it in would put a file in the exported tree that no revision
// contains, which a graph diff reads as a change.
const hgArchivalMeta = ".hg_archival.txt"

// CheckoutID is the dirstate's parent nodes. See dirstateCheckoutID.
func (hgVCS) CheckoutID(dir string) (string, bool) {
	return dirstateCheckoutID(filepath.Join(dir, ".hg"))
}

// OpenObjectBatch starts one command server for every approved source a guard
// load reads. See hgOpenObjectBatch.
func (hgVCS) OpenObjectBatch(ctx context.Context, root, rev string) (ObjectBatch, error) { //nolint:ireturn // the VCS driver is picked by detection at runtime
	return hgOpenObjectBatch(ctx, "hg", root, rev)
}

// ReadRevisionFile implements types.RevisionFileReader via `hg cat -r <rev>`. "" is `.`, hg's
// spelling of the working directory's parent: the committed revision, as HEAD is for git.
func (v hgVCS) ReadRevisionFile(ctx context.Context, root, rev, path string) (string, error) {
	if rev == "" {
		rev = "."
	}
	if err := checkRef(rev); err != nil {
		return "", err
	}
	cmd := vcsExec(ctx, "hg", "cat", "-r", rev, path)
	cmd.Dir = root
	return revFileOutput(cmd, fmt.Sprintf("hg cat -r %s %s", rev, path))
}

// ExportRevision implements types.RevisionExporter via `hg archive -t files`.
//
// Unlike Sapling's, hg's archive needs no explicit include set: `sl archive` refuses a
// whole-tree export without one, and hg does not.
func (v hgVCS) ExportRevision(ctx context.Context, dir, rev, dstDir string) error {
	return hgExportRevision(ctx, v, "hg", dir, rev, dstDir, "-X", hgArchivalMeta)
}

// StartMerge begins a merge of ref without committing it. See types.MergeStarter.
//
// `--tool internal:merge` is not a preference, it is what keeps this from HANGING. With no
// tool named, Mercurial resolves ui.merge from the user's config and will happily launch an
// interactive one; measured here, a plain `hg merge` on a conflicting file blocked until
// killed, and `--noninteractive` alone did NOT prevent it. Naming an internal tool settles
// what it can and leaves the rest marked unresolved, which is exactly the state Conflicts
// reads. Sapling needed the same treatment for the same reason.
//
// There is no --no-commit to pass, and none is needed: `hg merge` never commits.
//
// A merge already underway is refused BEFORE starting, because it cannot be detected
// afterwards: the leftover merge's own conflicts would satisfy any "did conflicts appear"
// test, and the caller would resolve against a merge of a ref it never asked for.
func (v hgVCS) StartMerge(ctx context.Context, root, ref string, as types.Person) error {
	if err := checkRef(ref); err != nil {
		return err
	}
	username, err := hgUsername(as)
	if err != nil {
		return err
	}
	if underway, err := v.mergeInProgress(ctx, root); err != nil {
		return err
	} else if underway {
		return fmt.Errorf("hg merge %s: a merge is already in progress, conclude or abandon it first", ref)
	}
	cmd := vcsExec(ctx, "hg", append(username, "--noninteractive", "merge", "--tool", "internal:merge", ref)...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	// A merge that CONFLICTS exits non-zero, and that is the case this exists to set up.
	// Having ruled out a pre-existing operation above, merge state now means THIS merge began.
	if underway, uErr := v.mergeInProgress(ctx, root); uErr == nil && underway {
		return nil
	}
	return fmt.Errorf("hg merge %s: %w", ref, withOutput(err, string(out)))
}

// mergeInProgress reports whether Mercurial has merge state recorded. `hg debugmergestate`
// prints "no merge state found" and exits 0 when there is none, so the absence has to be
// read from the output rather than the status.
func (v hgVCS) mergeInProgress(ctx context.Context, root string) (bool, error) {
	out, err := vcsOutputRaw(ctx, root, "hg", "debugmergestate")
	if err != nil {
		return false, fmt.Errorf("hg debugmergestate: %w", err)
	}
	return !strings.Contains(out, "no merge state found"), nil
}

// OperationInProgress implements types.OperationReporter. See hgOperationInProgress.
func (v hgVCS) OperationInProgress(ctx context.Context, root string) (string, error) {
	return hgOperationInProgress(root, ".hg", func() (bool, error) { return v.mergeInProgress(ctx, root) })
}

// AbortMerge abandons the in-progress merge. See types.MergeStarter.
//
// `hg merge --abort` refuses on its own when nothing is underway, unlike Sapling's
// whole-tree revert, but the guard is kept so all three backends give the same error for
// the same condition instead of three different messages from three different CLIs.
func (v hgVCS) AbortMerge(ctx context.Context, root string) error {
	underway, err := v.mergeInProgress(ctx, root)
	if err != nil {
		return err
	}
	if !underway {
		return errors.New("hg: no merge is in progress to abort")
	}
	cmd := vcsExec(ctx, "hg", "--noninteractive", "merge", "--abort")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("hg merge --abort: %w", withOutput(err, string(out)))
	}
	return nil
}

// Preserve shelves with --keep: --unknown stores untracked files, --addremove records
// deletions, and --keep leaves the working directory alone. A plain `hg shelve` REVERTS
// the tree, which is what makes it unusable here.
//
// Storing costs working-copy state (unknown files come back added, missing files come back
// scheduled for removal), so that state is read first and put back after.
func (v hgVCS) Preserve(ctx context.Context, dir string) (string, error) {
	dirty, err := v.Dirty(ctx, dir, nil)
	if err != nil {
		return "", fmt.Errorf("hg preserve: %w", err)
	}
	if !dirty {
		return "", nil
	}
	pending, err := hgReadPending(ctx, "hg", dir)
	if err != nil {
		return "", fmt.Errorf("hg preserve: %w", err)
	}
	name := shelfName()
	cmd := vcsExec(ctx, "hg", "--config", "extensions.shelve=",
		"shelve", "--keep", "--unknown", "--addremove", "--name", name, "--message", preserveMessage)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("hg preserve: shelve: %w", withOutput(err, string(out)))
	}
	// The shelf EXISTS from here, so a failed restore reports the handle rather than
	// discarding it, and NAMES the files so the state is actionable.
	if err := hgRestorePending(ctx, "hg", pending); err != nil {
		return name, fmt.Errorf("hg preserve: recorded %s, but the working copy still shows %v added and %v scheduled for removal: %w",
			name, pending.unknown, pending.missing, err)
	}
	// Pruned after the shelf exists, and its error dropped: a housekeeping failure reported
	// as a preserve failure sends a caller looking for work that is safely stored.
	_, _ = v.PrunePreserved(ctx, dir, time.Now().Add(-preserveRetention))
	return name, nil
}

// hgShelf is a shelf Preserve minted, and when its name says it did.
type hgShelf struct {
	name   string
	minted time.Time
}

// hgPreservedShelves lists the shelves Preserve minted in dir, oldest first.
func hgPreservedShelves(ctx context.Context, dir string) ([]hgShelf, error) {
	// Not --quiet, which prints bare names and so cannot say who wrote a shelf. The full
	// listing is "<name>(<age>)<spaces><message>", parsed by hgShelfListing.
	cmd := vcsExec(ctx, "hg", "--config", "extensions.shelve=", "shelve", "--list")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("shelve --list: %w", err)
	}
	var shelves []hgShelf
	for name, message := range hgShelfListing(string(out)) {
		if message != preserveMessage {
			continue
		}
		if minted, ok := shelfMinted(name); ok {
			shelves = append(shelves, hgShelf{name: name, minted: minted})
		}
	}
	// By the stamped time rather than the listing order: `hg shelve --list` prints newest first.
	slices.SortFunc(shelves, func(a, b hgShelf) int { return a.minted.Compare(b.minted) })
	return shelves, nil
}

func hgDropShelf(ctx context.Context, dir, name string) error {
	del := vcsExec(ctx, "hg", "--config", "extensions.shelve=", "shelve", "--delete", name)
	del.Dir = dir
	if out, err := del.CombinedOutput(); err != nil {
		return fmt.Errorf("shelve --delete %s: %w", name, withOutput(err, string(out)))
	}
	return nil
}

// pruneReachedShelves is [PrunePreserved] over the shelves hg's Preserve made.
// A shelf it cannot judge stays, and the failure is returned.
func pruneReachedShelves(ctx context.Context, dir, into string) ([]string, error) {
	if err := checkRequiredRevsetRef(into); err != nil {
		return nil, err
	}
	root, err := vcsOutput(ctx, dir, "hg", "root")
	if err != nil {
		return nil, fmt.Errorf("vcs prune-preserved: hg root: %w", err)
	}
	shelves, err := hgPreservedShelves(ctx, root)
	if err != nil {
		return nil, fmt.Errorf("vcs prune-preserved: %w", err)
	}
	var (
		dropped []string
		failed  []error
	)
	for _, s := range shelves {
		held, err := hgShelfReadsAs(ctx, root, s.name, into)
		if err != nil {
			failed = append(failed, fmt.Errorf("capture %s: %w", s.name, err))
			continue
		}
		if !held {
			continue
		}
		if err := hgDropShelf(ctx, root, s.name); err != nil {
			failed = append(failed, err)
			continue
		}
		dropped = append(dropped, s.name)
	}
	if err := errors.Join(failed...); err != nil {
		return dropped, fmt.Errorf("vcs prune-preserved: kept what it could not judge: %w", err)
	}
	return dropped, nil
}

// hgShelfReadsAs reports whether every path the shelf changed reads the same
// at into. The shelved commit is read from the shelf's bundle.
func hgShelfReadsAs(ctx context.Context, root, name, into string) (bool, error) {
	base := filepath.Join(root, ".hg", "shelved", name)
	info, err := os.ReadFile(base + ".shelve")
	if err != nil {
		return false, err
	}
	var node string
	for _, line := range splitLines(info) {
		if v, ok := strings.CutPrefix(line, "node="); ok {
			node = v
		}
	}
	if err := checkCommitID(node); err != nil {
		return false, err
	}
	read := func(args ...string) (string, error) {
		return vcsOutput(ctx, root, "hg", append([]string{"-R", base + ".hg", "--hidden"}, args...)...)
	}
	split, err := read("log", "-r", fmt.Sprintf("ancestor(%s, %s)", into, node), "-T", "{node}")
	if err != nil {
		return false, err
	}
	changed, err := read("status", "--no-status", "--rev", split, "--rev", node)
	if err != nil {
		return false, err
	}
	if changed == "" {
		return true, nil
	}
	args := []string{"status", "--no-status", "--rev", into, "--rev", node, "--"}
	for _, p := range splitLines([]byte(changed)) {
		args = append(args, "path:"+p)
	}
	differ, err := read(args...)
	return err == nil && differ == "", err
}

// PrunePreserved deletes the magus shelves older than before.
//
// TWO things have to agree before a shelf is in scope: the name shelfName minted, which
// carries the mint time, and the MESSAGE Preserve wrote. The name alone is not authority
// to delete, because a user can produce one without trying. `hg shelve` with no --name
// derives the shelf name from the active bookmark, so a bookmark called
// magus-1234567890-wip in a repository named magus yields a shelf shelfMinted accepts, and
// a plain `hg shelve` REVERTS the working copy, making that shelf the only copy of the
// work.
func (v hgVCS) PrunePreserved(ctx context.Context, dir string, before time.Time) ([]string, error) {
	shelves, err := hgPreservedShelves(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("hg prune-preserved: %w", err)
	}
	var dropped []string
	for _, s := range shelves {
		if !s.minted.Before(before) {
			continue
		}
		if err := hgDropShelf(ctx, dir, s.name); err != nil {
			return dropped, fmt.Errorf("hg prune-preserved: %w", err)
		}
		dropped = append(dropped, s.name)
	}
	return dropped, nil
}

// Pin implements types.CheckoutManager with the bookmark name. Mercurial keeps every
// changeset it was given, so moving the bookmark strands none.
func (v hgVCS) Pin(ctx context.Context, dir, name, rev string) (string, error) {
	return hgPin(ctx, "hg", dir, name, rev)
}

// hgPin points the bookmark name at rev for hg and Sapling. args go before the
// subcommand, as Sapling's --hidden must.
func hgPin(ctx context.Context, prog, dir, name, rev string, args ...string) (string, error) {
	if err := checkRefName("refs/" + name); err != nil {
		return "", err
	}
	if err := checkRequiredRevsetRef(rev); err != nil {
		return "", err
	}
	nodes, err := vcsOutput(ctx, dir, prog, append(args, "log", "-r", rev, "--template", `{node}\n`)...)
	if err != nil {
		return "", fmt.Errorf("%s pin %s: log -r %s: %w", prog, name, rev, err)
	}
	if nodes == "" || strings.Contains(nodes, "\n") {
		return "", fmt.Errorf("%s pin %s: %s names %d revisions, not one", prog, name, rev, len(splitLines([]byte(nodes))))
	}
	if err := runVCS(ctx, prog, dir, append(args, "bookmark", "--force", "--inactive", "--rev", nodes, "--", name)); err != nil {
		return "", fmt.Errorf("%s pin %s: %w", prog, name, err)
	}
	return nodes, nil
}

// PinUncommitted implements types.CheckoutManager by committing a diff with import
// --bypass, which writes a changeset without touching the working directory or dirstate.
// The diff needs the untracked files added, so that state is read first and put back,
// as Preserve does. The changeset is secret, so a plain push leaves it.
func (v hgVCS) PinUncommitted(ctx context.Context, dir, name string) (string, error) {
	dirty, err := v.Dirty(ctx, dir, nil)
	if err != nil {
		return "", fmt.Errorf("hg pin %s: %w", name, err)
	}
	if !dirty {
		return hgPin(ctx, "hg", dir, name, ".")
	}
	pending, err := hgReadPending(ctx, "hg", dir)
	if err != nil {
		return "", fmt.Errorf("hg pin %s: %w", name, err)
	}
	if err := runVCS(ctx, "hg", pending.root, []string{"addremove"}); err != nil {
		return "", errors.Join(fmt.Errorf("hg pin %s: %w", name, err), hgRestorePending(ctx, "hg", pending))
	}
	plain := func(args ...string) *exec.Cmd {
		cmd := vcsExec(ctx, "hg", args...)
		cmd.Dir = pending.root
		cmd.Env = append(os.Environ(), "HGPLAIN=1")
		return cmd
	}
	patch, diffErr := plain("diff", "--git").Output()
	if err := hgRestorePending(ctx, "hg", pending); err != nil {
		return "", fmt.Errorf("hg pin %s: the working copy still shows %v added and %v scheduled for removal: %w",
			name, pending.unknown, pending.missing, err)
	}
	if diffErr != nil {
		return "", fmt.Errorf("hg pin %s: diff: %w", name, diffErr)
	}
	imp := plain("import", "--bypass", "--user", "magus", "--message", pinMessage, "-")
	imp.Stdin = strings.NewReader(string(patch))
	if out, err := imp.CombinedOutput(); err != nil {
		return "", fmt.Errorf("hg pin %s: import: %w", name, withOutput(err, string(out)))
	}
	node, err := vcsOutput(ctx, pending.root, "hg", "log", "-r", "tip", "--template", "{node}")
	if err != nil {
		return "", fmt.Errorf("hg pin %s: log -r tip: %w", name, err)
	}
	if err := runVCS(ctx, "hg", pending.root, []string{"phase", "--secret", "--force", "--rev", node}); err != nil {
		return "", fmt.Errorf("hg pin %s: recorded %s, then marking it secret failed: %w", name, node, err)
	}
	return hgPin(ctx, "hg", dir, name, node)
}

// Unreferenced implements types.CheckoutManager; see hgUnreferenced.
func (v hgVCS) Unreferenced(ctx context.Context, dir string, revs ...string) ([]string, error) {
	return hgUnreferenced(ctx, "hg", dir, revs)
}

// hgUnreferenced is Unreferenced for hg and Sapling. present() answers empty for a
// revision the store lacks or hides, and only those are lost.
func hgUnreferenced(ctx context.Context, prog, dir string, revs []string) ([]string, error) {
	var loose []string
	for _, rev := range revs {
		if err := checkRequiredRevsetRef(rev); err != nil {
			return nil, err
		}
		out, err := vcsOutput(ctx, dir, prog, "log", "-r", fmt.Sprintf("present(%s)", rev), "--template", "{node}")
		if err != nil {
			return nil, fmt.Errorf("%s log -r present(%s): %w", prog, rev, err)
		}
		if out == "" {
			loose = append(loose, rev)
		}
	}
	return loose, nil
}

// hgShelfListing reads `hg shelve --list` into name -> message.
//
// The line is "<name>(<age>)<spaces><message>", and the AGE is the only delimiter: a name
// that overflows the column leaves no space before the "(". Splitting on whitespace would
// read part of a name as its message, and this pruner trusts the message.
//
// A line carrying no age is skipped rather than guessed at: a shelf whose message cannot
// be read is one magus has no grounds to delete.
func hgShelfListing(out string) map[string]string {
	shelves := make(map[string]string)
	for line := range strings.SplitSeq(out, "\n") {
		name, rest, ok := strings.Cut(strings.TrimSpace(line), "(")
		if !ok {
			continue
		}
		_, message, ok := strings.Cut(rest, ")")
		if !ok {
			continue
		}
		if name = strings.TrimSpace(name); name != "" {
			shelves[name] = strings.TrimSpace(message)
		}
	}
	return shelves
}

// CommitPushed implements types.PushStatusReporter via Mercurial's phases; see
// hgCommitPushed for why a phase answers this question exactly where git's
// reachability walk only approximates it.
func (v hgVCS) CommitPushed(ctx context.Context, dir, id string) (pushed, ok bool, err error) {
	return hgCommitPushed(ctx, "hg", dir, id)
}

// CreateCheckout implements types.CheckoutProvisioner with `hg share`, updated to rev and
// on an active bookmark named branch. The bookmark is made in the source and the share
// reads the source's bookmarks, so it outlives the share. A share records nothing in its source, so the source's .hg keeps the record Checkouts and
// RemoveCheckout read.
func (v hgVCS) CreateCheckout(ctx context.Context, root, dir, rev, branch string) error {
	if err := checkRequiredRevsetRef(rev); err != nil {
		return err
	}
	if err := checkNewCheckout(root, dir); err != nil {
		return err
	}
	share := []string{"share", "--config", "extensions.share=", "--noupdate"}
	if branch != "" {
		if err := hgRefuseTakenBookmark(ctx, root, branch); err != nil {
			return err
		}
		if err := runVCS(ctx, "hg", root, []string{"bookmark", "--inactive", "--rev", rev, "--", branch}); err != nil {
			return err
		}
		share = append(share, "--bookmarks")
	}
	if err := runVCS(ctx, "hg", root, append(share, "--", root, dir)); err != nil {
		return err
	}
	target := rev
	if branch != "" {
		if err := enableHgShareExtension(dir); err != nil {
			return errors.Join(err, os.RemoveAll(dir))
		}
		target = branch
	}
	if err := runVCS(ctx, "hg", dir, []string{"update", "--clean", "--rev", target}); err != nil {
		return errors.Join(err, os.RemoveAll(dir))
	}
	return recordMadeCheckout(ctx, hgMetaDir(root), checkoutRecord{Dir: filepath.Clean(dir), Resolved: realPath(dir)})
}

// enableHgShareExtension turns the share extension on for dir's own commands. Without it hg
// reads dir's bookmarks from dir's .hg instead of the source's, so the bookmark is missing.
func enableHgShareExtension(dir string) error {
	f, err := os.OpenFile(hgrcPath(dir), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.WriteString("\n[extensions]\nshare =\n")
	return errors.Join(werr, f.Close())
}

// hgRefuseTakenBookmark errors when root already has a bookmark called name. `hg bookmark`
// moves an existing bookmark without complaint, which would repoint another checkout's
// branch.
func hgRefuseTakenBookmark(ctx context.Context, root, name string) error {
	cmd := vcsExec(ctx, "hg", "bookmarks", "--template", "{bookmark}\\n")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("vcs: hg bookmarks in %s: %w", root, err)
	}
	if slices.Contains(strings.Split(string(out), "\n"), name) {
		return fmt.Errorf("vcs: hg bookmark %q is already taken in %s", name, root)
	}
	return nil
}

// DiscardCheckout implements types.CheckoutProvisioner. A share is made
// on no bookmark, so removing it leaves nothing to delete.
func (v hgVCS) DiscardCheckout(ctx context.Context, root, dir, _ string) error {
	return v.RemoveCheckout(ctx, root, dir)
}

// RemoveCheckout implements types.CheckoutProvisioner. A share owns
// nothing in its source, so deleting its directory removes it.
func (v hgVCS) RemoveCheckout(ctx context.Context, root, dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("vcs: checkout %q is not an absolute path", dir)
	}
	rec, ok, err := madeCheckoutAt(hgMetaDir(root), dir)
	switch {
	case err != nil:
		return err
	case !ok:
		return fmt.Errorf("vcs: %s is not a checkout CreateCheckout made", dir)
	}
	return removeAside(rec.Dir, func() error { return forgetMadeCheckout(ctx, hgMetaDir(root), rec) })
}

// Checkouts implements types.CheckoutProvisioner from the source's record.
func (v hgVCS) Checkouts(_ context.Context, root string) ([]string, error) {
	return madeCheckoutDirs(hgMetaDir(root))
}

// StrandedRevisions implements types.CheckoutProvisioner from Mercurial's phases: a public
// changeset reached a publishing remote, so only a draft one can be stranded. The shared
// store keeps every changeset, so stranded here means one nothing names once the share's
// working copy stops pointing at it.
func (v hgVCS) StrandedRevisions(ctx context.Context, dir string, bases ...string) ([]string, error) {
	if err := checkRequiredRevsetRef(bases...); err != nil {
		return nil, err
	}
	reach := "bookmark()"
	for _, b := range bases {
		reach += " or " + b
	}
	revset := fmt.Sprintf("reverse(::. and draft() and not ::(%s))", reach)
	out, err := vcsOutput(ctx, dir, "hg", "log", "-r", revset, "--template", `{node}\n`)
	if err != nil {
		return nil, fmt.Errorf("hg log -r %q: %w", revset, err)
	}
	return splitLines([]byte(out)), nil
}
