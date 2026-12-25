//go:build !wasm

package std

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egladman/magus/internal/disk"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/types"
)

// Disk exposes the workspace's inventory and per-user sampling store.
var Disk = Module{
	Name: "disk",
	Path: "magus/io",
	Doc:  "Observe free space and reclaim declared caches and finished worktrees.",
	Methods: []Method{
		{
			Name:    "status",
			Doc:     "Current usage of the filesystem holding the working directory, without recording a sample.",
			Returns: []Ret{{Object: `result\Result::<DiskUsage>`}},
			Impl:    DiskStatus,
		},
		{
			Name:    "history",
			Doc:     "Latest records in append order, up to 1440. A missing history is empty. A malformed record fails the read.",
			Args:    []Arg{{Name: "limit", Optional: true, Default: 1440}},
			Returns: []Ret{{Object: `result\Result::<[DiskSample]>`}},
			Impl:    DiskHistory,
		},
		{
			Name:    "plan",
			Doc:     "Rank worktrees and agent branches by reclaimable space and explain every protection. keepRecentMs protects recent trees. For caches, keepWithinMs is a positive whole number of hours.",
			Args:    []Arg{{Name: "opts", Object: "DiskPlanOptions"}},
			Returns: []Ret{{Object: `result\Result::<DiskPlan>`}},
			Impl:    DiskPlan,
		},
		{
			Name:    "apply",
			Doc:     "Apply an intact preview from this process. Recheck eligibility, identity and holders before removal and report each outcome.",
			Args:    []Arg{{Name: "plan", Object: "DiskPlan"}},
			Returns: []Ret{{Object: `result\Result::<DiskPlan>`}},
			Impl:    DiskApply,
		},
		{
			Name:    "render",
			Doc:     "Format a preview or result as a headline and rows without scanning again.",
			Args:    []Arg{{Name: "plan", Object: "DiskPlan"}},
			Returns: []Ret{{}},
			Impl:    DiskRender,
		},
		{
			Name:    "tick",
			Doc:     "Sample and perform at most one nine-minute reclaim chunk. Set force for a direct request regardless of sampling interval and pressure.",
			Args:    []Arg{{Name: "opts", Optional: true, Object: "DiskTickOptions"}},
			Returns: []Ret{{Object: `result\Result::<DiskTickReport>`}},
			Impl:    DiskTick,
		},
		{
			Name:    "pending",
			Doc:     "Check the one-minute scheduling floor. When due, consume the latest unsaid notice under the store lock. An empty line means nothing to announce.",
			Returns: []Ret{{Object: `result\Result::<DiskPending>`}},
			Impl:    DiskPending,
		},
	},
}

func diskOptions(opts types.DiskPlanOptions) (disk.Options, error) {
	for _, ms := range []float64{opts.KeepRecentMs, opts.KeepWithinMs} {
		if !(ms >= 0 && ms < float64(math.MaxInt64/time.Millisecond)) {
			return disk.Options{}, errors.New("duration out of range")
		}
	}
	if opts.Caches && (opts.KeepWithinMs == 0 || math.Mod(opts.KeepWithinMs, 3600000) != 0) {
		return disk.Options{}, errors.New("keepWithinMs must be a positive whole number of hours")
	}
	for _, root := range opts.Include {
		if !filepath.IsAbs(root) || filepath.Clean(root) == "/" {
			return disk.Options{}, fmt.Errorf("include requires an absolute worktree parent directory, got %q", root)
		}
	}
	return disk.Options{
		KeepRecent: time.Duration(opts.KeepRecentMs * float64(time.Millisecond)),
		Include:    opts.Include,
		Measure:    opts.Measure,
	}, nil
}

// The preview crosses an untrusted VM. Bind the options and candidates
// together so changing include, the base or a keep interval cannot promote
// a protected tree. A matching preview still requires a fresh live survey.
var diskPlanKey = rand.Text()

