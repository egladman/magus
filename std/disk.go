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
	"path/filepath"
	"strings"
	"time"

	"github.com/egladman/magus/internal/disk"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/types"
)

// Disk exposes the workspace's inventory and per-user sampling store.
var Disk = Module{
	Name: "disk",
	Path: "magus/disk",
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
			return disk.Options{}, errors.New("disk: duration out of range")
		}
	}
	if opts.Caches && (opts.KeepWithinMs == 0 || math.Mod(opts.KeepWithinMs, 3600000) != 0) {
		return disk.Options{}, errors.New("disk: keepWithinMs must be a positive whole number of hours")
	}
	for _, root := range opts.Include {
		if !filepath.IsAbs(root) || filepath.Clean(root) == "/" {
			return disk.Options{}, fmt.Errorf("disk: include requires an absolute worktree parent directory, got %q", root)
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
	_, _ = mac.Write(data)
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
	r, err := diskReclaimerFor(ctx, opts.Base)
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
		return types.DiskPlan{}, errors.New("disk: plan changed or not from this process, preview again")
	}
	options, err := diskOptions(plan.Options)
	if err != nil {
		return types.DiskPlan{}, err
	}
	r, err := diskReclaimerFor(ctx, plan.Base)
	if err != nil {
		return types.DiskPlan{}, err
	}
	if r.Root != plan.Root {
		return types.DiskPlan{}, errors.New("disk: plan belongs to a different checkout")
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
