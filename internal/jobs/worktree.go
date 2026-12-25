package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/egladman/magus/internal/buildinfo"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// binaryName is the file a workspace runs its own magus from, at its root.
const binaryName = "magus"

// MirroredBinary is the magus a fork places in the checkout it makes: exe when it is the
// forking checkout's own ./magus, so the job's hooks judge with the binary its forker
// runs, and "" when exe is anywhere else, such as on PATH, where the job finds it too.
func MirroredBinary(exe, root string) string {
	if exe == "" || root == "" {
		return ""
	}
	ran, err := os.Stat(exe)
	if err != nil {
		return ""
	}
	local, err := os.Stat(filepath.Join(root, binaryName))
	if err != nil || !os.SameFile(ran, local) {
		return ""
	}
	return exe
}

// ForkWorktree makes job id's checkout at dir on branch id, or adopts a linked checkout
// already there (made false). binary (see [MirroredBinary]) is copied only where
// [BuildsItsOwnMagus] is false.
// A live job holding another made checkout is refused. An ended one releases it if removal
// loses nothing, recorded on its row. The caller records wt, or calls
// [Store.DiscardWorktree].
func (s *Store) ForkWorktree(ctx context.Context, id, dir, checkpoint, binary string) (wt job.Worktree, made bool, err error) {
	dir = filepath.Clean(dir)
	// tip and resumed come from a gone checkout: its branch head and recorded base.
	var tip, resumed string
	rows, err := s.List(ctx, job.IncludingEnded())
	if err != nil {
		return job.Worktree{}, false, err
	}
	if i := slices.IndexFunc(rows, func(r job.Job) bool { return r.ID == id }); i >= 0 && rows[i].Worktree.Standing() {
		held := *rows[i].Worktree
		gone, err := checkoutGone(held)
		if err != nil {
			return job.Worktree{}, false, err
		}
		switch {
		case gone:
			if tip, err = s.dropGoneCheckout(ctx, id, held); err != nil {
				return job.Worktree{}, false, err
			}
			resumed = held.Base
		case samePath(held.Root, dir):
			held.Kept = ""
			followed, err := s.followCheckpoint(ctx, id, held, checkpoint, false)
			return followed, false, err
		case held.Made && !rows[i].State.Terminal():
			return job.Worktree{}, false, fmt.Errorf("jobs: %s already owns the checkout %s, which its fork made and magus removes once the job ends, so fork it with `--checkout %s` or let it end first",
				id, held.Root, held.Root)
		case held.Made:
			here, err := filepath.Abs(s.root)
			if err != nil {
				return job.Worktree{}, false, err
			}
			kept := endCheckout(ctx, rows, here, rows[i], held, nil)
			// A removal can fail after the directory is gone, which leaves nothing to resume in.
			removed, err := checkoutGone(held)
			if err != nil {
				return job.Worktree{}, false, err
			}
			if !removed {
				return job.Worktree{}, false, fmt.Errorf("jobs: %s has ended (%s) and its checkout %s stands because %s: fork it with `--checkout %s` to resume in it, or push or remove what it holds and fork again",
					id, rows[i].State, held.Root, kept, held.Root)
			}
			// Left standing, a refused fork would leave the row naming an unregistered checkout.
			if _, err := s.writeWorktree(ctx, id, func(w *job.Worktree) { w.Kept, w.Removed = "", time.Now().Unix() }); err != nil {
				return job.Worktree{}, false, err
			}
			slog.InfoContext(ctx, fmt.Sprintf("job %s has ended, so its checkout %s is released: removed, holding no work", id, held.Root), attr.Notice("note"))
			resumed = held.Base
			drv, why := resolveDriver(ctx, held.Source)
			if drv == nil {
				return job.Worktree{}, false, fmt.Errorf("jobs: the checkout %s of %s is removed, and %s", held.Root, id, why)
			}
			if drv.Name() == "git" {
				if head, err := drv.FindCommit(ctx, held.Source, "refs/heads/"+id); err != nil {
					slog.InfoContext(ctx, fmt.Sprintf("the branch of %s cannot be read, so a new checkout starts at its checkpoint", id), attr.Error(err), attr.Notice("note"))
				} else {
					tip = head.ID
					slog.InfoContext(ctx, fmt.Sprintf("a new checkout of %s resumes its branch at %.12s", id, tip), attr.Notice("note"))
				}
			}
		}
	}
	if _, err := os.Stat(dir); err == nil {
		wt, err := s.adoptCheckout(ctx, id, dir)
		if err != nil {
			return job.Worktree{}, false, err
		}
		followed, err := s.followCheckpoint(ctx, id, wt, checkpoint, true)
		return followed, false, err
	}
	if tip != "" {
		checkpoint = tip
	}
	revision, digest := types.ParseCheckpointToken(checkpoint)
	if digest != "" {
		return job.Worktree{}, false, fmt.Errorf("jobs: %s's checkpoint %s carries uncommitted changes, which a new checkout made at %s would not hold: commit them, then fork at the commit",
			id, checkpoint, revision)
	}
	if revision == "" {
		// A job that names no checkpoint starts from what its forker is on; the forker's
		// uncommitted changes stay where they are.
		token, err := s.CheckoutToken(ctx)
		if err != nil {
			return job.Worktree{}, false, fmt.Errorf("%s names a checkout and no checkpoint, and the forking checkout's revision cannot be read: %w", id, err)
		}
		revision, _ = types.ParseCheckpointToken(token)
	}
	source, err := filepath.Abs(s.root)
	if err != nil {
		return job.Worktree{}, false, err
	}
	drv, why := resolveDriver(ctx, source)
	if drv == nil {
		return job.Worktree{}, false, fmt.Errorf("jobs: %s names a checkout, and %s", id, why)
	}
	base, err := drv.FindCommit(ctx, source, revision)
	if err != nil {
		return job.Worktree{}, false, fmt.Errorf("jobs: %s's checkout starts at %s, which %s cannot find: %w", id, revision, drv.Name(), err)
	}
	if err := drv.CreateCheckout(ctx, source, dir, base.ID, id); err != nil {
		return job.Worktree{}, false, fmt.Errorf("jobs: %s's checkout at %s: %w", id, dir, err)
	}
	wt = job.Worktree{Root: dir, Source: source, Base: base.ID, Created: time.Now().Unix(), Made: true}
	if resumed != "" {
		wt.Base = resumed
	}
	if binary != "" && !BuildsItsOwnMagus(dir) {
		if refusal := CleanBuildRefusal(ctx, binary, base.ID); refusal != nil {
			slog.InfoContext(ctx, fmt.Sprintf("not placing %s in %s: it is not a clean build at %.12s", binary, dir, base.ID), attr.Error(refusal), attr.Notice("note"))
			return wt, true, nil
		}
		placed, err := placeBinary(binary, dir)
		if err != nil {
			return job.Worktree{}, false, errors.Join(fmt.Errorf("placing %s in %s: %w", binary, dir, err), drv.DiscardCheckout(ctx, source, dir, base.ID))
		}
		wt.Binary = placed
	}
	return wt, true, nil
}

// checkoutGone reports whether a checkout a fork made has lost its root.
// A root that cannot be read for another reason is an error, not gone.
func checkoutGone(held job.Worktree) (bool, error) {
	if !held.Made {
		return false, nil
	}
	switch _, err := os.Stat(held.Root); {
	case err == nil:
		return false, nil
	case errors.Is(err, fs.ErrNotExist):
		return true, nil
	default:
		return false, fmt.Errorf("jobs: the checkout %s cannot be read: %w", held.Root, err)
	}
}

