//go:build !wasm

package std

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/egladman/magus/internal/disk"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/types"
)

// DiskStatus observes the current filesystem without opening the history.
func DiskStatus(ctx context.Context) (types.DiskUsage, error) {
	return FsDiskUsage(ctx, ".")
}

func diskStore(ctx context.Context, write bool) (string, error) {
	base, err := xdg.StateDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(base, "magus", "disk", "space.jsonl")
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
		return nil, errors.New("disk: history limit must be between 1 and 1440")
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
		Usage: FsDiskUsage, Attention: MagusFileDiskAttention, Chunk: diskChunk,
		Trim: func(ctx context.Context, fence time.Duration) ([]string, bool, error) {
			lines, freed := trimDiskCaches(ctx, fence, false)
			return lines, freed, nil
		},
	}
	ran, line, err := w.Tick(ctx, opts.Force)
	return types.DiskTickReport{Ran: ran, Line: line}, err
}

func diskChunk(ctx context.Context) (int, string, error) {
	base, err := VCSBase(ctx, "")
	if err != nil {
		return 0, "", err
	}
	r, err := diskReclaimerFor(ctx, base)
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