func diskSeal(plan types.DiskPlan) (string, error) {
	plan.Seal = ""
	data, err := json.Marshal(plan)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, []byte(diskPlanKey))
	_, _ = mac.Write(data) // hash.Hash.Write always succeeds.
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func diskReport(plan types.DiskPlan, items []disk.Item) types.DiskPlan {
	plan.Totals = types.DiskTotals(disk.Summarize(items))
	plan.Worktrees, plan.Branches = nil, nil
	for _, it := range items {
		if it.Kind == "branch" {
			plan.Branches = append(plan.Branches, types.DiskBranch{
				Name: it.Branch, Tip: it.Tip, Identity: it.Identity, Path: it.Path,
				Class: it.Class, Reasons: it.Reasons, Result: it.Result,
			})
			continue
		}
		row := types.DiskWorktree{
			Path: it.Path, Name: it.Name, Branch: it.Branch, Tip: it.Tip, Identity: it.Identity,
			Class: it.Class, Reasons: it.Reasons, Keys: it.Keys, KiB: it.KiB,
			Result: it.Result, Caches: make([]types.DiskCache, len(it.Caches)),
		}
		for j, cache := range it.Caches {
			row.Caches[j] = types.DiskCache(cache)
		}
		plan.Worktrees = append(plan.Worktrees, row)
	}
	return plan
}

func diskItems(plan types.DiskPlan) []disk.Item {
	items := make([]disk.Item, 0, len(plan.Worktrees)+len(plan.Branches))
	for _, row := range plan.Worktrees {
		it := disk.Item{
			Kind: "worktree", Name: row.Name, Class: row.Class, Reasons: row.Reasons, Keys: row.Keys,
			KiB: row.KiB, Path: row.Path, Branch: row.Branch, Tip: row.Tip, Identity: row.Identity,
			Result: row.Result, Caches: make([]disk.Cache, len(row.Caches)),
		}
		for j, cache := range row.Caches {
			it.Caches[j] = disk.Cache(cache)
		}
		items = append(items, it)
	}
	for _, row := range plan.Branches {
		items = append(items, disk.Item{
			Kind: "branch", Name: row.Name, Branch: row.Name, Tip: row.Tip, Path: row.Path,
			Identity: row.Identity, Class: row.Class, Reasons: row.Reasons, Result: row.Result,
		})
	}
	return items
}

// DiskPlan reads the inventory without grading or issuing a removal.
func DiskPlan(ctx context.Context, opts types.DiskPlanOptions) (types.DiskPlan, error) {
	options, err := diskOptions(opts)
	if err != nil {
		return types.DiskPlan{}, err
	}
	r, err := newDiskReclaimer(ctx, opts.Base)
	if err != nil {
		return types.DiskPlan{}, err
	}
	items, err := r.Plan(ctx, options)
	if err != nil {
		return types.DiskPlan{}, err
	}
	plan := diskReport(types.DiskPlan{Root: r.Root, Base: r.Base, Options: opts}, items)
	if opts.Caches {
		plan.Trimmed = fmt.Sprintf("--apply trims declared caches, keeping the last %dh or 1h when still over budget", int(opts.KeepWithinMs/3600000))
	}
	plan.Seal, err = diskSeal(plan)
	return plan, err
}

// DiskApply accepts only an intact plan for the current checkout.
func DiskApply(ctx context.Context, plan types.DiskPlan) (types.DiskPlan, error) {
	seal, err := diskSeal(plan)
	if err != nil || plan.Applied || !hmac.Equal([]byte(plan.Seal), []byte(seal)) {
		return types.DiskPlan{}, errors.New("plan changed or not from this process, preview again")
	}
	options, err := diskOptions(plan.Options)
	if err != nil {
		return types.DiskPlan{}, err
	}
	r, err := newDiskReclaimer(ctx, plan.Base)
	if err != nil {
		return types.DiskPlan{}, err
	}
	if r.Root != plan.Root {
		return types.DiskPlan{}, errors.New("plan belongs to a different checkout")
	}
	items, err := r.Apply(ctx, options, diskItems(plan))
	if err != nil {
		return types.DiskPlan{}, err
	}
	if plan.Options.Caches {
		fence := time.Duration(plan.Options.KeepWithinMs) * time.Millisecond
		lines, _ := trimDiskCaches(ctx, fence, true)
		plan.Trimmed = strings.Join(lines, "; ")
	}
	plan.Seal, plan.Applied = "", true
	return diskReport(plan, items), nil
}

// DiskRender displays the same snapshot a caller confirmed.
func DiskRender(_ context.Context, plan types.DiskPlan) ([]string, error) {
	items := diskItems(plan)
	return append([]string{disk.Headline(items, plan.Applied, plan.Trimmed)}, disk.Render(items)...), nil
}

// DiskStatus observes the current filesystem without opening the history.
func DiskStatus(ctx context.Context) (types.DiskUsage, error) {
	return FsDiskUsage(ctx, ".")
}