// dropGoneCheckout drops the registration of id's gone checkout and says the fork falls back.
// It returns the head of the job's branch, which the new checkout resumes, or "" without one.
func (s *Store) dropGoneCheckout(ctx context.Context, id string, held job.Worktree) (string, error) {
	drv, why := resolveDriver(ctx, held.Source)
	if drv == nil {
		return "", fmt.Errorf("jobs: the checkout %s of %s is gone, and %s", held.Root, id, why)
	}
	if err := drv.RemoveCheckout(ctx, held.Source, held.Root); err != nil {
		return "", fmt.Errorf("jobs: the checkout %s of %s is gone, and dropping its registration failed: %w", held.Root, id, err)
	}
	if drv.Name() != "git" {
		slog.InfoContext(ctx, fmt.Sprintf("the checkout %s of %s is gone, so this fork makes a new one at its checkpoint", held.Root, id), attr.Notice("note"))
		return "", nil
	}
	head, err := drv.FindCommit(ctx, held.Source, "refs/heads/"+id)
	if err != nil {
		slog.InfoContext(ctx, fmt.Sprintf("the checkout %s of %s is gone and its branch cannot be read, so this fork makes a new one at its checkpoint", held.Root, id), attr.Error(err), attr.Notice("note"))
		return "", nil
	}
	slog.InfoContext(ctx, fmt.Sprintf("the checkout %s of %s is gone, so this fork makes a new one on its branch at %.12s", held.Root, id, head.ID), attr.Notice("note"))
	return head.ID, nil
}

// CheckpointAtHead reports whether checkpoint's revision is dir's head
// commit, and returns that head. A checkpoint naming no revision is at
// any head.
func CheckpointAtHead(ctx context.Context, dir, checkpoint string) (head string, at bool, err error) {
	drv, why := resolveDriver(ctx, dir)
	if drv == nil {
		return "", false, errors.New(why)
	}
	h, err := drv.FindCommit(ctx, dir, "")
	if err != nil {
		return "", false, err
	}
	revision, _ := types.ParseCheckpointToken(checkpoint)
	if revision == "" {
		return h.ID, true, nil
	}
	target, err := drv.FindCommit(ctx, dir, revision)
	if err != nil {
		return h.ID, false, err
	}
	return h.ID, target.ID == h.ID, nil
}

// followCheckpoint moves wt to the revision a fork names. The job's own base
// stays put, so a retry keeps its commits. Adopting allows an ancestor of the
// head, which a child in a shared checkout names.
func (s *Store) followCheckpoint(ctx context.Context, id string, wt job.Worktree, checkpoint string, adopting bool) (job.Worktree, error) {
	revision, digest := types.ParseCheckpointToken(checkpoint)
	if revision == "" {
		return wt, nil
	}
	drv, why := resolveDriver(ctx, wt.Source)
	if drv == nil {
		return wt, fmt.Errorf("jobs: %s names the checkpoint %s for the checkout %s, and %s", id, revision, wt.Root, why)
	}
	target, err := drv.FindCommit(ctx, wt.Source, revision)
	if err != nil {
		return wt, fmt.Errorf("jobs: %s's checkpoint %s is a commit %s cannot find: %w", id, revision, drv.Name(), err)
	}
	head, err := drv.FindCommit(ctx, wt.Root, "")
	if err != nil {
		return wt, fmt.Errorf("jobs: the head of %s, the checkout of %s, cannot be read: %w", wt.Root, id, err)
	}
	if target.ID == wt.Base {
		return wt, nil
	}
	if target.ID == head.ID {
		wt.Base = head.ID
		return wt, nil
	}
	if digest != "" {
		return wt, fmt.Errorf("jobs: %s's checkpoint %s carries uncommitted changes, which %s cannot move to: commit them, then fork at the commit", id, checkpoint, wt.Root)
	}
	if err := refuseUncommitted(ctx, drv, id, wt.Root, head.ID, target.ID); err != nil {
		return wt, err
	}
	contained, err := drv.IsAncestor(ctx, wt.Root, target.ID, head.ID)
	if err != nil {
		return wt, fmt.Errorf("jobs: whether %.12s holds %.12s, the checkpoint of %s, cannot be read: %w", head.ID, target.ID, id, err)
	}
	if contained {
		if adopting {
			return wt, nil
		}
		return wt, fmt.Errorf("jobs: %s's checkout %s stays at %.12s: its checkpoint %.12s is behind that head, so moving there would leave commits behind: fork at a descendant of the head, or end the job so its next fork makes a new checkout",
			id, wt.Root, head.ID, target.ID)
	}
	// Only the driver knows its head: jj's is usually the parent of an empty @.
	if err := drv.FastForward(ctx, wt.Root, target.ID); err != nil {
		return wt, fmt.Errorf("jobs: %s's checkout %s stays at %.12s, not its checkpoint %.12s, so fork at a descendant of the head, or end the job so its next fork makes a new checkout: %w",
			id, wt.Root, head.ID, target.ID, err)
	}
	wt.Base = target.ID
	return wt, nil
}

// refuseUncommitted keeps a checkout holding work at its head. Its own ./magus
// is not work.
func refuseUncommitted(ctx context.Context, drv types.VCSDriver, id, root, head, target string) error {
	dirty, err := drv.DirtyFiles(ctx, root, nil)
	if err != nil {
		return fmt.Errorf("jobs: the status of %s, the checkout of %s, cannot be read: %w", root, id, err)
	}
	dirty = slices.DeleteFunc(dirty, func(p string) bool { return p == binaryName })
	if len(dirty) > 0 {
		return fmt.Errorf("jobs: %s's checkout %s stays at %.12s, not its checkpoint %.12s: %d path(s) in it hold uncommitted work (%s), so commit or drop them, then fork again",
			id, root, head, target, len(dirty), listPaths(dirty))
	}
	return nil
}

// CheckoutHead is the revision the checkout at dir has checked out, "" when dir
// is no checkout or its head cannot be read.
func CheckoutHead(ctx context.Context, dir string) string {
	if _, err := os.Stat(dir); err != nil {
		return ""
	}
	drv, _ := resolveDriver(ctx, dir)
	if drv == nil {
		return ""
	}
	head, err := drv.FindCommit(ctx, dir, "")
	if err != nil {
		return ""
	}
	return head.ID
}

// StartCheckpoint is the checkpoint a job starts from in wt: declared, or
// wt's head when declared names no revision. A re-fork into a checkout that
// holds the job's own commits keeps declared, so wait still reads those
// commits as the job's work. An unread head leaves declared, else wt.Base.
func StartCheckpoint(ctx context.Context, declared string, wt job.Worktree) string {
	head, _, err := CheckpointAtHead(ctx, wt.Root, declared)
	revision, _ := types.ParseCheckpointToken(declared)
	switch {
	case head == "" && revision == "":
		return wt.Base
	case head == "" || err != nil || revision != "":
		return declared
	}
	return head
}

// RowLive reports whether job id has a row that has not ended, which a fork
// updates rather than declares.
func (s *Store) RowLive(ctx context.Context, id string) (bool, error) {
	rows, err := s.dry().List(ctx, job.Swept())
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(rows, func(r job.Job) bool { return r.ID == id })
	return i >= 0 && !rows[i].State.Terminal(), nil
}

// PlaceBuiltBinary copies into dir a ./magus built at base with nothing
// uncommitted: the first of exes, else one a standing checkout at base holds.
// It returns the source, or "" when none is. Each candidate's own version
// says what it holds, since a binary can outlive its row's base. dir's own
// ./magus may be anyone's build, so it is skipped.
func (s *Store) PlaceBuiltBinary(ctx context.Context, base, dir string, exes ...string) (string, error) {
	rows, err := s.List(ctx, job.IncludingEnded())
	if err != nil {
		return "", err
	}
	candidates := slices.Clone(exes)
	for _, r := range rows {
		if r.Worktree.Standing() && r.Worktree.Base == base && r.Worktree.Binary != "" {
			candidates = append(candidates, r.Worktree.Binary)
		}
	}
	dst := filepath.Join(dir, binaryName)
	var asked []string
	for _, bin := range candidates {
		if bin == "" || samePath(bin, dst) || slices.ContainsFunc(asked, func(a string) bool { return samePath(a, bin) }) {
			continue
		}
		asked = append(asked, bin)
		if CleanBuildRefusal(ctx, bin, base) != nil {
			continue
		}
		if _, err := placeBinary(bin, dir); err != nil {
			return "", fmt.Errorf("placing %s in %s: %w", bin, dir, err)
		}
		return bin, nil
	}
	return "", nil
}

