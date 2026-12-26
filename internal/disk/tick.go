package disk

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/libs/text/plural"
	"github.com/egladman/magus/types"
)

// Watch holds a per-user store and the authorized operations of one checkout.
// Config is the output of magus config view -o json.
type Watch struct {
	Store       string
	CWD         string
	Config      string
	ListCommand string
	Usage       func(context.Context, string) (types.DiskUsage, error)
	Trim        func(ctx context.Context, fence time.Duration) (did []string, freed bool, err error)
	Chunk       func(ctx context.Context) (removed int, kept string, err error)
	// EndCheckouts removes each checkout an ended job's fork made once removing it loses
	// nothing, and counts those it removed, also when it returns an error.
	EndCheckouts func(ctx context.Context) (removed int, err error)
	Attention    func(context.Context, string) error
}

// Due checks only the mtime so a hook need not launch a process to read config.
func Due(store string, now float64) (bool, error) {
	return sampleDue(store, now, minuteMs)
}

func sampleDue(store string, now, everyMs float64) (bool, error) {
	info, err := os.Stat(store)
	if errors.Is(err, fs.ErrNotExist) {
		return due(nil, now, everyMs), nil
	}
	if err != nil {
		return false, err
	}
	last := float64(info.ModTime().UnixMilli())
	return due(&last, now, everyMs), nil
}

func (w Watch) sample(ctx context.Context) (types.DiskSample, error) {
	usage, err := w.Usage(ctx, w.CWD)
	if err != nil {
		return types.DiskSample{}, err
	}
	return types.DiskSample{
		At: float64(time.Now().UnixMilli()), Path: usage.Path, Action: "sample",
		FreeBytes: usage.FreeBytes, TotalBytes: usage.TotalBytes,
	}, nil
}

type tickPlan struct {
	sampled  bool
	run      bool
	line     string
	critical bool
	fence    time.Duration
}

// begin checks the sampling interval and records the claim under one lock.
// A second checkout sees the started marker even if both ticks were forced.
func (w Watch) begin(ctx context.Context, force bool, t thresholds) (tickPlan, error) {
	var plan tickPlan
	err := file.WithLock(ctx, w.Store+".lock", file.LockWait, func() error {
		if !force {
			ready, err := sampleDue(w.Store, float64(time.Now().UnixMilli()), t.EveryMs)
			if err != nil || !ready {
				return err
			}
		}
		samples, err := Read(w.Store)
		if err != nil {
			return err
		}
		cur, err := w.sample(ctx)
		if err != nil {
			return err
		}
		plan.sampled = true
		d := decide(lastReading(samples, cur.Path), cur, t)
		if chunkRunning(samples, cur.At) || (!force && !d.Reclaim && !d.Critical) {
			return appendSamples(w.Store, cur)
		}
		if !force && !d.Reclaim {
			plan.line = criticalLine(cur)
			notice := cur
			notice.Action, notice.Detail = "reclaimed", plan.line
			return appendSamples(w.Store, cur, notice)
		}
		fence := fenceMs(cur, t)
		if force && fence == 0 {
			fence = lowFenceMs
		}
		plan = tickPlan{sampled: true, run: true, critical: d.Critical, fence: time.Duration(fence) * time.Millisecond}
		if d.Why == "" {
			d.Why = "asked directly"
		}
		return appendSamples(w.Store, cur, types.DiskSample{At: cur.At, Path: cur.Path, Action: "started", Detail: d.Why})
	})
	return plan, err
}

// Tick samples the disk, ends the checkouts of ended jobs on every sample whatever the
// free space, and runs at most one reclaim. Failing to end them never stops the reclaim:
// the line says so and the error is returned after it. A forced tick skips the sampling
// interval and free-space triggers. The deadline comes from ctx.
func (w Watch) Tick(ctx context.Context, force bool) (ran bool, line string, err error) {
	if err := ctx.Err(); err != nil {
		return false, "", err
	}
	if w.EndCheckouts == nil {
		return false, "", errors.New("disk tick: built with no EndCheckouts, so ended jobs' checkouts would stand, and nothing was sampled")
	}
	t, err := parseThresholds(w.Config)
	if err != nil {
		return false, "", err
	}
	plan, err := w.begin(ctx, force, t)
	if err != nil {
		return false, "", err
	}
	if !plan.sampled {
		return false, "", nil
	}
	ended, endErr := w.endCheckouts(ctx)
	if endErr != nil && !plan.run {
		return false, "", w.stopped(ctx, "ending ended jobs' checkouts", endErr)
	}
	if endErr != nil {
		ended = "ending ended jobs' checkouts stopped: " + endErr.Error()
	}
	if !plan.run {
		if ended == "" {
			return false, plan.line, nil
		}
		line, err := w.report(ctx, []string{ended}, "")
		return false, line, err
	}
	line, err = w.reclaim(ctx, plan.fence, force || plan.critical, ended)
	if err != nil {
		return false, "", w.stopped(ctx, "a disk reclaim", errors.Join(endErr, err))
	}
	return true, line, endErr
}