func diskStore(ctx context.Context, write bool) (string, error) {
	path, err := disk.StorePath()
	if err != nil {
		return "", err
	}
	if err := checkRead(ctx, path); err != nil {
		return "", err
	}
	if write {
		if err := checkGradedWrite(ctx, path, path+".lock"); err != nil {
			return "", err
		}
		if _, err := FsStateDir(ctx, "disk"); err != nil {
			return "", err
		}
	}
	return path, nil
}

// DiskHistory returns the newest records in append order.
func DiskHistory(ctx context.Context, limit int) ([]types.DiskSample, error) {
	if limit < 1 || limit > 1440 {
		return nil, errors.New("history limit must be between 1 and 1440")
	}
	store, err := diskStore(ctx, false)
	if err != nil {
		return nil, err
	}
	samples, err := disk.Read(store)
	if err != nil {
		return nil, err
	}
	return samples[max(0, len(samples)-limit):], nil
}

// DiskPending lets a prompt hook avoid loading a workspace or launching
// subprocesses. Only a due hook needs permission to write a notice receipt.
func DiskPending(ctx context.Context) (types.DiskPending, error) {
	store, err := diskStore(ctx, false)
	if err != nil {
		return types.DiskPending{}, err
	}
	now := float64(time.Now().UnixMilli())
	due, err := disk.Due(store, now)
	if err != nil || !due {
		return types.DiskPending{}, err
	}
	store, err = diskStore(ctx, true)
	if err != nil {
		return types.DiskPending{}, err
	}
	line, err := disk.TakePending(ctx, store, now)
	return types.DiskPending{Due: true, Line: line}, err
}

// DiskTick runs under the caller's deadline or the nine-minute chunk limit,
// whichever expires first. Only the workspace can supply trim candidates.
func DiskTick(ctx context.Context, opts types.DiskTickOptions) (types.DiskTickReport, error) {
	ctx, cancel := context.WithTimeout(ctx, 9*time.Minute)
	defer cancel()
	declared, err := MagusDiskReclaim(ctx)
	if err != nil {
		return types.DiskTickReport{}, err
	}
	cwd, err := EffectiveCurrentWorkingDirectory(ctx)
	if err != nil {
		return types.DiskTickReport{}, err
	}
	if err := checkRead(ctx, cwd); err != nil {
		return types.DiskTickReport{}, err
	}
	store, err := diskStore(ctx, true)
	if err != nil {
		return types.DiskTickReport{}, err
	}
	configCtx, stop := context.WithTimeout(ctx, 5*time.Second)
	config, err := runMagusSub(configCtx, "config", []string{"view", "-o", "json"}, types.MagusCommandOptions{Dir: cwd, Quiet: true})
	stop()
	if err != nil {
		return types.DiskTickReport{}, err
	}
	w := disk.Watch{
		Store: store, CWD: cwd, Config: config.Stdout, ListCommand: declared.ListCommand,
		Usage: FsDiskUsage, Attention: MagusFileDiskAttention, Chunk: diskChunk, EndCheckouts: endDiskCheckouts,
		Trim: func(ctx context.Context, fence time.Duration) ([]string, bool, error) {
			lines, freed := trimDiskCaches(ctx, fence, false)
			return lines, freed, nil
		},
	}
	ran, line, err := w.Tick(ctx, opts.Force)
	return types.DiskTickReport{Ran: ran, Line: line}, err
}

// endDiskCheckouts is `job prune`'s checkout pass, restoring nothing magus wrote.
// Such a file counts as work and keeps the checkout, with its reason on the row.
func endDiskCheckouts(ctx context.Context) (int, error) {
	store, err := jobStoreFromContext(ctx, "disk\\tick")
	if err != nil {
		return 0, err
	}
	changed, err := store.EndCheckouts(ctx, nil)
	removed := 0
	for _, row := range changed {
		if row.Worktree != nil && row.Worktree.Removed != 0 {
			removed++
		}
	}
	return removed, err
}

func diskChunk(ctx context.Context) (int, string, error) {
	base, err := VCSBase(ctx, "")
	if err != nil {
		return 0, "", err
	}
	r, err := newDiskReclaimer(ctx, base)
	if err != nil {
		return 0, "", err
	}
	items, err := r.Chunk(ctx)
	if err != nil {
		return 0, "", err
	}
	removed := 0
	for _, it := range items {
		if it.Kind == "worktree" && it.Result == "removed" {
			removed++
		}
	}
	return removed, disk.KeptLine(items), nil
}