// builtVersion is what `magus version -o json` says about a build.
type builtVersion struct {
	Version  string `json:"version"`
	Commit   string `json:"commit"`
	Dirty    bool   `json:"dirty"`
	Embedded struct {
		Contract string `json:"contract_sha256"`
	} `json:"embedded"`
}

// askVersion is what the magus at bin says about its build, or why it
// cannot say.
func askVersion(ctx context.Context, bin string) (builtVersion, error) {
	var v builtVersion
	if bin == "" {
		return v, errors.New("no binary was named")
	}
	out, err := buildinfo.ProbeVersion(ctx, bin, "json")
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return v, fmt.Errorf("reading what it says of its build: %w", err)
	}
	return v, nil
}

// CleanBuildRefusal says why the magus at bin is not a clean build at base,
// nil when it is. It asks bin itself, so a binary that cannot answer is
// refused. A build that reports dirty, or whose version ends in -dirty, held
// uncommitted changes, so base is not its source.
func CleanBuildRefusal(ctx context.Context, bin, base string) error {
	v, err := askVersion(ctx, bin)
	switch {
	case err != nil:
		return fmt.Errorf("it does not say what it was built from: %w", err)
	case v.Commit != base:
		return fmt.Errorf("it was built at %.12s, not at %.12s", v.Commit, base)
	case v.Dirty || strings.HasSuffix(v.Version, "-dirty"):
		return fmt.Errorf("it was built at %.12s from a tree with uncommitted changes", base)
	}
	return nil
}

// BinaryContract is the contract digest the magus at bin was built with,
// "" when it cannot say. A binary built before the digest existed says "".
func BinaryContract(ctx context.Context, bin string) string {
	v, _ := askVersion(ctx, bin)
	return v.Embedded.Contract
}

// InstallProjects is the comma-joined projects with an install target that own
// a file row writes, "none" when no such project does. A project whose spells
// are unresolved cannot list its targets, so it is left out. So is a project
// whose directory checkout lacks: the workspace loads once per process, so the
// checkout's own declarations cannot be read, and a missing directory is the
// signal that its revision predates the project.
func InstallProjects(root, checkout string, row job.Job, projects []*types.Project) string {
	if row.ReadOnly {
		return noInstall
	}
	var found []string
	for _, f := range writtenFiles(root, row) {
		p := owningProject(projects, f)
		if p != nil && runsTarget(p, "install") && !slices.Contains(found, p.Path) && dirExists(filepath.Join(checkout, filepath.FromSlash(p.Path))) {
			found = append(found, p.Path)
		}
	}
	if len(found) == 0 {
		return noInstall
	}
	slices.Sort(found)
	return strings.Join(found, ",")
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// InstallTargets is the sorted paths of the projects that declare an install
// target. A project whose spells are unresolved cannot list its targets, so it
// is left out.
func InstallTargets(projects []*types.Project) []string {
	found := []string{}
	for _, p := range projects {
		if runsTarget(p, "install") {
			found = append(found, p.Path)
		}
	}
	slices.Sort(found)
	return found
}

// noInstall is what a checkout.bootstrap hook's --install reads as no project.
const noInstall = "none"

// BuildsItsOwnMagus reports whether the checkout at dir declares a
// checkout.bootstrap hook and holds it, and so builds its ./magus from its own
// sources instead of taking a copy. A magus.yaml that does not load reads as
// no hook, leaving the copy.
func BuildsItsOwnMagus(dir string) bool {
	hook, err := CheckoutHook(dir)
	if err != nil || hook == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(hook)))
	return err == nil && info.Mode().IsRegular()
}

// adoptCheckout records dir, a standing linked checkout of this repository, as job id's:
// nothing is made or placed, and its base is what it has checked out. Its source is the
// primary checkout, so removing it once the job ends never runs from inside it.
func (s *Store) adoptCheckout(ctx context.Context, id, dir string) (job.Worktree, error) {
	source, err := filepath.Abs(s.root)
	if err != nil {
		return job.Worktree{}, err
	}
	drv, why := resolveDriver(ctx, source)
	if drv == nil {
		return job.Worktree{}, fmt.Errorf("jobs: %s names the checkout %s, and %s", id, dir, why)
	}
	registered, err := drv.RegisteredCheckouts(ctx, source)
	if err != nil {
		return job.Worktree{}, fmt.Errorf("jobs: %s names the checkout %s, and the checkouts %s registers cannot be read: %w", id, dir, drv.Name(), err)
	}
	i := slices.IndexFunc(registered, func(c types.RegisteredCheckout) bool { return !c.Primary && samePath(c.Root, dir) })
	p := slices.IndexFunc(registered, func(c types.RegisteredCheckout) bool { return c.Primary })
	if i < 0 || p < 0 {
		return job.Worktree{}, fmt.Errorf("jobs: %s names %s as its checkout, which exists and is not a linked checkout of this repository: name a directory that does not exist yet, which the fork makes, or a linked checkout to adopt",
			id, dir)
	}
	wt := job.Worktree{Root: dir, Source: registered[p].Root, Base: registered[i].Head, Created: time.Now().Unix()}
	if info, err := os.Stat(filepath.Join(dir, binaryName)); err == nil && info.Mode().IsRegular() {
		wt.Binary = filepath.Join(dir, binaryName)
	}
	return wt, nil
}

// CheckoutPreparation describes how a writable job can leave detached HEAD.
// Argv is an action its holder can take without forcing a branch update.
type CheckoutPreparation struct {
	Reason string
	Argv   []string
}

// GitCheckoutPreparation reads the checkout and the fork's destination.
// Taking the job alone gives no authority to choose a delivery branch.
func GitCheckoutPreparation(ctx context.Context, row job.Job, root string, driver types.VCSDriver) CheckoutPreparation {
	if row.ReadOnly || driver == nil || driver.Name() != "git" {
		return CheckoutPreparation{}
	}
	ref, err := driver.Ref(ctx, root)
	if err != nil {
		return CheckoutPreparation{Reason: fmt.Sprintf("before editing, inspect the checkout at %s: %v", root, err)}
	}
	if ref != "" {
		return CheckoutPreparation{}
	}
	reason := root + " has no branch checked out; before editing, "
	if !row.Worktree.Standing() || !samePath(row.Worktree.Root, root) || !samePath(row.CheckoutRoot, root) || !driver.IsSecondaryCheckout(root) {
		return CheckoutPreparation{Reason: reason + "ask the orchestrator to record a writable linked checkout for this job."}
	}
	heads, err := driver.BranchHeads(ctx, root)
	if err != nil {
		return CheckoutPreparation{Reason: fmt.Sprintf("%sinspect the local branches: %v", reason, err)}
	}
	argv := []string{"git", "-C", root, "switch"}
	tip, exists := heads[row.ID]
	if !exists {
		return CheckoutPreparation{Reason: reason + "create the job branch at this HEAD.", Argv: append(argv, "-c", row.ID)}
	}
	checkouts, err := driver.RegisteredCheckouts(ctx, root)
	if err != nil {
		return CheckoutPreparation{Reason: fmt.Sprintf("%sinspect the registered checkouts: %v", reason, err)}
	}
	var head string
	for _, checkout := range checkouts {
		if samePath(checkout.Root, root) {
			head = checkout.Head
			continue
		}
		branch, err := driver.Ref(ctx, checkout.Root)
		if err != nil {
			return CheckoutPreparation{Reason: fmt.Sprintf("%sask the orchestrator to inspect checkout %s: %v", reason, checkout.Root, err)}
		}
		if branch == row.ID {
			return CheckoutPreparation{Reason: fmt.Sprintf("%sask the orchestrator to reconcile %s, already checked out in %s.", reason, row.ID, checkout.Root)}
		}
	}
	if head == "" || tip != head {
		return CheckoutPreparation{Reason: fmt.Sprintf("%sask the orchestrator to reconcile branch %s at %s with this HEAD.", reason, row.ID, tip)}
	}
	return CheckoutPreparation{Reason: reason + "attach the job branch at this HEAD.", Argv: append(argv, row.ID)}
}

