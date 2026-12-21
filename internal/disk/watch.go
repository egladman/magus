package disk

import (
	"fmt"
	"strings"
	"time"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/types"
)

const (
	minuteMs      = 60_000
	hourMs        = 60 * minuteMs
	chunkWindowMs = 10 * minuteMs
	// lowFenceMs protects a day of recent cache writes during a trim.
	lowFenceMs = 24 * hourMs
)

// thresholds holds disk settings in bytes and milliseconds. Zero disables a trigger.
type thresholds struct {
	MinFreeBytes       int64
	CriticalFreeBytes  int64
	GrowthBytesPerHour int64
	EveryMs            float64
}

// parseThresholds reads the disk section of magus config view -o json.
// Only the process printing that config knows the workspace defaults.
func parseThresholds(config string) (thresholds, error) {
	var view struct {
		Disk *struct {
			MinFreeMB       *int64 `json:"min_free_mb"`
			CriticalFreeMB  *int64 `json:"critical_free_mb"`
			GrowthMBPerHour *int64 `json:"growth_mb_per_hour"`
			SampleEvery     string `json:"sample_every"`
		} `json:"disk"`
	}
	if err := json.Unmarshal([]byte(config), &view); err != nil {
		return thresholds{}, fmt.Errorf("diskwatch: read the disk thresholds: %w", err)
	}
	d := view.Disk
	if d == nil {
		return thresholds{}, fmt.Errorf("diskwatch: the config has no disk section, the magus that printed it predates disk.*")
	}
	every, err := time.ParseDuration(d.SampleEvery)
	if err != nil || every < 0 {
		return thresholds{}, fmt.Errorf("diskwatch: disk.sample_every is not a duration: %s", d.SampleEvery)
	}
	switch {
	case d.MinFreeMB == nil:
		return thresholds{}, fmt.Errorf("diskwatch: missing disk.min_free_mb")
	case d.CriticalFreeMB == nil:
		return thresholds{}, fmt.Errorf("diskwatch: missing disk.critical_free_mb")
	case d.GrowthMBPerHour == nil:
		return thresholds{}, fmt.Errorf("diskwatch: missing disk.growth_mb_per_hour")
	}
	return thresholds{
		MinFreeBytes:       *d.MinFreeMB << 20,
		CriticalFreeBytes:  *d.CriticalFreeMB << 20,
		GrowthBytesPerHour: *d.GrowthMBPerHour << 20,
		EveryMs:            float64(every) / float64(time.Millisecond),
	}, nil
}

// due enforces a minimum interval of one minute between samples.
func due(lastMs *float64, now, everyMs float64) bool {
	return everyMs > 0 && (lastMs == nil || now-*lastMs >= max(everyMs, minuteMs))
}

// decision separates the critical warning from the triggers for a reclaim.
type decision struct {
	Reclaim  bool
	Critical bool
	Why      string
}

// decide compares consecutive readings of the same filesystem.
func decide(prev *types.DiskSample, cur types.DiskSample, t thresholds) decision {
	var why []string
	if t.MinFreeBytes > 0 && cur.FreeBytes < t.MinFreeBytes {
		why = append(why, gib(cur.FreeBytes)+" free is below disk.min_free_mb")
	}
	if prev != nil && t.GrowthBytesPerHour > 0 && cur.At > prev.At {
		hours := (cur.At - prev.At) / hourMs
		lost := prev.FreeBytes - cur.FreeBytes
		if float64(lost)/hours > float64(t.GrowthBytesPerHour) {
			why = append(why, fmt.Sprintf("%s went in %dm, past disk.growth_mb_per_hour", gib(lost), int(hours*60)))
		}
	}
	return decision{
		Reclaim:  len(why) > 0,
		Critical: t.CriticalFreeBytes > 0 && cur.FreeBytes < t.CriticalFreeBytes,
		Why:      strings.Join(why, "; "),
	}
}

// fenceMs protects recent cache entries. Fast loss alone cannot trigger a
// trim because a healthy parallel build can consume space just as quickly.
func fenceMs(cur types.DiskSample, t thresholds) float64 {
	switch {
	case t.CriticalFreeBytes > 0 && cur.FreeBytes < t.CriticalFreeBytes:
		return 6 * hourMs
	case t.MinFreeBytes > 0 && cur.FreeBytes < t.MinFreeBytes:
		return lowFenceMs
	default:
		return 0
	}
}

// chunkRunning reports an unfinished reclaim within the ten-minute window.
func chunkRunning(samples []types.DiskSample, now float64) bool {
	for i := len(samples) - 1; i >= 0; i-- {
		s := samples[i]
		switch s.Action {
		case "reclaimed":
			return false
		case "started":
			return s.At >= 0 && now-s.At < chunkWindowMs
		}
	}
	return false
}

// lastReading finds the latest reading for path, skipping markers without a size.
func lastReading(samples []types.DiskSample, path string) *types.DiskSample {
	for i := len(samples) - 1; i >= 0; i-- {
		if samples[i].Path == path && samples[i].TotalBytes > 0 {
			return &samples[i]
		}
	}
	return nil
}

// report describes the work a tick did and what remains for the person.
type report struct {
	FreeBytes  int64
	TotalBytes int64
	Path       string
	Did        []string
	Kept       string
	Waiting    string
}

func gib(bytes int64) string {
	const unit = 1 << 30
	return fmt.Sprintf("%d.%d GiB", bytes/unit, bytes%unit*10/unit)
}

// personLine formats only the observations in the completed report.
func personLine(r report) string {
	lines := []string{fmt.Sprintf("magus: disk %s free of %s on %s.", gib(r.FreeBytes), gib(r.TotalBytes), r.Path)}
	did := "nothing could be freed"
	if len(r.Did) > 0 {
		did = strings.Join(r.Did, "; ")
	}
	lines = append(lines, fmt.Sprintf("Did: %s.", did))
	if r.Kept != "" {
		lines = append(lines, fmt.Sprintf("Kept: %s.", r.Kept))
	}
	if r.Waiting != "" {
		lines = append(lines, fmt.Sprintf("Waiting on you: %s.", r.Waiting))
	}
	return strings.Join(lines, "\n")
}

// criticalLine warns when space is critical and no reclaim is under way.
func criticalLine(cur types.DiskSample) string {
	return fmt.Sprintf("magus: disk space is critical, %s free of %s on %s; "+
		"nothing is reclaiming it, since disk.min_free_mb does not ask for it. "+
		"Before more work, remove worktrees and builds you no longer need.", gib(cur.FreeBytes), gib(cur.TotalBytes), cur.Path)
}

// pendingLine finds the latest result or live reclaim since the last notice.
func pendingLine(samples []types.DiskSample, now float64) *string {
	for i := len(samples) - 1; i >= 0; i-- {
		s := samples[i]
		switch s.Action {
		case "said":
			return nil
		case "reclaimed":
			if s.Detail != "" {
				return &s.Detail
			}
		case "started":
			if left := chunkWindowMs - (now - s.At); left > 0 {
				line := fmt.Sprintf("magus: a disk reclaim is running on %s (%s); "+
					"it ends within %dm and has freed nothing it can report yet.", s.Path, s.Detail, int(left/minuteMs))
				return &line
			}
		}
	}
	return nil
}