func trimDiskCaches(ctx context.Context, fence time.Duration, verbose bool) ([]string, bool) {
	declared, err := MagusDiskReclaim(ctx)
	if err != nil {
		return []string{"could not read declared caches: " + err.Error()}, false
	}
	var lines []string
	freed := false
	for _, t := range disk.TrimDeclared(ctx, declared.Caches, fence, FsTrimOldest) {
		freed = freed || t.RemovedBytes > 0
		if line := t.Line(fence); line != "" {
			lines = append(lines, line)
		} else if verbose {
			lines = append(lines, fmt.Sprintf("%s holds %s, within its %d MiB budget", t.Name, disk.Size(t.AfterBytes/1024), t.TrimMB))
		}
	}
	return lines, freed
}

func diskRoot(ctx context.Context) (string, error) {
	if err := CheckRead(ctx, "."); err != nil {
		return "", err
	}
	name, err := VCSName(ctx)
	if err != nil {
		return "", err
	}
	if name != "git" {
		return "", errors.New("worktree inspection requires Git")
	}
	root, err := VCSRoot(ctx)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(root) {
		return "", errors.New("missing checkout root")
	}
	return root, checkRead(ctx, root)
}

func newDiskReclaimer(ctx context.Context, base string) (*disk.Reclaimer, error) {
	if _, err := diskReclaimerFromContext(ctx, "diskReclaim"); err != nil {
		return nil, err
	}
	if jobs.HasSnapshot(ctx) {
		return nil, errors.New("cannot verify live holders from a pinned job snapshot")
	}
	root, err := diskRoot(ctx)
	if err != nil {
		return nil, err
	}
	if root != types.WorkspaceFromContext(ctx).Root() {
		return nil, errors.New("the Git checkout differs from the active workspace")
	}
	cache, err := xdg.CacheDir()
	if err != nil {
		return nil, err
	}
	return &disk.Reclaimer{
		Root: root, Base: base, CacheHome: cache,
		Git: diskGit, Processes: diskProcesses, Usage: diskUsageKiB,
		Stat: diskStat, ReadFile: FsReadFile, Guard: diskGuard,
		Jobs: func(ctx context.Context) (types.JobList, error) {
			return MagusWorkspaceJobs(ctx, types.MagusWorkspace{Root: root})
		},
	}, nil
}

// Keep every invocation on the same sandbox and lease path as vcs.cmd.
// Also grade the worktree or reference a mutation can remove.
func diskGit(ctx context.Context, args []string, dir string) (string, int, error) {
	if err := checkRead(ctx, dir); err != nil {
		return "", 0, err
	}
	if len(args) >= 3 && args[0] == "worktree" && slices.Contains([]string{"remove", "unlock", "lock"}, args[1]) {
		if err := CheckWrite(ctx, args[len(args)-1]); err != nil {
			return "", 0, err
		}
	}
	if len(args) >= 4 && args[0] == "update-ref" {
		// A linked checkout's .git is a file. Ask the same Git driver
		// where it would write the ref shared by every checkout.
		where, err := VCSCommand(ctx, []string{"rev-parse", "--path-format=absolute", "--git-path", args[3]}, types.VCSCommandOptions{Dir: dir, Quiet: true})
		if err != nil {
			return "", 0, err
		}
		if !filepath.IsAbs(where.Stdout) {
			return "", 0, errors.New("cannot locate the shared branch reference")
		}
		if err := CheckWrite(ctx, where.Stdout); err != nil {
			return "", 0, err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	got, err := VCSCommand(ctx, args, types.VCSCommandOptions{Dir: dir, Quiet: true, AllowFailure: true})
	return got.Stdout, got.Code, err
}

func diskStat(ctx context.Context, path string) (os.FileInfo, error) {
	if err := checkRead(ctx, path); err != nil {
		return nil, err
	}
	return os.Lstat(path)
}

func diskProcesses(ctx context.Context) (string, error) {
	got, err := ProcExec(ctx, "lsof", []string{"-d", "cwd", "-Fpn", "-w"}, "", types.ExecOptions{Quiet: true})
	return got.Stdout, err
}

func diskUsageKiB(ctx context.Context, path string) (int64, error) {
	if err := checkRead(ctx, path); err != nil {
		return 0, err
	}
	got, err := ProcExec(ctx, "du", []string{"-sk", path}, "", types.ExecOptions{Quiet: true})
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(got.Stdout)
	if len(fields) == 0 {
		return 0, fmt.Errorf("du reported no size for %q", path)
	}
	return strconv.ParseInt(fields[0], 10, 64)
}

func diskGuard(ctx context.Context, root, line string) error {
	_, err := runMagusSub(ctx, "shell", []string{line}, types.MagusCommandOptions{Dir: root, Quiet: true})
	return err
}