// String renders the preparation with checkout paths quoted for a shell.
func (p CheckoutPreparation) String() string {
	if len(p.Argv) == 0 {
		return p.Reason
	}
	words := make([]string, len(p.Argv))
	for i, arg := range p.Argv {
		words[i] = shellQuote(arg)
	}
	return fmt.Sprintf("%s Run `%s`.", p.Reason, strings.Join(words, " "))
}

// OwnedCheckout is the root of the standing checkout a row records that dir lies in, "" when
// no row records one there.
func (s *Store) OwnedCheckout(ctx context.Context, dir string) (string, error) {
	rows, err := s.List(ctx, job.IncludingEnded())
	if err != nil {
		return "", err
	}
	for _, r := range rows {
		if r.Worktree.Standing() && within(dir, r.Worktree.Root) {
			return r.Worktree.Root, nil
		}
	}
	return "", nil
}

// ParentCheckout is the checkout job parent works in when it is not here: the one its fork
// made or adopted (bound true, so a child inherits it), else the one it was taken in (bound
// false). It is "" when parent is unknown, works here, or has not been taken.
func (s *Store) ParentCheckout(ctx context.Context, here, parent string) (dir string, bound bool, err error) {
	rows, err := s.List(ctx, job.IncludingEnded())
	if err != nil {
		return "", false, err
	}
	i := slices.IndexFunc(rows, func(r job.Job) bool { return r.ID == parent })
	if i < 0 {
		return "", false, nil
	}
	bound = rows[i].Worktree.Standing()
	dir = heldCheckout(rows[i])
	if dir == "" || samePath(dir, here) {
		return "", false, nil
	}
	return dir, bound, nil
}

// LinkedCheckout reports whether dir is the top of a linked checkout of this store's
// repository, one that is not its primary.
func (s *Store) LinkedCheckout(ctx context.Context, dir string) (bool, error) {
	source, err := filepath.Abs(s.root)
	if err != nil {
		return false, err
	}
	drv, why := resolveDriver(ctx, source)
	if drv == nil {
		return false, errors.New(why)
	}
	registered, err := drv.RegisteredCheckouts(ctx, source)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(registered, func(c types.RegisteredCheckout) bool { return !c.Primary && samePath(c.Root, dir) }), nil
}

// mainPackage is the package the relink builds into ./magus. It names
// magus's own main package: no workspace declares where a binary links from.
const mainPackage = "./cmd/magus"

// ChangedBuildInputs are the paths differing between commits from and to,
// in the checkout at root, that relinkScopes matches. Each side's changes
// since the two diverged count. It fails when either commit or the scopes
// cannot be read, so unknown inputs never match. Equal commits run nothing.
func ChangedBuildInputs(ctx context.Context, drv types.VCSDriver, root string, projects []*types.Project, from, to string) ([]string, error) {
	if from == to {
		return nil, nil
	}
	var changed []string
	for _, side := range [][2]string{{from, to}, {to, from}} {
		files, err := drv.RangeFiles(ctx, root, side[0], side[1], nil)
		if err != nil {
			return nil, fmt.Errorf("jobs: the paths %s changed since %s: %w", side[1], side[0], err)
		}
		changed = append(changed, files...)
	}
	slices.Sort(changed)
	changed = slices.Compact(changed)
	scopes, err := relinkScopes(ctx, projects, root)
	if err != nil {
		return nil, err
	}
	return buildInputs(changed, scopes), nil
}

// relinkScopes are the root-relative globs, "!" excluding, that the spells
// of the project relinking ./magus print for [mainPackage]. A missing target
// or export, or a failed command, leaves the build inputs unknown.
func relinkScopes(ctx context.Context, projects []*types.Project, root string) ([]string, error) {
	p := relinkingProject(projects)
	if p == nil {
		return nil, fmt.Errorf("jobs: no target in %s relinks ./%s, so the build inputs of ./%s are unknown", root, binaryName, binaryName)
	}
	dir := filepath.Join(root, filepath.FromSlash(p.Path))
	var scopes []string
	declared := false
	for _, sp := range p.ResolvedSpells {
		c := sp.Scopes()
		if c == nil {
			continue
		}
		declared = true
		listed, err := runScopes(ctx, sp.Name(), *c, dir)
		if err != nil {
			return nil, err
		}
		found, err := parseScopes(sp.Name(), listed, root, dir)
		if err != nil {
			return nil, err
		}
		scopes = append(scopes, found...)
	}
	if !declared {
		return nil, fmt.Errorf("jobs: no spell bound to project %s, which relinks ./%s, declares mgs_getScopes, so the build inputs of ./%s are unknown",
			p.Path, binaryName, binaryName)
	}
	slices.Sort(scopes)
	return slices.Compact(scopes), nil
}

// relinkingProject is the project with a target relinking ./magus, or nil.
func relinkingProject(projects []*types.Project) *types.Project {
	for _, p := range projects {
		for _, pol := range p.TargetPolicies {
			if pol.Relinks != "" && path.Clean(pol.Relinks) == binaryName {
				return p
			}
		}
	}
	return nil
}

func runScopes(ctx context.Context, spell string, c spell.Command, dir string) (string, error) {
	argv := append(slices.Clone(c.Args), mainPackage)
	cmd := exec.CommandContext(ctx, c.Bin, argv...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("jobs: the %s spell's mgs_getScopes, `%s %s` in %s, says %q: %w",
			spell, c.Bin, strings.Join(argv, " "), dir, strings.TrimSpace(stderr.String()), err)
	}
	return string(out), nil
}

// parseScopes reads listed, one glob per line, absolute or relative to dir,
// as globs relative to root. A glob outside root drops out: a lockfile
// pins what lies there.
func parseScopes(spell, listed, root, dir string) ([]string, error) {
	base := filepath.Clean(root)
	var scopes []string
	for line := range strings.Lines(listed) {
		glob := strings.TrimSpace(line)
		if glob == "" {
			continue
		}
		pattern, excluded := strings.CutPrefix(glob, "!")
		if !filepath.IsAbs(pattern) {
			pattern = filepath.Join(dir, pattern)
		}
		rel, ok := strings.CutPrefix(filepath.Clean(pattern), base+string(filepath.Separator))
		if !ok {
			continue
		}
		rel = filepath.ToSlash(rel)
		if !doublestar.ValidatePattern(rel) {
			return nil, fmt.Errorf("jobs: the %s spell's mgs_getScopes printed %q, which is not a glob", spell, glob)
		}
		if excluded {
			rel = "!" + rel
		}
		scopes = append(scopes, rel)
	}
	return scopes, nil
}

// buildInputs are the paths in changed that scopes reach.
func buildInputs(changed, scopes []string) []string {
	var inputs []string
	for _, p := range changed {
		if isBuildInput(p, scopes) {
			inputs = append(inputs, p)
		}
	}
	return inputs
}

