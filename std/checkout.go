//go:build !wasm

package std

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs/checkout"
	"github.com/egladman/magus/vouch"
)

// Checkout is the magus/checkout module: the record of every checkout the repository
// registers, the same record `magus ls checkouts` prints.
var Checkout = Module{
	Name: "checkout",
	Path: "magus/checkout",
	Doc:  "Every checkout the repository registers: who made it, the live jobs using it, and what stops magus removing it.",
	Methods: []Method{
		{
			Name:    "list",
			Doc:     "Read the record of each checkout, the primary one first. paths selects some by directory and fails on one no checkout holds. measure fills kib.",
			Args:    []Arg{{Name: "opts", Optional: true, Object: "ListOptions"}},
			Returns: []Ret{{Object: `result\Result::<[Checkout]>`}},
			Impl:    CheckoutList,
		},
		{
			Name:    "recordBinary",
			Doc:     "Vouch that the bytes hashing to binary, sha256:<hex>, were built from inputs, the sha256:<hex> digest the workspace's checkout.inputs script prints. Returns the entry that stands afterwards: an earlier one whose file still holds its bytes wins, and the caller places those. Not built yet: every call fails.",
			Args:    []Arg{{Name: "inputs"}, {Name: "binary"}},
			Returns: []Ret{{Object: `result\Result::<Entry>`}},
			Impl:    CheckoutRecordBinary,
		},
		{
			Name:    "findBinary",
			Doc:     "The vouched binary recorded for inputs, from the user's index: its hash and the path its bytes were put at. null when none is recorded; an index that cannot be read fails.",
			Args:    []Arg{{Name: "inputs"}},
			Returns: []Ret{{Object: `result\Result::<Entry?>`}},
			Impl:    CheckoutFindBinary,
		},
	},
}

// CheckoutRecordBinary is checkout\recordBinary. It refuses the release form, which only
// `magus self update` writes; recording anything else is not built.
func CheckoutRecordBinary(_ context.Context, inputs, binary string) (vouch.Entry, error) {
	if strings.HasPrefix(inputs, "release:") {
		return vouch.Entry{}, fmt.Errorf("inputs %q name a release, which only `magus self update` records", inputs)
	}
	return vouch.Entry{}, fmt.Errorf("recording %s for inputs %s is not built", binary, inputs)
}

// CheckoutFindBinary is checkout\findBinary: the entry the user's index holds for inputs,
// nil for none.
func CheckoutFindBinary(ctx context.Context, inputs string) (*vouch.Entry, error) {
	state, err := xdg.StateDir()
	if err != nil {
		return nil, err
	}
	if err := CheckRead(ctx, filepath.Join(state, "magus")); err != nil {
		return nil, err
	}
	index, err := vouch.Open(state)
	if err != nil {
		return nil, err
	}
	e, ok, err := index.Find(inputs)
	if err != nil || !ok {
		return nil, err
	}
	return &e, nil
}

// CheckoutList reads the record of each checkout opts selects, the primary one first. A
// relative path in opts.Paths resolves against the working directory. It needs Git and a
// live job store: a pinned job snapshot cannot say which jobs use a checkout now.
func CheckoutList(ctx context.Context, opts checkout.ListOptions) ([]checkout.Checkout, error) {
	if jobs.HasSnapshot(ctx) {
		return nil, errors.New("cannot read live jobs from a pinned job snapshot")
	}
	root, err := diskRoot(ctx)
	if err != nil {
		return nil, err
	}
	if ws := types.WorkspaceFromContext(ctx); ws == nil || root != ws.Root() {
		return nil, errors.New("the Git checkout differs from the active workspace")
	}
	cwd, err := EffectiveCurrentWorkingDirectory(ctx)
	if err != nil {
		return nil, err
	}
	paths := make([]string, len(opts.Paths))
	for i, path := range opts.Paths {
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		paths[i] = filepath.Clean(path)
	}
	opts.Paths = paths
	base, err := VCSBase(ctx, "")
	if err != nil {
		return nil, err
	}
	cache, err := xdg.CacheDir()
	if err != nil {
		return nil, err
	}
	madeBy, usedBy := jobCheckouts(root)
	survey := checkout.Survey{
		Root: root, Base: base, CacheHome: cache,
		Git: diskGit, Processes: diskProcesses, Usage: diskUsageKiB, Stat: diskStat, ReadFile: FsReadFile,
		MadeBy: madeBy, UsedBy: usedBy,
	}
	return survey.List(ctx, opts)
}

// jobCheckouts answers [checkout.Survey]'s two questions from the job rows of the workspace
// at root, reading the store afresh on each call.
func jobCheckouts(root string) (
	madeBy func(context.Context) (map[string]string, error),
	usedBy func(context.Context) (map[string][]string, error),
) {
	rows := func(ctx context.Context) (types.JobList, error) {
		return MagusWorkspaceJobs(ctx, types.MagusWorkspace{Root: root})
	}
	madeBy = func(ctx context.Context) (map[string]string, error) {
		list, err := rows(ctx)
		return jobs.MadeCheckouts(list), err
	}
	usedBy = func(ctx context.Context) (map[string][]string, error) {
		list, err := rows(ctx)
		return jobs.UsedCheckouts(list), err
	}
	return madeBy, usedBy
}