// stopped records the failure as the next notice, so the person hears of it.
func (w Watch) stopped(ctx context.Context, what string, err error) error {
	failure := types.DiskSample{
		At: float64(time.Now().UnixMilli()), Path: w.CWD, Action: "reclaimed",
		Detail: fmt.Sprintf("magus: %s stopped: %s", what, err.Error()),
	}
	return errors.Join(err, writeSamples(context.WithoutCancel(ctx), w.Store, failure))
}

// endCheckouts leaves at least two thirds of the remaining time for the reclaim.
// Reaching its own limit is a partial pass the next sample resumes, not a failure.
func (w Watch) endCheckouts(ctx context.Context) (string, error) {
	budget := 3 * time.Minute
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline)/3)
	}
	limited, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	removed, err := w.EndCheckouts(limited)
	did := "removed " + plural.Count(removed, "ended job's checkout", "ended jobs' checkouts")
	switch {
	case err != nil && ctx.Err() == nil && limited.Err() != nil:
		return fmt.Sprintf("%s, then stopped at its %s limit", did, budget.Round(time.Second)), nil
	case err != nil:
		return "", err
	case removed == 0:
		return "", nil
	}
	return did, nil
}

// trim reserves at least a fifth of the remaining time for worktrees.
func (w Watch) trim(ctx context.Context, fence time.Duration) ([]string, bool, error) {
	if fence == 0 {
		return nil, false, nil
	}
	budget := 4 * time.Minute
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline)/5*4)
	}
	limited, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	return w.Trim(limited, fence)
}

func (w Watch) reclaim(ctx context.Context, fence time.Duration, announce bool, ended string) (string, error) {
	var did []string
	if ended != "" {
		did = append(did, ended)
	}
	trimmed, freed, err := w.trim(ctx, fence)
	if err != nil {
		return "", err
	}
	did = append(did, trimmed...)
	removed, kept, err := w.Chunk(ctx)
	switch {
	case err != nil:
		did = append(did, "stopped before the worktrees: "+err.Error())
	case removed == 1:
		did = append(did, "removed 1 worktree")
	case removed > 1:
		did = append(did, fmt.Sprintf("removed %d worktrees", removed))
	}
	if !freed && removed == 0 && ended == "" && !announce {
		after, err := w.sample(ctx)
		if err != nil {
			return "", err
		}
		after.Action, after.Detail = "reclaimed", personLine(w.summary(after, did, kept))
		said := types.DiskSample{At: after.At, Path: after.Path, Action: "said", Detail: "nothing freed"}
		return "", writeSamples(ctx, w.Store, after, said)
	}
	return w.report(ctx, did, kept)
}

// report samples again so the line shows the space after the work in did.
func (w Watch) report(ctx context.Context, did []string, kept string) (string, error) {
	after, err := w.sample(ctx)
	if err != nil {
		return "", err
	}
	after.Action, after.Detail = "reclaimed", personLine(w.summary(after, did, kept))
	if err := writeSamples(ctx, w.Store, after); err != nil {
		return "", err
	}
	return after.Detail, w.Attention(ctx, after.Detail)
}

func (w Watch) summary(after types.DiskSample, did []string, kept string) report {
	r := report{Path: after.Path, TotalBytes: after.TotalBytes, FreeBytes: after.FreeBytes, Did: did, Kept: kept}
	if kept != "" {
		r.Waiting = "`git worktree list` names them"
		if w.ListCommand != "" {
			r.Waiting = w.ListCommand + " lists them"
		}
	}
	return r
}