// isBuildInput reports whether a glob of scopes matches p and no "!" one does.
func isBuildInput(p string, scopes []string) bool {
	included := false
	for _, s := range scopes {
		if pattern, excluded := strings.CutPrefix(s, "!"); excluded {
			if doublestar.MatchUnvalidated(pattern, p) {
				return false
			}
			continue
		}
		included = included || doublestar.MatchUnvalidated(s, p)
	}
	return included
}

// NoCheckoutHook says that a workspace declares no checkout.bootstrap hook.
const NoCheckoutHook = "no checkout.bootstrap declared"

// CheckoutHook is the checkout.bootstrap script the workspace at root declares
// in its own magus.yaml, slash-separated, or "" when it declares none. A path
// that leaves root is an error.
func CheckoutHook(root string) (string, error) {
	cfg, err := config.LoadWorkspaceOnly(root)
	if err != nil {
		return "", fmt.Errorf("jobs: read checkout.bootstrap in %s: %w", root, err)
	}
	hook := cfg.Checkout.Bootstrap
	if hook == "" {
		return "", nil
	}
	if !filepath.IsLocal(filepath.FromSlash(hook)) {
		return "", fmt.Errorf("jobs: checkout.bootstrap %q in %s leaves the workspace", hook, root)
	}
	return path.Clean(filepath.ToSlash(hook)), nil
}

// CheckoutBootstrap is the command that runs hook, a workspace's
// checkout.bootstrap, on dir. An empty hook is [NoCheckoutHook].
func CheckoutBootstrap(hook, dir string) string {
	if hook == "" {
		return NoCheckoutHook
	}
	return fmt.Sprintf("./magus buzz %s -- -C %s", hook, dir)
}

// RunsCheckoutHook reports whether script, the file a `magus buzz` call
// names, is hook. An empty hook matches nothing.
func RunsCheckoutHook(script, hook string) bool {
	return hook != "" && strings.HasSuffix(path.Clean("/"+script), "/"+hook)
}

// LandingBootstrap is [CheckoutBootstrap] for the store's own checkout, where a fork with no
// checkout of its own lands, when exe is that checkout's ./magus and was built before the Go
// build inputs of checkpoint ([ChangedBuildInputs]); "" when exe is any other magus, such as
// one on PATH, or no build input differs. checkpoint "" is the checkout's own revision. A
// build that records no commit, and commits or packages that cannot be read, are errors:
// whether the binary judges the job's tree cannot then be told.
func (s *Store) LandingBootstrap(ctx context.Context, exe, checkpoint string) (string, error) {
	if MirroredBinary(exe, s.root) == "" {
		return "", nil
	}
	build := types.MagusBuildFromContext(ctx)
	if build.Commit == "" || build.Commit == "unknown" {
		return "", fmt.Errorf("jobs: %s records no commit it was built from, so whether it judges the job's checkpoint cannot be told", exe)
	}
	revision, _ := types.ParseCheckpointToken(checkpoint)
	if revision == "" {
		token, err := s.CheckoutToken(ctx)
		if err != nil {
			return "", err
		}
		revision, _ = types.ParseCheckpointToken(token)
	}
	root, err := filepath.Abs(s.root)
	if err != nil {
		return "", err
	}
	drv, why := resolveDriver(ctx, root)
	if drv == nil {
		return "", fmt.Errorf("jobs: %s", why)
	}
	built, err := drv.FindCommit(ctx, root, build.Commit)
	if err != nil {
		return "", fmt.Errorf("jobs: %s was built at %s, which %s cannot find: %w", exe, build.Commit, drv.Name(), err)
	}
	base, err := drv.FindCommit(ctx, root, revision)
	if err != nil {
		return "", fmt.Errorf("jobs: the checkpoint %s is a commit %s cannot find: %w", revision, drv.Name(), err)
	}
	ws, missing := s.loadedWorkspace()
	if missing != "" {
		return "", fmt.Errorf("jobs: the build inputs of ./%s are unknown, since %s", binaryName, missing)
	}
	inputs, err := ChangedBuildInputs(ctx, drv, root, ws.Projects, built.ID, base.ID)
	if err != nil || len(inputs) == 0 {
		return "", err
	}
	hook, err := CheckoutHook(root)
	if err != nil {
		return "", err
	}
	return CheckoutBootstrap(hook, root), nil
}

// reviewFetchRemote is the remote [ReviewCheckout.Checkout] fetches a ref from.
// Only git fetches a ref by name, and its default remote is origin.
const reviewFetchRemote = "origin"

// skippedBootstrap is the hook note a checkout made with no bootstrap carries.
const skippedBootstrap = "--no-bootstrap: nothing ran in the checkout"

// ReviewCheckoutRecord is what `magus vcs checkout -o json` prints. The
// console's CheckoutPull reads it, so its field names are fixed.
type ReviewCheckoutRecord struct {
	Path      string          `json:"path"`
	Revision  string          `json:"revision"`
	VCS       string          `json:"vcs"`
	Bootstrap ReviewBootstrap `json:"bootstrap"`
	Remove    string          `json:"remove"`
}

// ReviewBootstrap says what readied a review checkout. Install lists the
// projects whose install target ran there, Hook the checkout.bootstrap that ran
// or was skipped, and HookNote why none ran.
type ReviewBootstrap struct {
	Ran       bool     `json:"ran"`
	Install   []string `json:"install"`
	Harnesses bool     `json:"harnesses"`
	Hook      string   `json:"hook"`
	HookNote  string   `json:"hook_note"`
}

// ReviewCheckout makes checkouts of one revision each, for review, under Base.
// Root is the workspace asking. Installs lists the projects in a checkout that
// declare an install target, and Magus runs magus with args in a directory.
type ReviewCheckout struct {
	Root     string
	Base     string
	Driver   types.VCSDriver
	Installs func(ctx context.Context, dir string) ([]string, error)
	Magus    func(ctx context.Context, dir string, args ...string) error
}

// removeReviewCommand is the command that removes the review checkout at dir.
func removeReviewCommand(dir string) string {
	return "magus vcs checkout --remove " + dir
}

// Checkout fetches ref from [reviewFetchRemote] when it is set, makes a
// detached checkout of rev at Base/checkout-<short rev>, and readies it unless
// noBootstrap. Neither the fetch nor the checkout runs the revision's code.
// A step that fails once the checkout exists keeps it, and the error names
// the command that removes it.
func (r ReviewCheckout) Checkout(ctx context.Context, rev, ref string, noBootstrap bool) (ReviewCheckoutRecord, error) {
	if ref != "" {
		if _, err := r.Driver.FetchRef(ctx, r.Root, reviewFetchRemote, ref); err != nil {
			return ReviewCheckoutRecord{}, fmt.Errorf("vcs checkout: fetch %s from %s: %w", ref, reviewFetchRemote, err)
		}
	}
	commit, err := r.Driver.FindCommit(ctx, r.Root, rev)
	if err != nil {
		return ReviewCheckoutRecord{}, fmt.Errorf("vcs checkout: %s cannot find %s: %w", r.Driver.Name(), rev, err)
	}
	if err := os.MkdirAll(r.Base, 0o755); err != nil {
		return ReviewCheckoutRecord{}, fmt.Errorf("vcs checkout: %w", err)
	}
	dir := filepath.Join(r.Base, "checkout-"+ShortRevision(commit.ID))
	if err := r.Driver.CreateCheckout(ctx, r.Root, dir, commit.ID, ""); err != nil {
		return ReviewCheckoutRecord{}, fmt.Errorf("vcs checkout: %s cannot check out %s at %s: %w", r.Driver.Name(), commit.ID, dir, err)
	}
	rec := ReviewCheckoutRecord{Path: dir, Revision: commit.ID, VCS: r.Driver.Name(), Remove: removeReviewCommand(dir)}
	rec.Bootstrap, err = r.bootstrap(ctx, dir, noBootstrap)
	if err != nil {
		return rec, fmt.Errorf("vcs checkout: readying %s failed, so it stays, and `%s` removes it: %w", dir, rec.Remove, err)
	}
	return rec, nil
}

