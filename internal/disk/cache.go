package disk

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/types"
)

// Cache is ignored build state inside an eligible worktree.
type Cache struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
	KiB  int64  `json:"kib" buzz:"kib"`
}

func (r *Reclaimer) measure(ctx context.Context, it *Item) error {
	size, err := r.Usage(ctx, it.Path)
	if err != nil {
		return err
	}
	it.KiB = size
	ignored, err := r.git(ctx, it.Path, "--no-optional-locks", "status", "--porcelain", "--ignored")
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(ignored, "\n") {
		path, ok := strings.CutPrefix(line, "!! ")
		if !ok || !filepath.IsLocal(path) {
			continue
		}
		var kind string
		switch {
		case path == ".magus/":
			kind = "magus cache"
		case path == "node_modules/" || strings.HasSuffix(path, "/node_modules/"):
			kind = "node_modules"
		case path == "magus":
			kind = "magus binary"
		default:
			continue
		}
		kib, err := r.Usage(ctx, filepath.Join(it.Path, path))
		if err != nil {
			return err
		}
		it.Caches = append(it.Caches, Cache{Path: path, Kind: kind, KiB: kib})
	}
	slices.SortFunc(it.Caches, func(a, b Cache) int { return cmp.Compare(b.KiB, a.KiB) })
	return nil
}

// CacheTrim accounts for both passes when the first fence held a cache
// over budget. A failed retry retains the first pass's measurements.
type CacheTrim struct {
	Name         string
	TrimMB       int
	RemovedFiles int
	RemovedBytes int64
	AfterBytes   int64
	Stopped      string
	Error        string
	Tightened    bool
}

// TrimDeclared uses only spell-declared budgets. A failed cache does not
// prevent an independent one from being trimmed within the same deadline.
func TrimDeclared(ctx context.Context, caches []types.SpellCache, fence time.Duration, trim func(context.Context, string, int, int, int) (types.TrimReport, error)) []CacheTrim {
	results := make([]CacheTrim, 0, len(caches))
	for _, cache := range caches {
		t := CacheTrim{Name: fmt.Sprintf("the %s spell's %s", cache.Spell, cache.Env), TrimMB: cache.TrimMB}
		for keep := fence; ; keep = time.Hour {
			timeout := 0
			if end, ok := ctx.Deadline(); ok {
				left := time.Until(end)
				if left <= 0 {
					t.Error = context.DeadlineExceeded.Error()
					break
				}
				timeout = max(1, int(left.Milliseconds()))
			}
			if err := ctx.Err(); err != nil {
				t.Error = err.Error()
				break
			}
			report, err := trim(ctx, cache.Dir, cache.TrimMB<<20, int(keep.Milliseconds()), timeout)
			if err != nil {
				t.Error = err.Error()
				break
			}
			t.RemovedFiles += report.RemovedFiles
			t.RemovedBytes += report.RemovedBytes
			t.AfterBytes = report.AfterBytes
			t.Stopped = report.Stopped
			if keep <= time.Hour || t.AfterBytes <= int64(t.TrimMB)<<20 || t.Stopped == "" || strings.Contains(t.Stopped, "timeout") {
				break
			}
			t.Tightened = true
		}
		results = append(results, t)
	}
	return results
}

// Line reports what changed, or the empty string when already within budget.
func (t CacheTrim) Line(fence time.Duration) string {
	removed := Size(t.RemovedBytes / 1024)
	given := fmt.Sprintf("%dh", fence/time.Hour)
	switch {
	case t.Error != "" && t.Tightened:
		return fmt.Sprintf("trimmed %s of %s outside the %s fence, then could not trim it at 1h: %s", removed, t.Name, given, t.Error)
	case t.Error != "":
		return fmt.Sprintf("could not trim %s: %s", t.Name, t.Error)
	case t.RemovedFiles == 0 && t.Stopped == "":
		return ""
	}
	tail := Size(t.AfterBytes/1024) + " left"
	switch {
	case strings.Contains(t.Stopped, "timeout"):
		tail += ", " + t.Stopped
		if t.Tightened {
			tail += fmt.Sprintf(" after the fence tightened from %s to 1h", given)
		}
	case t.AfterBytes > int64(t.TrimMB)<<20:
		tail += fmt.Sprintf(", past its %d MiB budget and all newer than the ", t.TrimMB)
		if t.Tightened {
			tail += "1h fence, tightened from " + given
		} else {
			tail += given + " fence"
		}
	case t.Tightened:
		tail += fmt.Sprintf(", within its %d MiB budget once the fence tightened from %s to 1h", t.TrimMB, given)
	}
	return fmt.Sprintf("trimmed %s of %s; %s", removed, t.Name, tail)
}
