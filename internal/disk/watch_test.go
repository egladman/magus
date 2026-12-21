package disk

import (
	"strings"
	"testing"

	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseThresholds(t *testing.T) {
	const config = `{"disk":{"sample_every":"10m","min_free_mb":0,"critical_free_mb":2,"growth_mb_per_hour":3}}`
	got, err := parseThresholds(config)
	require.NoError(t, err)
	assert.Equal(t, thresholds{CriticalFreeBytes: 2 << 20, GrowthBytesPerHour: 3 << 20, EveryMs: 600000}, got)
	for name, bad := range map[string]string{
		"no disk section":         "{}",
		"disk.sample_every":       strings.Replace(config, "10m", "-1m", 1),
		"disk.min_free_mb":        strings.Replace(config, "min_free_mb", "missing", 1),
		"disk.critical_free_mb":   strings.Replace(config, "critical_free_mb", "missing", 1),
		"disk.growth_mb_per_hour": strings.Replace(config, "growth_mb_per_hour", "missing", 1),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseThresholds(bad)
			assert.ErrorContains(t, err, name)
		})
	}
}

func TestDue(t *testing.T) {
	zero := 0.0
	assert.True(t, due(nil, 1000, 600000))
	assert.False(t, due(&zero, 599999, 600000))
	assert.True(t, due(&zero, 600000, 600000))
	assert.False(t, due(&zero, 59000, 1000))
	assert.True(t, due(&zero, 60000, 1000))
	assert.False(t, due(nil, 1000, 0))
}

func TestDecide(t *testing.T) {
	const unit = 1 << 30
	const low = "40.0 GiB free is below disk.min_free_mb"
	const fast = "60.0 GiB went in 60m, past disk.growth_mb_per_hour"
	prev := types.DiskSample{At: hourMs, Path: "/w", TotalBytes: 500 * unit, FreeBytes: 100 * unit}
	cur := types.DiskSample{At: 2 * hourMs, Path: "/w", TotalBytes: 500 * unit, FreeBytes: 40 * unit}
	for _, tc := range []struct {
		name                  string
		min, critical, growth int64
		want                  decision
		fence                 float64
	}{
		{"low", 50, 10, 0, decision{Reclaim: true, Why: low}, 86400000},
		{"fast loss alone", 10, 10, 20, decision{Reclaim: true, Why: fast}, 0},
		{"both", 50, 45, 20, decision{Reclaim: true, Critical: true, Why: low + "; " + fast}, 21600000},
		{"at thresholds", 40, 40, 60, decision{}, 0},
		{"warning only", 0, 50, 0, decision{Critical: true}, 21600000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := thresholds{MinFreeBytes: tc.min * unit, CriticalFreeBytes: tc.critical * unit, GrowthBytesPerHour: tc.growth * unit}
			assert.Equal(t, tc.want, decide(&prev, cur, cfg))
			assert.Equal(t, tc.fence, fenceMs(cur, cfg))
		})
	}
	assert.Equal(t, decision{}, decide(nil, cur, thresholds{GrowthBytesPerHour: unit}))
	assert.Equal(t, decision{}, decide(&cur, cur, thresholds{GrowthBytesPerHour: unit}))
}

func TestLastReading(t *testing.T) {
	rows := []types.DiskSample{
		{At: 1, Path: "/w", TotalBytes: 10},
		{At: 2, Path: "/w", TotalBytes: 10},
		{At: 3, Path: "/w", Action: "started"},
		{At: 4, Path: "/other", TotalBytes: 10},
	}
	assert.Equal(t, &rows[1], lastReading(rows, "/w"))
	assert.Nil(t, lastReading(rows, "/missing"))
}

func TestPendingLine(t *testing.T) {
	rows := []types.DiskSample{
		{Path: "/w", Action: "started", Detail: "low"},
		{At: 1, Action: "reclaimed", Detail: "done"},
		{At: 2, Action: "said"},
	}
	assert.True(t, chunkRunning(rows[:1], 60000))
	assert.False(t, chunkRunning(rows[:2], 60000))
	assert.False(t, chunkRunning(rows[:1], 600000))
	running := "magus: a disk reclaim is running on /w (low); it ends within 9m and has freed nothing it can report yet."
	assert.Equal(t, &running, pendingLine(rows[:1], 60000))
	assert.Equal(t, &rows[1].Detail, pendingLine(rows[:2], 60000))
	assert.Nil(t, pendingLine(rows, 60000))
	assert.Nil(t, pendingLine(rows[:1], 600000))
}

func TestPersonLine(t *testing.T) {
	r := report{FreeBytes: 6 << 30, TotalBytes: 926 << 30, Path: "/w",
		Did: []string{"trimmed 162.9 GiB", "167.8 GiB left"}, Kept: "328 worktrees", Waiting: "list them"}
	assert.Equal(t, "magus: disk 6.0 GiB free of 926.0 GiB on /w.\nDid: trimmed 162.9 GiB; 167.8 GiB left.\n"+
		"Kept: 328 worktrees.\nWaiting on you: list them.", personLine(r))
	assert.Equal(t, "magus: disk 0.0 GiB free of 1.0 GiB on /w.\nDid: nothing could be freed.",
		personLine(report{Path: "/w", TotalBytes: 1 << 30}))
	assert.Contains(t, criticalLine(types.DiskSample{Path: "/w", FreeBytes: 1 << 29}), "0.5 GiB free of 0.0 GiB on /w; nothing is reclaiming it")
}