// bootstrap runs the declared install targets in dir, then the harness
// install, then Root's checkout.bootstrap hook from Root.
func (r ReviewCheckout) bootstrap(ctx context.Context, dir string, skip bool) (ReviewBootstrap, error) {
	hook, err := CheckoutHook(r.Root)
	rec := ReviewBootstrap{Install: []string{}, Hook: hook}
	switch {
	case err != nil:
		return rec, err
	case skip:
		rec.HookNote = skippedBootstrap
		return rec, nil
	}
	rec.Ran = true
	projects, err := r.Installs(ctx, dir)
	if err != nil {
		return rec, err
	}
	for _, p := range projects {
		if err := r.Magus(ctx, dir, "run", "install", p); err != nil {
			return rec, fmt.Errorf("magus run install %s: %w", p, err)
		}
		rec.Install = append(rec.Install, p)
	}
	if err := r.Magus(ctx, dir, "agent", "harness", "install"); err != nil {
		return rec, fmt.Errorf("magus agent harness install: %w", err)
	}
	rec.Harnesses = true
	if hook == "" {
		rec.HookNote = NoCheckoutHook
		return rec, nil
	}
	if err := r.Magus(ctx, r.Root, "buzz", hook, "--", "-C", dir, "--install", noInstall); err != nil {
		return rec, fmt.Errorf("`%s`: %w", CheckoutBootstrap(hook, dir), err)
	}
	return rec, nil
}

// Remove removes the review checkout at dir, which must lie under Base.
func (r ReviewCheckout) Remove(ctx context.Context, dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("vcs checkout --remove: %w", err)
	}
	if rel, err := filepath.Rel(r.Base, abs); err != nil || rel == "." || !filepath.IsLocal(rel) {
		return fmt.Errorf("vcs checkout --remove: %s is not under %s, where magus vcs checkout makes its checkouts", abs, r.Base)
	}
	if err := r.Driver.RemoveCheckout(ctx, r.Root, abs); err != nil {
		return fmt.Errorf("vcs checkout --remove: %s cannot remove %s: %w", r.Driver.Name(), abs, err)
	}
	return nil
}

// ShortRevision is the first twelve characters of a revision id.
func ShortRevision(id string) string {
	return id[:min(len(id), 12)]
}

// DiscardWorktree removes a checkout [Store.ForkWorktree] just made for a fork that was then
// refused, before anything ran in it.
// Its branch goes too while it sits at the base and another ref reaches that commit.
func (s *Store) DiscardWorktree(ctx context.Context, wt job.Worktree) error {
	drv, why := resolveDriver(ctx, wt.Source)
	if drv == nil {
		return fmt.Errorf("jobs: the checkout %s stays, since %s", wt.Root, why)
	}
	return drv.DiscardCheckout(ctx, wt.Source, wt.Root, wt.Base)
}

// placeBinary copies bin into dir by temp and rename, never in place: on darwin a later
// exec of an executable rewritten in place is killed.
func placeBinary(bin, dir string) (string, error) {
	body, err := os.ReadFile(bin)
	if err != nil {
		return "", err
	}
	dst := filepath.Join(dir, binaryName)
	return dst, file.WriteFileAtomic(dst, body, 0o755)
}

// BinaryDigest is the content hash of the file at bin, "sha256:<hex>".
func BinaryDigest(bin string) (string, error) {
	f, err := os.Open(bin)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("jobs: hash %s: %w", bin, err)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// digestCacheName is the file beside the job store that keeps each judging
// binary's hash, so every checkout of the repository shares one.
const digestCacheName = "binary-digests.jsonl"

// binaryDigest is one hash of the file at Path. It holds while the file keeps
// the identity, size and modification time it was hashed under. A writer can
// forge all three, which ADR 0045 section 1 accepts.
type binaryDigest struct {
	Path   string `json:"path"`
	Ino    uint64 `json:"ino,omitempty"`
	Size   int64  `json:"size"`
	ModNs  int64  `json:"mod_ns"`
	Digest string `json:"digest"`
}

func (d binaryDigest) describes(fi os.FileInfo) bool {
	ino, _, _ := file.Identity(fi)
	return d.Size == fi.Size() && d.ModNs == fi.ModTime().UnixNano() && d.Ino == ino
}

// CachedBinaryDigest is [BinaryDigest] read through the cache beside the store. The
// cache is keyed by bin's resolved path, inode, size and modification time, so a
// rewritten ./magus is rehashed. The cache is never the authority. One that does not
// read is rehashed.
func (s *Store) CachedBinaryDigest(bin string) (string, error) {
	if s.err != nil {
		return "", s.err
	}
	// Stat before the hash: a write in between changes what the next stat sees.
	fi, err := os.Stat(bin)
	if err != nil {
		return "", err
	}
	cache, err := digestCache(filepath.Join(filepath.Dir(s.path), digestCacheName))
	if err != nil {
		return "", err
	}
	entries, _ := cache.Load() // an unreadable cache is rehashed
	key := resolved(bin)
	for _, e := range entries {
		if e.Path == key && e.describes(fi) {
			return e.Digest, nil
		}
	}
	digest, err := BinaryDigest(bin)
	if err != nil {
		return "", err
	}
	ino, _, _ := file.Identity(fi)
	entry := binaryDigest{Path: key, Ino: ino, Size: fi.Size(), ModNs: fi.ModTime().UnixNano(), Digest: digest}
	_ = cache.Update(context.Background(), func([]binaryDigest) []binaryDigest { return []binaryDigest{entry} }) // a miss rehashes
	return digest, nil
}

// digestCache is the JSON Lines store at path, keyed by binary path.
func digestCache(path string) (file.JSONL[binaryDigest], error) {
	return file.NewJSONL(lines.Config[binaryDigest]{Log: slog.With(attr.Component("magus")), Path: path, Perm: 0o644, Key: func(d binaryDigest) string { return d.Path }})
}

// Unpinned is why the root's hook may not hand a call to a binary on a row's
// pin alone.
type Unpinned struct {
	// Why is the refusal, "" when a live row pins the binary.
	Why string
	// Unheld marks a refusal where no live row works in the binary's checkout
	// at all, so no worker there chose it.
	Unheld bool
	// Holders are the live rows working in the binary's checkout when none
	// records it. Their authorities are the commits the root approved there.
	Holders []job.Job
}

// PinRefusal says why the root's hook may not hand a call to bin. It may when
// a live row's standing checkout records bin as its Binary and bin still
// hashes to that row's BinaryDigest. A recorded binary whose bytes moved
// names no holders: its pin is the stronger record, so it stays refused.
func (s *Store) PinRefusal(ctx context.Context, bin string) (Unpinned, error) {
	rows, err := s.PinAuthorities(ctx)
	if err != nil {
		return Unpinned{}, err
	}
	live := slices.DeleteFunc(rows, func(r job.Job) bool { return !r.State.Live() })
	// Only a holder still editing works in a checkout. A row its holder left
	// with no digest pinned no bytes, so it holds nothing once it exits.
	pinning := slices.DeleteFunc(slices.Clone(live), func(r job.Job) bool {
		return !r.Worktree.Standing() || !samePath(r.Worktree.Binary, bin) || !Editing(r) && r.Worktree.BinaryDigest == ""
	})
	if len(pinning) == 0 {
		checkout := filepath.Dir(bin)
		holders := slices.DeleteFunc(slices.Clone(live), func(r job.Job) bool {
			return !Editing(r) || !samePath(r.CheckoutRoot, checkout) && (!r.Worktree.Standing() || !samePath(r.Worktree.Root, checkout))
		})
		if len(holders) > 0 {
			why := fmt.Sprintf("job %s works in its checkout, and no live job row records it as its checkout's binary", holders[0].ID)
			// PinBinary pins only a row that owns a standing worktree there.
			if i := slices.IndexFunc(holders, func(r job.Job) bool { return r.Worktree.Standing() && samePath(r.Worktree.Root, checkout) }); i >= 0 {
				why = fmt.Sprintf("job %s works in its checkout, and no live job row records it as its checkout's binary until the root or an unleased caller runs `%s`",
					holders[i].ID, PinCommand(holders[i].ID))
			}
			return Unpinned{Why: why, Holders: holders}, nil
		}
		return Unpinned{Why: "no live job row records it as its checkout's binary", Unheld: true}, nil
	}
	digest, err := s.CachedBinaryDigest(bin)
	if err != nil {
		return Unpinned{}, err
	}
	if slices.ContainsFunc(pinning, func(r job.Job) bool { return r.Worktree.BinaryDigest == digest }) {
		return Unpinned{}, nil
	}
	return Unpinned{Why: fmt.Sprintf("its bytes do not hash to what job %s pins, so neither its fork, its placement nor its integrator wrote it last; the root or an unleased caller pins them with `%s`",
		pinning[0].ID, PinCommand(pinning[0].ID))}, nil
}

// PinCommand is the line that records the hash of the ./magus in job id's checkout,
// as [Store.PinBinary] does. Only the root or the row's integrator may run it.
func PinCommand(id string) string {
	return fmt.Sprintf("./%s job pin %s", binaryName, id)
}

// pinnerRefusal says why actor may not pin the binary that judges row, nil
// when it may. The root pins any row, and an integrator its own. A worker that
// pinned its own build would pick its judge.
func pinnerRefusal(actor job.Actor, row job.Job) error {
	if actor.Bound() && (actor.Lease != row.ID || len(row.Integrates) == 0) {
		return refuse(actor, row.ID, "only the root and a row's own integrator pin the binary that judges it, and a worker that pinned its own build would pick its judge")
	}
	return nil
}

// AdoptedPinRefusal says why a fork of row by s's caller may not pin the
// ./magus the adopted checkout wt holds, nil when it may. That caller must be
// one [Store.PinBinary] allows. The binary must read wt's tree, as reads says,
// and be a clean build at wt's base. The contract reader sits above this
// package.
func (s *Store) AdoptedPinRefusal(ctx context.Context, row job.Job, wt job.Worktree, reads func(ctx context.Context, bin, root string) bool) error {
	if err := pinnerRefusal(s.Actor(), row); err != nil {
		return err
	}
	if !reads(ctx, wt.Binary, wt.Root) {
		return errors.New("it was not built from the contract the checkout's tree carries")
	}
	return CleanBuildRefusal(ctx, wt.Binary, wt.Base)
}

// PinBinary records the hash ./magus in job id's checkout has now on every
// live row standing at that checkout, and returns those rows. A caller
// [pinnerRefusal] refuses gets a [*job.RefusedError].
func (s *Store) PinBinary(ctx context.Context, id string) ([]job.Job, error) {
	rows, err := s.List(ctx, job.IncludingEnded())
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(rows, func(r job.Job) bool { return r.ID == id })
	if i < 0 {
		return nil, fmt.Errorf("%w: %q", job.ErrUnknownJob, id)
	}
	if err := pinnerRefusal(s.Actor(), rows[i]); err != nil {
		return nil, err
	}
	wt := rows[i].Worktree
	if !wt.Standing() {
		return nil, fmt.Errorf("jobs: %s owns no standing checkout, so it has no binary to pin", id)
	}
	bin := filepath.Join(wt.Root, binaryName)
	digest, err := BinaryDigest(bin)
	if err != nil {
		return nil, fmt.Errorf("hashing %s's binary to pin it: %w", id, err)
	}
	var pinned []job.Job
	for _, r := range rows {
		if !r.State.Live() || !r.Worktree.Standing() || !samePath(r.Worktree.Root, wt.Root) {
			continue
		}
		row, err := s.writeWorktree(ctx, r.ID, func(w *job.Worktree) { w.Binary, w.BinaryDigest = bin, digest })
		if err != nil {
			return pinned, err
		}
		pinned = append(pinned, row)
	}
	return pinned, nil
}

// RecordWorktree records wt as the checkout job id owns. One no fork made for the row may
// stand off the forker's commit, so the row's Authority moves to that checkout's, where
// [Location.Authorizer] permits it.
func (s *Store) RecordWorktree(ctx context.Context, id string, wt job.Worktree) (job.Job, error) {
	row, err := s.writeWorktree(ctx, id, func(w *job.Worktree) { *w = wt })
	if err != nil || wt.Made {
		return row, err
	}
	return s.advanceToCheckout(ctx, row, wt.Root)
}

// writeWorktree rewrites the worktree record of row id, the one field no declaration
// carries: see [job.Job.Worktree].
func (s *Store) writeWorktree(ctx context.Context, id string, fn func(*job.Worktree)) (job.Job, error) {
	var stored job.Job
	err := s.Rewrite(ctx, func(f *job.Rows) error {
		i := slices.IndexFunc(f.Jobs, func(r job.Job) bool { return r.ID == id })
		if i < 0 {
			return fmt.Errorf("%w: %q", job.ErrUnknownJob, id)
		}
		if err := readOnly(f.Jobs[i]); err != nil {
			return err
		}
		row := f.Jobs[i].Clone()
		if row.Worktree == nil {
			row.Worktree = &job.Worktree{}
		}
		fn(row.Worktree)
		f.Jobs[i] = row
		stored = row.Clone()
		return nil
	})
	return stored, err
}

// WorkingCheckout is where row's holder works: the checkout it owns, else root. A row
// forked with --checkout is taken there and nowhere else (see [WrongCheckout]).
func WorkingCheckout(root string, row job.Job) string {
	if row.Worktree.Standing() {
		return row.Worktree.Root
	}
	return root
}

// WrongCheckout refuses taking row anywhere but the checkout it is bound to, nil when it is
// bound to none or here is that checkout.
func WrongCheckout(row job.Job, here string) error {
	if !row.Worktree.Standing() || samePath(row.Worktree.Root, here) {
		return nil
	}
	bound := fmt.Sprintf("owns the checkout %s, which its fork made for it", row.Worktree.Root)
	if !row.Worktree.Made {
		bound = fmt.Sprintf("is bound to the checkout %s, which its fork adopted for it", row.Worktree.Root)
	}
	return heldError{fmt.Sprintf("job: %s %s, and is taken there and nowhere else: run `%s` in %s",
		row.ID, bound, hint.JobExec.With(row.ID), row.Worktree.Root)}
}

// EndWorktrees removes the checkout each ended job owns, once removing it loses nothing,
// and records on the row that it did, or why it kept it. It returns the rows whose record
// changed. A checkout this store's own workspace sits in is kept, saying so, for a later
// call from elsewhere, since removing it would pull the directory out from under the caller.
// It is [Store.EndCheckouts] restoring nothing and given no ended job.
func (s *Store) EndWorktrees(ctx context.Context) ([]job.Job, error) {
	return s.EndCheckouts(ctx, nil)
}

// pinName is the one name a job's work is pinned under, whatever the backend.
func pinName(id string) string { return "magus/jobs/" + id }

// pinWork pins row's work before its row or checkout changes: the working copy of its
// checkout, committed and not, and the head the row records. A read-only row wrote
// nothing; a dry-run store writes nothing.
func (s *Store) pinWork(ctx context.Context, row job.Job) error {
	if s.dryRun || row.ReadOnly {
		return nil
	}
	return pinWork(ctx, s.root, row)
}

// pinWork pins row's work, root being the store's workspace. It fails when work it can
// read cannot be pinned. A recorded head no store here holds is already lost: that is
// said, and `magus doctor` names it.
func pinWork(ctx context.Context, root string, row job.Job) error {
	dir := pinCheckout(row)
	if dir == "" && row.Head == "" {
		return nil
	}
	at := dir
	if at == "" {
		at = root
		if row.Worktree != nil && row.Worktree.Source != "" {
			at = row.Worktree.Source
		}
	}
	res, err := vcs.Resolve(ctx, at, "", types.VCSOptions{})
	switch {
	case err != nil:
		return fmt.Errorf("jobs: %s's work cannot be pinned: %w", row.ID, err)
	case res.Source == types.VCSSourceDefault || res.Source == types.VCSSourceDisabled || res.VCS == nil:
		slog.InfoContext(ctx, fmt.Sprintf("no version control holds %s, so %s has no commit to pin", at, row.ID), attr.Notice("note"))
		return nil
	}
	drv := res.VCS
	name := pinName(row.ID)
	var pinned string
	if dir != "" {
		var err error
		if pinned, err = drv.PinUncommitted(ctx, dir, name); err != nil {
			return fmt.Errorf("jobs: pinning the work in %s's checkout %s: %w", row.ID, dir, err)
		}
	}
	if row.Head == "" || row.Head == pinned {
		return nil
	}
	if pinned != "" {
		if held, err := drv.IsAncestor(ctx, at, row.Head, pinned); err == nil && held {
			return nil
		}
	}
	if _, err := drv.Pin(ctx, at, name, row.Head); err != nil {
		if _, ferr := drv.FindCommit(ctx, at, row.Head); ferr != nil {
			slog.WarnContext(ctx, fmt.Sprintf("%s's recorded head %.12s is in no store here, so nothing pins it", row.ID, row.Head), attr.Error(ferr), attr.Notice("note"))
			return nil
		}
		return fmt.Errorf("jobs: pinning %s's head %.12s: %w", row.ID, row.Head, err)
	}
	return nil
}

// pinCheckout is the standing checkout row worked in, "" when none stands.
func pinCheckout(row job.Job) string {
	for _, dir := range []string{worktreeRoot(row), row.CheckoutRoot} {
		if info, err := os.Stat(dir); dir != "" && err == nil && info.IsDir() {
			return dir
		}
	}
	return ""
}

// worktreeRoot is the root of the checkout row's fork made, "" once removed or for none.
func worktreeRoot(row job.Job) string {
	if !row.Worktree.Standing() {
		return ""
	}
	return row.Worktree.Root
}

// removeWorktree removes wt, the checkout ended job id worked in, and returns "", or
// returns why it may not: it holds a change nobody committed, or a commit nothing but it
// names. A fact that cannot be read keeps it. With written, what magus wrote in it is
// restored first (see [restoreWritten]).
func removeWorktree(ctx context.Context, id string, wt job.Worktree, written WrittenPaths) string {
	drv, why := resolveDriver(ctx, wt.Source)
	if drv == nil {
		return "whether it holds work cannot be read: " + why
	}
	if _, err := os.Stat(wt.Root); errors.Is(err, fs.ErrNotExist) {
		// An earlier removal that unregistered it and then failed to delete files already
		// recorded why; a retry finds nothing to remove.
		listed, err := drv.Checkouts(ctx, wt.Source)
		if err == nil && !slices.ContainsFunc(listed, func(c string) bool { return sameGonePath(c, wt.Root) }) {
			return ""
		}
		if err := drv.RemoveCheckout(ctx, wt.Source, wt.Root); err != nil {
			return "its directory is gone, and its registration cannot be removed: " + err.Error()
		}
		return ""
	}
	holder, err := runLockHolder(ctx, wt.Root)
	if err != nil {
		return "whether a magus run holds a lock in it cannot be read: " + err.Error()
	}
	if holder != "" {
		return fmt.Sprintf("a magus run, %s, holds a lock in it, and removing it would pull the tree from under that run; it is removed once the run ends", holder)
	}
	if _, err := drv.PinUncommitted(ctx, wt.Root, pinName(id)); err != nil {
		return "its work cannot be pinned: " + err.Error()
	}
	dirty, err := drv.DirtyFiles(ctx, wt.Root, nil)
	if err != nil {
		return "its status cannot be read: " + err.Error()
	}
	dirty = slices.DeleteFunc(dirty, func(p string) bool { return wt.Binary != "" && p == binaryName })
	if len(dirty) > 0 && written != nil {
		restored, err := restoreWritten(ctx, drv, wt.Root, dirty, written)
		if err != nil {
			return "restoring what magus wrote in it failed: " + err.Error()
		}
		dirty = slices.DeleteFunc(dirty, func(p string) bool { return slices.Contains(restored, p) })
	}
	if len(dirty) > 0 {
		return fmt.Sprintf("%d path(s) in it hold uncommitted work (%s): commit them on a branch or hand them back, and `%s` removes it",
			len(dirty), listPaths(dirty), hint.JobReap.With(id))
	}
	var bases []string
	if wt.Base != "" {
		bases = append(bases, wt.Base)
	}
	stranded, err := drv.StrandedRevisions(ctx, wt.Root, bases...)
	if err != nil {
		return "which of its commits a branch or bookmark holds cannot be read: " + err.Error()
	}
	if len(stranded) > 0 {
		return fmt.Sprintf("%d commit(s) in it, newest %.12s, are on no branch, bookmark, remote or its base %.12s; name them with a branch or bookmark", len(stranded), stranded[0], wt.Base)
	}
	if err := drv.RemoveCheckout(ctx, wt.Source, wt.Root); err != nil {
		return "removing it failed: " + err.Error()
	}
	return ""
}

// runLockHolder names the magus run holding a project lock in the checkout at root, or ""
// when none does. It repeats lock.Held's probe of the file locks, since that package
// imports report, which imports this one.
func runLockHolder(ctx context.Context, root string) (string, error) {
	cfg, err := config.LoadWorkspaceOnly(root)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(filepath.Clean(abs)))
	dir := filepath.Join(config.CacheDir(root, cfg), "locks", hex.EncodeToString(sum[:8]))
	var holder string
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return err
		case d.IsDir() || d.Name() != "lock":
			return nil
		}
		free := false
		err = file.WithLock(ctx, path, 0, func() error {
			free = true
			return nil
		})
		if free {
			return err
		}
		holder = lockOwner(path + ".owner")
		return fs.SkipAll
	})
	return holder, err
}

// lockOwner renders the pid and command a run lock's owner record names, tab-separated
// lines as lock.Held reads them.
func lockOwner(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "whose owner record cannot be read"
	}
	fields := map[string]string{}
	for line := range strings.SplitSeq(string(data), "\n") {
		if k, v, ok := strings.Cut(line, "\t"); ok {
			fields[k] = v
		}
	}
	return fmt.Sprintf("pid %s (%s)", fields["pid"], fields["command"])
}

// samePath compares two absolute paths by where they land, symlinks resolved.
func samePath(a, b string) bool {
	return a != "" && b != "" && resolved(a) == resolved(b)
}

// within reports whether p is root or lies under it, symlinks resolved.
func within(p, root string) bool {
	rel, err := filepath.Rel(resolved(root), resolved(p))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// sameGonePath is [samePath] for paths that may not exist: each resolves through its parent.
func sameGonePath(a, b string) bool {
	return a != "" && b != "" &&
		filepath.Join(resolved(filepath.Dir(a)), filepath.Base(a)) == filepath.Join(resolved(filepath.Dir(b)), filepath.Base(b))
}

func resolved(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}
