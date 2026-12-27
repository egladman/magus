package forecast

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/libs/codec/json"
	codeclines "github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/libs/reagent/object"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	"github.com/egladman/magus/types"
)

// HistoryVersion is the on-disk schema version.
// The numeric history, versions 1 to 9, is set aside and rebuilt: a derived history has no migration.
// v4 adds PassCount/FailCount/VolatileCount/RecentOutcomes; all prior versions load cleanly.
// v5 adds Runs, the per-branch log of end-to-end run outcomes.
// v6 adds Outcome.Charms and Outcome.ArgsHash, the shape of the run an outcome records.
// v7 adds Jobs, the log of terminal job outcomes the model-tier lens reads.
// v8 adds each job outcome's parent, projects and work profile, which the grouping lens reads.
// v9 adds Outcome.Curve, the run's memory over its own duration.
const HistoryVersion object.Version = "magus.forecast-history/v1alpha2"

// historyKindVersion keeps a job outcome's evidence under kind and spells findings prose.
// Job outcomes outlive their rows and cannot be rebuilt, so [upgradeHistory] converts it.
const historyKindVersion object.Version = "magus.forecast-history/v1alpha1"

// SampleWindow is the rolling window for duration percentiles (100 runs ≈ 5 CI days).
const SampleWindow = 100

// HitWindow is the rolling window for hit/miss counts; smaller so hit rates adapt faster.
const HitWindow = 50

// OutcomeWindow is the maximum per-run outcomes retained for volatility scoring.
const OutcomeWindow = 100

// hitColdStart is the minimum hit+miss observations before PredictDuration applies the hit-rate discount.
const hitColdStart = 5

// Default scheduling constants used until History.Constants is fitted from real
// observations, which is currently never: nothing in this tree calls Update with
// shardSamples, so SetupP50Ms and AlphaMs stay these defaults forever. The raw
// numbers Update would fit from exist: report.ShardTotal, written by
// (*magus.Sink).EmitShardTotal in a CI matrix run (see sink.go). But
// nothing reads that JSONL stream back into a History to close the loop.
const (
	DefaultSetupMs    Millis = 30_000
	DefaultAlphaMs    Millis = 5_000
	DefaultDurationMs int64  = 60_000 // per-project fallback when no history
)

// Millis is a duration expressed as whole milliseconds. Using a named type
// for the scheduling-cost parameters prevents mixing up the positional int64
// arguments. JSON marshaling uses the underlying int64.
type Millis int64

// TestHistorySchemaLock defines the allowlist for this repository-scoped CI cache.
// Explain why each new field is safe before adding it to the test.

// Keep source, file contents, environment, secrets, tokens, PR numbers and author
// identities out of the cache. Errors and captured output are also forbidden.

// Commit IDs and refs are permitted only in run records. Workspaces may disable
// them with ci.record_runs. The shared content-addressed cache never sees this data.

// History is the rolling store of per-project/per-target durations and scheduling constants.
type History struct {
	Version             object.Version              `json:"api_version"`
	UpdatedAt           time.Time                   `json:"updated_at"`
	Constants           Constants                   `json:"constants"`
	Projects            map[string]map[string]Stats `json:"projects"`
	Setup               []int64                     `json:"setup"`                 // shard setup times for SetupP50Ms fitting
	Alpha               []int64                     `json:"alpha"`                 // scheduling penalty observations
	WorkspaceFallbackMs int64                       `json:"workspace_fallback_ms"` // workspace-wide p75 for new projects
	// Runs is the rolling log of end-to-end runs, oldest first. See [Run]; query it
	// with [History.PassedCommit].
	Runs []Run `json:"runs,omitempty"`
	// Jobs is the rolling log of terminal job outcomes, oldest first, kept after the job
	// rows expire. See [History.RecordJob].
	Jobs []types.JobOutcome `json:"jobs,omitempty"`
}

// Run is one recorded end-to-end run of a target on a branch: what it ran at, how it
// came out, and when.
//
// A LOG rather than counters. PassCount/FailCount answer "how often does this target
// flap", a volatility question; a tally cannot answer anything about a PARTICULAR run.
// This can: which commit was verified, which broke it, how far back the last passing
// one is. "Anything merged by a run that did not pass" is not derivable from two
// integers, and it is what an affected diff has to know.
//
// Ref and Target are ON the run rather than keys above it, so a Run says what it is
// without the caller carrying the key it was filed under. One flat window is enough
// because the only recording caller is a run's aggregation step.
//
// Ref, not Branch: it is types.VCSMeta.Ref, the movable name a backend points at the
// current revision (git branch, hg named branch, jj bookmark), and it is what
// vcs.ref() already hands a magusfile.
//
// Target is recorded rather than assumed. A workspace whose pipeline anchor is not
// `ci` would otherwise read a run left by a different pipeline and treat a commit as
// verified by a gate that never looked at it.
type Run struct {
	Commit string    `json:"commit"`
	Ref    string    `json:"ref"`
	Target string    `json:"target"`
	Status RunStatus `json:"status"`
	At     time.Time `json:"at"`
}

// RunStatus is how a run came out. "Passed"/"failed" rather than green/red or
// success/failure: it is the word magus's own console prints ([pass], [fail]) and the
// one Stats already counts with.
type RunStatus string

const (
	RunPassed RunStatus = "passed"
	RunFailed RunStatus = "failed"
)

// RunWindow is the rolling window of runs kept. Matched to SampleWindow
// (roughly 5 CI days) because it answers the same kind of question over the same span,
// and because the useful reads here (the last passing commit, the current red streak)
// are all near the head of the log.
const RunWindow = 100

// JobWindow is the rolling window of job outcomes kept. Larger than RunWindow because a
// lens scores each (model tier, job kind) pair separately, and a pair needs enough
// outcomes of its own to say anything.
const JobWindow = 500

// Constants are the fitted scheduling-cost parameters: per-shard fixed cost and per-added-shard penalty.
type Constants struct {
	SetupP50Ms Millis `json:"setup_p50_ms"`
	AlphaMs    Millis `json:"alpha_ms"`
}

// BucketStats is the rolling percentile store for one workload bucket (e.g. "direct.src").
type BucketStats struct {
	P75Ms     int64   `json:"p75_ms"`
	Samples   int     `json:"samples"`
	Recent    []int64 `json:"recent"`
	HitCount  int     `json:"hit_count"`
	MissCount int     `json:"miss_count"`
	HitRate   float64 `json:"hit_rate"`
}

// Stats is one (project, target) rolling store: duration percentiles (v1+), hit rates (v3+), volatility (v4+).
type Stats struct {
	P75Ms       int64                  `json:"p75_ms"`
	Samples     int                    `json:"samples"`
	LastUpdated time.Time              `json:"last_updated"`
	Recent      []int64                `json:"recent"`
	Buckets     map[string]BucketStats `json:"buckets,omitempty"`
	HitCount    int                    `json:"hit_count"`
	MissCount   int                    `json:"miss_count"`
	HitRate     float64                `json:"hit_rate"`
	// v4+: volatility tracking
	PassCount      int       `json:"pass_count,omitempty"`
	FailCount      int       `json:"fail_count,omitempty"`
	VolatileCount  int       `json:"volatile_count,omitempty"`
	RecentOutcomes []Outcome `json:"recent_outcomes,omitempty"`
}

// OutcomeResult is one recorded run's verdict. A named string type rather than a bare
// one because the value was compared against literals at six sites: a typo in any of them
// matched nothing and silently zeroed every volatility score, which is a wrong answer that
// looks exactly like a healthy one. The underlying type stays string, so the cached JSON
// is byte-identical to what earlier versions wrote.
type OutcomeResult string

const (
	// OutcomePass is a target that succeeded on its first attempt.
	OutcomePass OutcomeResult = "pass"
	// OutcomeFail is a target that failed and stayed failed.
	OutcomeFail OutcomeResult = "fail"
	// OutcomeVolatile is a target that failed and then passed on a retry.
	OutcomeVolatile OutcomeResult = "volatile"
)

// Outcome is one recorded test-run result.
type Outcome struct {
	Result         OutcomeResult `json:"result"`
	AffectedByDiff bool          `json:"affected"`
	DurationMs     int64         `json:"duration_ms"`
	At             time.Time     `json:"at"`
	// Attempts is 1, or 2 when a volatility retry fired. Read by doctor's
	// retry-declarations check, which is the only thing that can use it: on its own it
	// is nearly redundant with Result, since a Volatile outcome already implies a retry
	// that succeeded. What it uniquely says is which FAILURES were retried and lost
	// anyway, and that is the evidence that a retry_on_volatile declaration is buying a
	// second run and no verdict.
	//
	// It went unread from the first commit until that check existed. Anything that
	// removes the last reader should remove this too, rather than leave the history
	// carrying a field implying a capability magus does not have.
	Attempts int `json:"attempts,omitempty"`
	// MaxRSSBytes is the target's peak resident memory, the maximum over every
	// process it ran. Omitted when unknown, and unknown is the honest default:
	// the platforms that cannot report it and every history file written before
	// this field existed both decode to zero.
	//
	// Zero therefore means UNMEASURED, never "used nothing". A consumer that
	// treats it as a small number will read the targets it knows least about as
	// the cheapest ones to co-schedule, which is precisely backwards.
	MaxRSSBytes int64 `json:"max_rss_bytes,omitzero"`
	// CPUMs is the CPU time, user plus system, in milliseconds, summed over every
	// process the target ran and every descendant each of those waited for (see
	// spawn.ExecResult.CPUMs). Over DurationMs it is the parallelism the run used.
	//
	// It counts only processes that ran, so an op replayed from the cache adds
	// nothing and a fully replayed target records none. Both attempts of a retried
	// target count, as DurationMs spans both. Omitted, and UNMEASURED, when zero.
	CPUMs int64 `json:"cpu_ms,omitzero"`
	// Slots is the claim the run held. A step runs the Go toolchain only that wide
	// (spawn.SeatJobserver), so CPUMs over DurationMs never exceeds it, and a width near
	// it says the claim held the run back rather than what the run needed. Omitted, and
	// UNKNOWN, when zero: such a run's width cannot be read either way.
	Slots int `json:"slots,omitzero"`
	// Curve is the run's memory over its own duration (types.Curve). The zero curve,
	// omitted, is UNMEASURED: a fully replayed run, a platform that cannot sample, or
	// an outcome written before v9.
	Curve budget.Curve `json:"curve,omitzero"`
	// Charms and ArgsHash are the run's [Shape]; the target is the key the outcome is
	// filed under. Two runs of one target reach different peaks when their shapes
	// differ (`-- -run TestOne` against the whole suite).
	//
	// ArgsHash is never empty on an outcome that recorded its shape, so empty marks one
	// written before v6, whose shape is unknown rather than "no charms, no args".
	Charms   []string `json:"charms,omitempty"`
	ArgsHash string   `json:"args_hash,omitempty"`
}

// Shape is what separates two runs of one target that can reach different peaks: the
// active charms, normalized and sorted, and whether any args were forwarded after `--`.
// Build it with [NewShape]; the zero Shape matches no outcome.
//
// ArgsHash is what an outcome records, never what a shape compares: one hash per diff
// would split a target's runs so that no shape reaches the runs a claim trusts. Narrowed
// runs pool across args instead. Charms compare all as recorded until [Shape.Reading]
// limits them to the ones the target reads.
type Shape struct {
	Charms   []string
	ArgsHash string
	Narrowed bool

	// reads is the predicate Reading set, nil until then; an outcome's charms pass
	// through it before they compare, as the shape's own did.
	reads func(charm string) bool
}

// NewShape normalizes a run's active charms and forwarded args into its Shape. Charm
// order and spelling never fork a shape: the cache key sorts charms too, and
// types.NormalizeCharm is how every consumer compares them.
func NewShape(charms, args []string) Shape {
	s := Shape{ArgsHash: ArgsHash(args), Narrowed: len(args) > 0}
	if len(charms) > 0 {
		s.Charms = normalizeCharms(charms)
	}
	return s
}

// Reading is s keeping only the charms reads accepts, the ones a target's chain reads.
// An outcome then matches it when its own charms, through the same predicate, equal what
// s kept, so a charm nothing reads never forks a shape and a read charm the outcome
// carries forks it whether or not this run carries it.
func (s Shape) Reading(reads func(charm string) bool) Shape {
	s.Charms = slices.DeleteFunc(slices.Clone(s.Charms), func(c string) bool { return !reads(c) })
	if len(s.Charms) == 0 {
		s.Charms = nil
	}
	s.reads = reads
	return s
}

// Full is s as a run with no args forwarded: the shape whose peak caps a narrowed one.
func (s Shape) Full() Shape {
	s.Narrowed = false
	return s
}

func normalizeCharms(charms []string) []string {
	norm := make([]string, 0, len(charms))
	for _, c := range charms {
		norm = append(norm, types.NormalizeCharm(c))
	}
	slices.Sort(norm)
	return slices.Compact(norm)
}

// ArgsHash is the first 32 bits of a SHA-256 over args, hex encoded. nil and empty args
// hash alike, and the result is never empty.
//
// Order matters. magus cannot know an op's grammar: `-count 1 -run X` commutes for go
// test, a script's positional args do not. The cache key hashes forwarded args in order
// for the same reason. Each arg is length-prefixed so ["a b"] and ["a", "b"] differ.
//
// 32 bits because the history travels through a CI cache and an argument can carry a
// secret. Equality is all an outcome needs; 32 bits cannot identify a secret with more
// entropy than that.
func ArgsHash(args []string) string {
	h := sha256.New()
	for _, a := range args {
		fmt.Fprintf(h, "%d:%s", len(a), a)
	}
	return hex.EncodeToString(h.Sum(nil)[:4])
}

// matches reports whether o recorded shape s: both narrowed or both full, and the same
// charms of those s reads. An outcome from before v6 matches none.
func (s Shape) matches(o Outcome) bool {
	if s.ArgsHash == "" || o.ArgsHash == "" || s.Narrowed != o.narrowed() {
		return false
	}
	charms := o.Charms
	if s.reads != nil {
		charms = slices.DeleteFunc(slices.Clone(charms), func(c string) bool { return !s.reads(c) })
	}
	return slices.Equal(s.Charms, charms)
}

// counts reports whether o is part of s's any-shape measurement: a full shape counts
// full runs only, so a narrowed run never sizes a full one, and a narrowed shape counts
// every run.
func (s Shape) counts(o Outcome) bool { return s.Narrowed || !o.narrowed() }

// narrowed reports whether o's run forwarded args. An outcome from before v6 recorded
// none and counts as narrowed, since nothing says it ran the whole target.
func (o Outcome) narrowed() bool { return o.ArgsHash != fullArgsHash }

var fullArgsHash = ArgsHash(nil)

// PredictDuration returns the predicted runtime for (project, target, tags), scaled by cache-hit probability.
// Resolution: subdir bucket → generic bucket → project p75 → workspace p75 → DefaultDurationMs.
func (h *History) PredictDuration(project, target string, tags []string) time.Duration {
	p75, hitCount, missCount, hitRate := h.resolvePrediction(project, target, tags)
	if hitCount+missCount >= hitColdStart && hitRate > 0 {
		expected := float64(p75) * (1.0 - hitRate)
		if expected < 1 {
			return time.Millisecond
		}
		return time.Duration(math.Round(expected)) * time.Millisecond
	}
	return time.Duration(p75) * time.Millisecond
}

// Measured reports whether PredictDuration answers from (project,
// target)'s own samples rather than a workspace or built-in fallback.
func (h *History) Measured(project, target string, tags []string) bool {
	for _, s := range targetHistories(h.Projects[project], target) {
		if _, _, _, _, ok := predictOne(s, tags); ok {
			return true
		}
	}
	return false
}

// targetHistories returns every Stats a project recorded for target.
//
// The history keys a target as "<spell>/<target>", stamped with the spell that ran it,
// while a plan names the bare target a magusfile declares, so an exact lookup finds
// nothing and every caller reads the fallback instead. An exact key still wins; otherwise
// every key whose trailing segment is target matches, because a target two spells serve
// runs both. Sorted, so a fold over the result is deterministic. internal/doctor's drift
// checks resolve the same way.
func targetHistories(targets map[string]Stats, target string) []Stats {
	if s, ok := targets[target]; ok {
		return []Stats{s}
	}
	var keys []string
	for key := range targets {
		if i := strings.LastIndex(key, "/"); i >= 0 && key[i+1:] == target {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	out := make([]Stats, 0, len(keys))
	for _, k := range keys {
		out = append(out, targets[k])
	}
	return out
}

// resolvePrediction returns (p75, hitCount, missCount, hitRate) for the best matching tier.
//
// Tier 3 is the tier the record path fills. Tiers 1-2 read Buckets, keyed by tags Tags()
// derives from the changed-file list, known at plan time, not at record time. Filling
// them means threading the affected set onto the outcome, a real change to what the
// record path knows.
//
// HitCount/MissCount stay unfed for the same shape of reason: a cache hit executes no
// target, so no outcome exists. hitRate stays 0 and no hit discount applies, which
// over-predicts: the safe direction for a shard planner.
func (h *History) resolvePrediction(project, target string, tags []string) (p75 int64, hitCount, missCount int, hitRate float64) {
	if targets, ok := h.Projects[project]; ok {
		found := targetHistories(targets, target)
		// Two spells serving one target run one after the other, so their predictions
		// add. The hit discount is dropped in that case rather than averaged: it applies
		// per spell, and over-predicting is the safe direction for a shard planner.
		if len(found) > 1 {
			var total int64
			for _, s := range found {
				if ms, _, _, _, ok := predictOne(s, tags); ok {
					total += ms
				}
			}
			if total > 0 {
				return total, 0, 0, 0
			}
		}
		for _, s := range found {
			if ms, hit, miss, rate, ok := predictOne(s, tags); ok {
				return ms, hit, miss, rate
			}
		}
	}
	if h.WorkspaceFallbackMs > 0 {
		return h.WorkspaceFallbackMs, 0, 0, 0
	}
	return DefaultDurationMs, 0, 0, 0
}

// predictOne walks one Stats' tiers, most specific first, and reports whether any of them
// had enough samples to answer.
func predictOne(s Stats, tags []string) (p75 int64, hitCount, missCount int, hitRate float64, ok bool) {
	// Tier 1: most-specific subdir bucket (sorted for determinism).
	if len(tags) > 0 && len(s.Buckets) > 0 {
		subdirTags := make([]string, 0, len(tags))
		for _, t := range tags {
			if strings.HasPrefix(t, "direct.") {
				subdirTags = append(subdirTags, t)
			}
		}
		slices.Sort(subdirTags)
		for _, t := range subdirTags {
			if b, ok := s.Buckets[t]; ok && b.Samples >= 3 && b.P75Ms > 0 {
				return b.P75Ms, b.HitCount, b.MissCount, b.HitRate, true
			}
		}
		// Tier 2: generic direct/transitive bucket.
		for _, t := range tags {
			if t == "direct" || t == "transitive" {
				if b, ok := s.Buckets[t]; ok && b.Samples >= 3 && b.P75Ms > 0 {
					return b.P75Ms, b.HitCount, b.MissCount, b.HitRate, true
				}
			}
		}
	}
	// Tier 3: project-wide p75.
	if s.Samples >= 3 && s.P75Ms > 0 {
		return s.P75Ms, s.HitCount, s.MissCount, s.HitRate, true
	}
	return 0, 0, 0, 0, false
}

// effectiveConstants returns Constants with built-in defaults applied.
func (h *History) effectiveConstants() Constants {
	c := h.Constants
	if c.SetupP50Ms <= 0 {
		c.SetupP50Ms = DefaultSetupMs
	}
	if c.AlphaMs <= 0 {
		c.AlphaMs = DefaultAlphaMs
	}
	return c
}

// Sample is one ingestable observation. Hit=true counts toward HitRate but skips duration updates.
type Sample struct {
	Project    string
	Target     string
	DurationMs int64
	Hit        bool // cache hit: updates HitRate only, not duration percentile
	Tags       []string
}

// ShardSample is one full-shard observation used to fit scheduling constants.
type ShardSample struct {
	SetupMs int64
	TotalMs int64
	WorkMs  int64
	NShards int
}

// ApplyDuration folds one measured run into a target's duration statistics.
//
// Exported because the record path lives in internal/ci/volatility, which sees every
// executed target, while Update ingests a batch nobody builds. The two were wired to
// different fields: run.go measured a duration into Outcome.DurationMs, nothing read it,
// and resolvePrediction returned DefaultDurationMs forever, so LPT packed uniform
// weights. One definition of "duration to p75" now, so they cannot drift apart again.
//
// at is what Merge resolves collisions on. Left zero, per-shard histories compared equal
// and merge-history kept whichever file it read first.
func ApplyDuration(st Stats, durationMs int64, at time.Time) Stats {
	if durationMs <= 0 {
		return st // an unmeasured run is not a sample; a zero would drag p75 down
	}
	st.Recent = appendCapped(st.Recent, durationMs)
	st.Samples++
	st.LastUpdated = at
	st.P75Ms = percentile(st.Recent, 0.75)
	return st
}

// Update folds project and shard samples into h, recomputing percentiles, hit rates, and workspace fallback.
func (h *History) Update(now time.Time, projectSamples []Sample, shardSamples []ShardSample) {
	if h.Projects == nil {
		h.Projects = make(map[string]map[string]Stats)
	}

	for _, s := range projectSamples {
		if s.Project == "" || s.Target == "" {
			continue
		}
		if !s.Hit && s.DurationMs <= 0 {
			continue
		}
		targets, ok := h.Projects[s.Project]
		if !ok {
			targets = make(map[string]Stats)
			h.Projects[s.Project] = targets
		}
		st := targets[s.Target]

		if s.Hit {
			(&hitWindow{&st.HitCount, &st.MissCount}).Observe(true)
			st.HitRate = hitRate(st.HitCount, st.MissCount)
			if len(s.Tags) > 0 {
				if st.Buckets == nil {
					st.Buckets = make(map[string]BucketStats)
				}
				for _, tag := range s.Tags {
					b := st.Buckets[tag]
					(&hitWindow{&b.HitCount, &b.MissCount}).Observe(true)
					b.HitRate = hitRate(b.HitCount, b.MissCount)
					st.Buckets[tag] = b
				}
			}
		} else {
			(&hitWindow{&st.HitCount, &st.MissCount}).Observe(false)
			st.HitRate = hitRate(st.HitCount, st.MissCount)
			st = ApplyDuration(st, s.DurationMs, now)
			if len(s.Tags) > 0 {
				if st.Buckets == nil {
					st.Buckets = make(map[string]BucketStats)
				}
				for _, tag := range s.Tags {
					b := st.Buckets[tag]
					(&hitWindow{&b.HitCount, &b.MissCount}).Observe(false)
					b.HitRate = hitRate(b.HitCount, b.MissCount)
					b.Recent = appendCapped(b.Recent, s.DurationMs)
					b.Samples++
					b.P75Ms = percentile(b.Recent, 0.75)
					st.Buckets[tag] = b
				}
			}
		}
		targets[s.Target] = st
	}

	for _, ss := range shardSamples {
		if ss.SetupMs > 0 {
			h.Setup = appendCapped(h.Setup, ss.SetupMs)
		}
		if ss.TotalMs > 0 && ss.WorkMs > 0 && ss.NShards > 0 {
			// `α ≈ (T_total - T_setup - W/N) / N`
			setup := h.Constants.SetupP50Ms
			if setup <= 0 {
				setup = DefaultSetupMs
			}
			residual := ss.TotalMs - int64(setup) - (ss.WorkMs / int64(ss.NShards))
			if residual > 0 {
				alpha := residual / int64(ss.NShards)
				if alpha > 0 {
					h.Alpha = appendCapped(h.Alpha, alpha)
				}
			}
		}
	}

	if len(h.Setup) > 0 {
		h.Constants.SetupP50Ms = Millis(percentile(h.Setup, 0.50))
	}
	if len(h.Alpha) > 0 {
		h.Constants.AlphaMs = Millis(percentile(h.Alpha, 0.50))
	}

	all := make([]int64, 0, len(h.Projects)*4)
	for _, targets := range h.Projects {
		for _, st := range targets {
			all = append(all, st.Recent...)
		}
	}
	if len(all) > 0 {
		h.WorkspaceFallbackMs = percentile(all, 0.75)
	}

	h.Version = HistoryVersion
	h.UpdatedAt = now
}

// hitWindow views the persisted HitCount and MissCount of a Stats or BucketStats as one
// window capped at HitWindow observations.
type hitWindow struct{ hits, misses *int }

// Observe counts a hit or a miss. Past the cap it evicts one observation of the opposite
// kind to keep the new one's signal, or of the same kind when the window holds only that.
func (w *hitWindow) Observe(hit bool) {
	if hit {
		*w.hits++
	} else {
		*w.misses++
	}
	if *w.hits+*w.misses > HitWindow {
		if hit && *w.misses > 0 {
			*w.misses--
		} else if !hit && *w.hits > 0 {
			*w.hits--
		} else if hit {
			*w.hits--
		} else {
			*w.misses--
		}
	}
}

// hitRate returns HitCount/(HitCount+MissCount), or 0 when total is zero.
func hitRate(hitCount, missCount int) float64 {
	if total := hitCount + missCount; total > 0 {
		return float64(hitCount) / float64(total)
	}
	return 0
}

// appendCapped appends v to xs and trims to the most recent SampleWindow entries.
func appendCapped(xs []int64, v int64) []int64 {
	xs = append(xs, v)
	if len(xs) > SampleWindow {
		xs = xs[len(xs)-SampleWindow:]
	}
	return xs
}

// percentile returns the p-th percentile via linear interpolation (type-7 / numpy default). Returns 0 for empty input.
func percentile(xs []int64, p float64) int64 {
	if len(xs) == 0 {
		return 0
	}
	sorted := append([]int64(nil), xs...)
	slices.Sort(sorted)

	if p <= 0 {
		return sorted[0]
	}
	if p >= 1 {
		return sorted[len(sorted)-1]
	}
	rank := p * float64(len(sorted)-1)
	lo := int(math.Floor(rank))
	hi := int(math.Ceil(rank))
	if lo == hi {
		return sorted[lo]
	}
	frac := rank - float64(lo)
	return sorted[lo] + int64(math.Round(frac*float64(sorted[hi]-sorted[lo])))
}

// Merge folds other into h, per (project, target): the entry with the newer
// LastUpdated wins. This combines the per-shard history files of one CI run —
// shards run disjoint project sets (so most entries don't collide), and where they
// do (a shared restored base), the shard that actually ran the project carries the
// freshest stats. Workspace-level fields (scheduling constants, fallback, and the
// Setup/Alpha observation windows) are taken from whichever history was updated
// most recently rather than concatenated, since shards share that base.
func (h *History) Merge(other *History) {
	if other == nil {
		return
	}
	if h.Projects == nil {
		h.Projects = make(map[string]map[string]Stats)
	}
	for project, targets := range other.Projects {
		dst, ok := h.Projects[project]
		if !ok {
			dst = make(map[string]Stats)
			h.Projects[project] = dst
		}
		for target, st := range targets {
			if cur, ok := dst[target]; !ok || st.LastUpdated.After(cur.LastUpdated) {
				dst[target] = st
			}
		}
	}
	// Runs union rather than freshest-wins: two histories being merged describe
	// different runs, not two readings of one, so keeping only the newer would discard
	// the record of everything before it.
	if len(other.Runs) > 0 {
		seen := make(map[Run]struct{}, len(h.Runs))
		for _, r := range h.Runs {
			seen[r] = struct{}{}
		}
		for _, r := range other.Runs {
			if _, dup := seen[r]; dup {
				continue
			}
			seen[r] = struct{}{}
			h.Runs = append(h.Runs, r)
		}
		slices.SortStableFunc(h.Runs, func(a, b Run) int { return a.At.Compare(b.At) })
		if len(h.Runs) > RunWindow {
			h.Runs = h.Runs[len(h.Runs)-RunWindow:]
		}
	}
	if len(other.Jobs) > 0 {
		// One attempt of one job ends once, so these three name an outcome; the struct
		// itself holds slices and pointers and cannot be a key.
		type outcomeKey struct {
			job     string
			ended   int64
			attempt int
		}
		key := func(o types.JobOutcome) outcomeKey { return outcomeKey{o.Job, o.Ended, o.Attempt} }
		seen := make(map[outcomeKey]struct{}, len(h.Jobs))
		for _, o := range h.Jobs {
			seen[key(o)] = struct{}{}
		}
		for _, o := range other.Jobs {
			if _, dup := seen[key(o)]; dup {
				continue
			}
			seen[key(o)] = struct{}{}
			h.Jobs = append(h.Jobs, o)
		}
		slices.SortStableFunc(h.Jobs, func(a, b types.JobOutcome) int { return cmp.Compare(a.Ended, b.Ended) })
		if len(h.Jobs) > JobWindow {
			h.Jobs = h.Jobs[len(h.Jobs)-JobWindow:]
		}
	}
	if h.Version == "" {
		h.Version = other.Version
	}
	if other.UpdatedAt.After(h.UpdatedAt) {
		h.UpdatedAt = other.UpdatedAt
		h.Constants = other.Constants
		h.WorkspaceFallbackMs = other.WorkspaceFallbackMs
		if len(other.Setup) > len(h.Setup) {
			h.Setup = other.Setup
		}
		if len(other.Alpha) > len(h.Alpha) {
			h.Alpha = other.Alpha
		}
	}
}

// RecordRun appends one end-to-end run to the log, trimming to [RunWindow].
// Only a caller that knows how the WHOLE run came out may call it: in a sharded CI
// run that is the aggregation job, never an individual shard, since no shard can see
// its siblings' results.
//
// Failures are recorded, not just passes: a pass-only log cannot distinguish "nothing
// has run on this ref" from "everything since has failed", and those want opposite
// responses.
//
// Recording a passing run whose affected set was empty is deliberate: skipping it
// would pin the last passing commit at whichever one last touched something and grow
// every later diff without bound.
func (h *History) RecordRun(run Run, now time.Time) {
	if run.Ref == "" || run.Commit == "" {
		return
	}
	if run.At.IsZero() {
		run.At = now
	}
	h.Runs = append(h.Runs, run)
	if len(h.Runs) > RunWindow {
		h.Runs = h.Runs[len(h.Runs)-RunWindow:]
	}
}

// RecordJob appends one terminal job outcome to the log, trimming to [JobWindow].
func (h *History) RecordJob(o types.JobOutcome) {
	h.Jobs = append(h.Jobs, o)
	if len(h.Jobs) > JobWindow {
		h.Jobs = h.Jobs[len(h.Jobs)-JobWindow:]
	}
}

// PassedCommit returns the commit ref most recently PASSED target at, and whether
// any such run is on record. Runs of another ref or target are skipped rather than
// ending the search, so a `ci` marker is not shadowed by a later `nightly` one.
//
// A false return is the ordinary case on a fresh workspace, a fork, or after the store
// aged out. Callers must have an answer for it rather than treating it as a failure,
// and must not fall back to a base that measures nothing, which is what comparing a
// ref against itself does.
func (h *History) PassedCommit(ref, target string) (string, bool) {
	for i := len(h.Runs) - 1; i >= 0; i-- {
		r := h.Runs[i]
		if !r.matches(ref, target) || r.Status != RunPassed || r.Commit == "" {
			continue
		}
		return r.Commit, true
	}
	return "", false
}

// FailedSince returns the runs of target on ref since its last passing one, oldest
// first, and is empty when the most recent run passed. It is the "what is still
// unverified" view the affected diff implies: every commit in it is one a passing run
// never covered.
func (h *History) FailedSince(ref, target string) []Run {
	var out []Run
	for i := len(h.Runs) - 1; i >= 0; i-- {
		r := h.Runs[i]
		if !r.matches(ref, target) {
			continue
		}
		if r.Status == RunPassed {
			break
		}
		out = append([]Run{r}, out...)
	}
	return out
}

// matches reports whether r is a run of the named ref and target. An empty filter
// matches anything; an empty field on the run does too, so a record written before
// either was populated is not silently invisible.
func (r Run) matches(ref, target string) bool {
	if ref != "" && r.Ref != "" && r.Ref != ref {
		return false
	}
	return target == "" || r.Target == "" || r.Target == target
}

// oldHistoryFile is the JSON document an older magus kept the history in, beside the
// store. It is named when found, never read; see [codeclines.RefuseOld].
const oldHistoryFile = "v1.json"

// historyLine is one line of the history store: one entry, or, with Removed set, the
// end of the entry its key names. Exactly one of the entry fields is set.
type historyLine struct {
	Workspace *workspaceEntry   `json:"workspace,omitempty"`
	Stats     *statsEntry       `json:"stats,omitempty"`
	Run       *Run              `json:"run,omitempty"`
	Job       *types.JobOutcome `json:"job,omitempty"`
	Removed   bool              `json:"removed,omitempty"`
}

// workspaceEntry is the History fields that are not per project, run or job.
type workspaceEntry struct {
	Version             object.Version `json:"api_version"`
	UpdatedAt           time.Time      `json:"updated_at"`
	Constants           Constants      `json:"constants"`
	Setup               []int64        `json:"setup"`
	Alpha               []int64        `json:"alpha"`
	WorkspaceFallbackMs int64          `json:"workspace_fallback_ms"`
	// Numeric is the version member of a history written before api_version; only
	// fold reads it, to set the file aside.
	Numeric *int `json:"version,omitempty"`
}

// statsEntry is the Stats of one (project, target).
type statsEntry struct {
	Project string `json:"project"`
	Target  string `json:"target"`
	Stats   `json:",inline"`
}

// UnmarshalJSON refuses a line that holds no entry or more than one, which no magus
// writes.
func (l *historyLine) UnmarshalJSON(b []byte) error {
	type plain historyLine
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	set := 0
	for _, ok := range []bool{p.Workspace != nil, p.Stats != nil, p.Run != nil, p.Job != nil} {
		if ok {
			set++
		}
	}
	if set != 1 {
		return fmt.Errorf("a history line holds one of workspace, stats, run or job, and this one holds %d", set)
	}
	*l = historyLine(p)
	return nil
}

// key names the entry: the workspace, a (project, target), a run, or one attempt of a job.
func (l historyLine) key() string {
	switch {
	case l.Workspace != nil:
		return "workspace"
	case l.Stats != nil:
		return fmt.Sprintf("stats\x00%s\x00%s", l.Stats.Project, l.Stats.Target)
	case l.Run != nil:
		r := l.Run
		return strings.Join([]string{"run", r.Commit, r.Ref, r.Target, string(r.Status), r.At.UTC().Format(time.RFC3339Nano)}, "\x00")
	case l.Job != nil:
		return fmt.Sprintf("job\x00%s\x00%d\x00%d", l.Job.Job, l.Job.Ended, l.Job.Attempt)
	}
	return ""
}

func historyLog(path string) (file.JSONL[historyLine], error) {
	old := filepath.Join(filepath.Dir(path), oldHistoryFile)
	if old == filepath.Clean(path) {
		old = ""
	}
	return file.NewJSONL(codeclines.Config[historyLine]{
		Path: path,
		Perm: 0o644,
		Key:  historyLine.key,
		Live: func(l historyLine) bool { return !l.Removed },
		Old:  old,
		Log:  slog.With(attr.Component("magus")),
	})
}

// upgradeHistory rewrites a history at [historyKindVersion] at [HistoryVersion] once, under
// the store's lock. Any other file is left for Load to judge. Like a compaction, the rewrite
// drops a last line no writer finished.
func upgradeHistory(ctx context.Context, path string) error {
	read, err := codeclines.Read(path)
	if err != nil || !holdsVersion(read, historyKindVersion) {
		return err
	}
	err = codeclines.Locked(ctx, path, func() error {
		read, err := codeclines.Read(path)
		if err != nil || !holdsVersion(read, historyKindVersion) {
			return err
		}
		lines := make([][]byte, 0, len(read.Lines))
		for _, l := range read.Lines {
			b, err := evidenceNamed(l.Text)
			if err != nil {
				return fmt.Errorf("line %d: %w", l.N, err)
			}
			lines = append(lines, b)
		}
		return codeclines.Rewrite(path, lines, 0o644)
	})
	if err != nil {
		return fmt.Errorf("forecast: upgrade history %q from %s to %s: %w", path, historyKindVersion, HistoryVersion, err)
	}
	return nil
}

// holdsVersion reports whether the last workspace line of f is at version v. A line that
// does not decode reports false.
func holdsVersion(f codeclines.File, v object.Version) bool {
	var at object.Version
	for _, l := range f.Lines {
		var line struct {
			Workspace *struct {
				Version object.Version `json:"api_version"`
			} `json:"workspace"`
		}
		if json.Unmarshal(l.Text, &line) != nil {
			return false
		}
		if line.Workspace != nil {
			at = line.Workspace.Version
		}
	}
	return at == v
}

// evidenceNamed is one line of a [historyKindVersion] history as [HistoryVersion] writes it.
// A job outcome holding both kind and evidence is refused: neither can be told for the one
// it means.
func evidenceNamed(text []byte) ([]byte, error) {
	var line map[string]json.RawMessage
	if err := json.Unmarshal(text, &line); err != nil {
		return nil, err
	}
	if raw, ok := line["workspace"]; ok {
		var w map[string]json.RawMessage
		if err := json.Unmarshal(raw, &w); err != nil {
			return nil, err
		}
		version, err := json.Marshal(HistoryVersion)
		if err != nil {
			return nil, err
		}
		w["api_version"] = version
		if line["workspace"], err = json.Marshal(w); err != nil {
			return nil, err
		}
	}
	raw, ok := line["job"]
	if !ok {
		return json.Marshal(line)
	}
	var o map[string]json.RawMessage
	if err := json.Unmarshal(raw, &o); err != nil {
		return nil, err
	}
	stored, ok := o["kind"]
	if !ok {
		return json.Marshal(line)
	}
	if _, both := o["evidence"]; both {
		return nil, fmt.Errorf("job outcome holds both kind and evidence")
	}
	var evidence types.JobEvidence
	if err := json.Unmarshal(stored, &evidence); err != nil {
		return nil, err
	}
	if evidence == "prose" {
		evidence = types.JobEvidenceFindings
	}
	var err error
	if o["evidence"], err = json.Marshal(evidence); err != nil {
		return nil, err
	}
	delete(o, "kind")
	if line["job"], err = json.Marshal(o); err != nil {
		return nil, err
	}
	return json.Marshal(line)
}

// UnsupportedVersionError is a history file a newer magus wrote. Load leaves the file
// alone: rewriting it would drop the fields this build cannot decode.
type UnsupportedVersionError struct {
	Have, Max object.Version
	Path      string
}

func (e *UnsupportedVersionError) Error() string {
	return types.FormatDiagnostic(types.StoreRecordsNewer, fmt.Sprintf(
		"history %s in %q was written by a newer magus (this build reads %s) and is left alone",
		e.Have, e.Path, e.Max))
}

// Is matches [types.StoreRecordsNewer].
func (e *UnsupportedVersionError) Is(target error) bool {
	return target == types.StoreRecordsNewer
}

// Load reads the history store at path; a missing file is not an error (returns a zero
// History). A last line no writer finished is an append in flight and is left unread.
func (h *History) Load(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := upgradeHistory(ctx, path); err != nil {
		return err
	}
	log, err := historyLog(path)
	if err != nil {
		return fmt.Errorf("read history: %w", err)
	}
	lines, err := log.Load()
	if err != nil {
		return fmt.Errorf("forecast: read history: %w", file.StoreDiagnostic(err))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return h.fold(path, lines)
}

// fold replaces h with the entries lines hold. Runs and jobs come back oldest first,
// whatever order their lines were last written in.
func (h *History) fold(path string, lines []historyLine) error {
	*h = History{Version: HistoryVersion, Projects: make(map[string]map[string]Stats)}
	var numeric *int
	for _, l := range lines {
		switch {
		case l.Workspace != nil:
			w := l.Workspace
			numeric = w.Numeric
			h.Version, h.UpdatedAt, h.Constants = w.Version, w.UpdatedAt, w.Constants
			h.Setup, h.Alpha, h.WorkspaceFallbackMs = w.Setup, w.Alpha, w.WorkspaceFallbackMs
		case l.Stats != nil:
			targets, ok := h.Projects[l.Stats.Project]
			if !ok {
				targets = make(map[string]Stats)
				h.Projects[l.Stats.Project] = targets
			}
			targets[l.Stats.Target] = l.Stats.Stats
		case l.Run != nil:
			h.Runs = append(h.Runs, *l.Run)
		case l.Job != nil:
			h.Jobs = append(h.Jobs, *l.Job)
		}
	}
	if numeric != nil {
		return h.setAside(path, fmt.Sprintf("the numeric version %d", *numeric))
	}
	if err := HistoryVersion.Refuse(h.Version); err != nil {
		if errors.Is(err, object.ErrNewer) {
			return &UnsupportedVersionError{Have: h.Version, Max: HistoryVersion, Path: path}
		}
		return h.setAside(path, fmt.Sprintf("%q", h.Version))
	}
	slices.SortStableFunc(h.Runs, func(a, b Run) int { return a.At.Compare(b.At) })
	slices.SortStableFunc(h.Jobs, func(a, b types.JobOutcome) int { return cmp.Compare(a.Ended, b.Ended) })
	return nil
}

// setAside drops a history this magus does not read and says so: it is derived, so
// the run rebuilds it from empty and the next write replaces the old entries.
func (h *History) setAside(path, what string) error {
	slog.WarnContext(context.Background(), fmt.Sprintf("history %q is %s, which this magus (%s) does not read; rebuilding it from empty and replacing it on the next write", path, what, HistoryVersion),
		attr.Component("magus"))
	*h = History{Version: HistoryVersion, Projects: make(map[string]map[string]Stats)}
	return nil
}

// lines is h as store lines: the workspace entry, each (project, target) in sorted
// order, then the runs and jobs oldest first.
func (h *History) lines() []historyLine {
	out := []historyLine{{Workspace: &workspaceEntry{
		Version: h.Version, UpdatedAt: h.UpdatedAt, Constants: h.Constants,
		Setup: h.Setup, Alpha: h.Alpha, WorkspaceFallbackMs: h.WorkspaceFallbackMs,
	}}}
	for _, project := range slices.Sorted(maps.Keys(h.Projects)) {
		targets := h.Projects[project]
		for _, target := range slices.Sorted(maps.Keys(targets)) {
			out = append(out, historyLine{Stats: &statsEntry{Project: project, Target: target, Stats: targets[target]}})
		}
	}
	for i := range h.Runs {
		out = append(out, historyLine{Run: &h.Runs[i]})
	}
	for i := range h.Jobs {
		out = append(out, historyLine{Job: &h.Jobs[i]})
	}
	return out
}

// UpdateHistory applies fn to the history at path as it stands on disk, under a
// cross-process lock, and appends a line for each entry fn changed and a removal for
// each it dropped; fn failing writes nothing.
//
// The file is shared by every workspace on the host, so a writer that loaded it before
// a run and saves it after would erase every outcome another run recorded meanwhile.
// Such a writer keeps what IT learned and replays that here instead. ctx bounds only
// the wait for the lock.
func UpdateHistory(ctx context.Context, path string, fn func(*History) error) error {
	if err := upgradeHistory(ctx, path); err != nil {
		return err
	}
	log, err := historyLog(path)
	if err != nil {
		return fmt.Errorf("update history: %w", err)
	}
	var failed error
	err = log.Update(ctx, func(entries []historyLine) []historyLine {
		var add []historyLine
		add, failed = changedLines(path, entries, fn)
		return add
	})
	if err = cmp.Or(failed, file.StoreDiagnostic(err)); err != nil {
		return fmt.Errorf("forecast: update history: %w", err)
	}
	return nil
}

// changedLines folds entries into a History, applies fn, and returns the lines that
// differ from entries: a changed or new entry, and a removal for each entry fn dropped.
// The entries are encoded before fn runs, since fn may write through slices they share.
func changedLines(path string, entries []historyLine, fn func(*History) error) ([]historyLine, error) {
	before := make(map[string][]byte, len(entries))
	for _, e := range entries {
		b, err := json.Marshal(e)
		if err != nil {
			return nil, err
		}
		before[e.key()] = b
	}
	var h History
	if err := h.fold(path, entries); err != nil {
		return nil, err
	}
	if err := fn(&h); err != nil {
		return nil, err
	}
	h.Version = HistoryVersion
	var add []historyLine
	kept := make(map[string]bool, len(entries))
	for _, l := range h.lines() {
		k := l.key()
		kept[k] = true
		b, err := json.Marshal(l)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(b, before[k]) {
			add = append(add, l)
		}
	}
	for _, e := range entries {
		if !kept[e.key()] {
			e.Removed = true
			add = append(add, e)
		}
	}
	return add, nil
}

// PredictPeakRSS returns the highest peak resident memory recorded for
// (project, target), and whether anything was recorded at all.
//
// The MAXIMUM, not a percentile. A slow run costs you the difference, so p75 is right
// for scheduling time; a run that exceeds what the machine has takes the machine down,
// so the only figure that protects a runner is the worst seen.
//
// The bool is load-bearing: every history written before peaks were recorded, every
// platform that cannot report them, and every target that has never run all decode to
// zero, and a planner reading zero as "needs nothing" would pack precisely the targets
// it knows least about onto one machine.
func (h *History) PredictPeakRSS(project, target string) (int64, bool) {
	targets, ok := h.Projects[project]
	if !ok {
		return 0, false
	}
	var max int64
	// Across every spell serving this target, because they share the runner.
	for _, s := range targetHistories(targets, target) {
		for _, o := range s.RecentOutcomes {
			if o.MaxRSSBytes > max {
				max = o.MaxRSSBytes
			}
		}
	}
	return max, max > 0
}

// Measurement is a figure taken over a set of successful runs, and how many runs it was
// taken over: a peak in bytes from [MeasuredRuns.Peak], a width in slots from
// [MeasuredRuns.Width].
type Measurement struct {
	Value int64
	Runs  int
}

// fold combines the measurements of two spells serving one target. The step runs both,
// one after the other, so the figure is the larger; Runs is the smaller, because the
// least-observed spell bounds how far the figure can be trusted.
func (a Measurement) fold(b Measurement) Measurement {
	switch {
	case b.Runs == 0:
		return a
	case a.Runs == 0:
		return b
	}
	return Measurement{Value: max(a.Value, b.Value), Runs: min(a.Runs, b.Runs)}
}

// MeasuredRuns is the successful measured runs of a [History], copied out so it can be
// read while that History goes on recording: a run records outcomes concurrently with
// the steps it is still sizing.
type MeasuredRuns struct {
	projects map[string]map[string]Stats
}

// MeasuredRuns snapshots every outcome that passed, on the first attempt or a retry, and
// recorded a peak or the CPU time it spent. A failed run is left out because it can die
// early, well below what a finished run reaches, and an unmeasured one because zero
// means unknown.
func (h *History) MeasuredRuns() MeasuredRuns {
	x := MeasuredRuns{projects: map[string]map[string]Stats{}}
	for project, targets := range h.Projects {
		for key, st := range targets {
			var kept []Outcome
			for _, o := range st.RecentOutcomes {
				if o.Result != OutcomeFail && (o.MaxRSSBytes > 0 || measuredWidth(o) || o.Curve != (budget.Curve{})) {
					kept = append(kept, Outcome{
						Result: o.Result, DurationMs: o.DurationMs, MaxRSSBytes: o.MaxRSSBytes, CPUMs: o.CPUMs,
						Slots: o.Slots, Curve: o.Curve, Charms: slices.Clone(o.Charms), ArgsHash: o.ArgsHash,
					})
				}
			}
			if len(kept) == 0 {
				continue
			}
			if x.projects[project] == nil {
				x.projects[project] = map[string]Stats{}
			}
			x.projects[project][key] = Stats{RecentOutcomes: kept}
		}
	}
	return x
}

// measuredWidth reports whether o recorded the parallelism it used and the claim it
// used it under.
func measuredWidth(o Outcome) bool { return o.CPUMs > 0 && o.DurationMs > 0 && o.Slots > 0 }

// Peak returns the highest peak resident memory, in bytes, of target's runs in project
// that recorded shape, and of the runs of target whatever their charms: every full run
// for a full shape, and every run, those from before shapes were recorded included, for
// a narrowed one. target resolves as [History.PredictPeakRSS] does.
func (x MeasuredRuns) Peak(project, target string, shape Shape) (sameShape, anyShape Measurement) {
	for _, s := range targetHistories(x.projects[project], target) {
		var same, all Measurement
		for _, o := range s.RecentOutcomes {
			if o.MaxRSSBytes <= 0 || !shape.counts(o) {
				continue
			}
			all.Value, all.Runs = max(all.Value, o.MaxRSSBytes), all.Runs+1
			if shape.matches(o) {
				same.Value, same.Runs = max(same.Value, o.MaxRSSBytes), same.Runs+1
			}
		}
		sameShape, anyShape = sameShape.fold(same), anyShape.fold(all)
	}
	return sameShape, anyShape
}

// saturatedMilli is the width, in thousandths of each slot a run held, at which the
// claim rather than the run set that width.
const saturatedMilli = 900

// Profile returns the memory profile of target's runs in project that recorded shape
// and a curve: the p90 of each bucket, the p10 and p90 of their durations, and how many
// runs it was taken over. It applies no margin and no run threshold; Runs 0 is no
// profile. target resolves as [History.PredictPeakRSS] does, and spells serving one
// target fold as [Measurement] folds: the larger bucket, the wider duration band, the
// fewer runs.
func (x MeasuredRuns) Profile(project, target string, shape Shape) budget.Profile {
	var out budget.Profile
	for _, s := range targetHistories(x.projects[project], target) {
		p := curveProfile(s.RecentOutcomes, shape)
		switch {
		case p.Runs == 0:
			continue
		case out.Runs == 0:
			out = p
			continue
		}
		for i := range out.Curve {
			out.Curve[i] = max(out.Curve[i], p.Curve[i])
		}
		out.D10Ms, out.D90Ms = min(out.D10Ms, p.D10Ms), max(out.D90Ms, p.D90Ms)
		out.Runs = min(out.Runs, p.Runs)
	}
	return out
}

// curveProfile is [MeasuredRuns.Profile] over one spell's outcomes.
func curveProfile(outcomes []Outcome, shape Shape) budget.Profile {
	var runs []Outcome
	for _, o := range outcomes {
		if o.Curve != (budget.Curve{}) && shape.matches(o) {
			runs = append(runs, o)
		}
	}
	if len(runs) == 0 {
		return budget.Profile{}
	}
	out := budget.Profile{Runs: len(runs)}
	column := make([]int64, len(runs))
	for i := range out.Curve {
		for j, o := range runs {
			column[j] = int64(o.Curve[i])
		}
		out.Curve[i] = uint32(percentile(column, 0.9))
	}
	for j, o := range runs {
		column[j] = o.DurationMs
	}
	out.D10Ms, out.D90Ms = percentile(column, 0.1), percentile(column, 0.9)
	return out
}

// Width returns how many slots target's runs in project should claim, split by shape as
// [MeasuredRuns.Peak] splits it.
//
// A run's width is its CPU time over wall time. One that reached 0.9 of the slots it
// held is saturated: the claim capped it, so its width is a floor, and the next claim
// is twice its slots until a run granted more slots than it held comes back
// unsaturated. Unsaturated runs measured what the target needed, and their 75th
// percentile, rounded up and never below one, is the width; the figure is the larger of
// the two. A percentile rather than the maximum, so one run that burst wide does not
// size every run after it.
func (x MeasuredRuns) Width(project, target string, shape Shape) (sameShape, anyShape Measurement) {
	return x.sizeWidth(project, target, shape, widthSlots)
}

// UsedWidth returns how many slots target's runs in project kept busy, over the runs
// [MeasuredRuns.Width] reads and split the same way.
//
// It is the 75th percentile of CPU time over wall time, rounded up and never below
// one. A saturated claim is never doubled. A tool that ignores its grant counts at what
// it used, which Width can understate.
func (x MeasuredRuns) UsedWidth(project, target string, shape Shape) (sameShape, anyShape Measurement) {
	return x.sizeWidth(project, target, shape, usedSlots)
}

// sizeWidth folds size over the runs of target that measured a width, split by shape.
func (x MeasuredRuns) sizeWidth(project, target string, shape Shape, size func([]Outcome) Measurement) (sameShape, anyShape Measurement) {
	for _, s := range targetHistories(x.projects[project], target) {
		var same, all []Outcome
		for _, o := range s.RecentOutcomes {
			if !measuredWidth(o) || !shape.counts(o) {
				continue
			}
			all = append(all, o)
			if shape.matches(o) {
				same = append(same, o)
			}
		}
		sameShape, anyShape = sameShape.fold(size(same)), anyShape.fold(size(all))
	}
	return sameShape, anyShape
}

// usedSlots is the width runs kept busy, as [MeasuredRuns.UsedWidth] describes.
func usedSlots(runs []Outcome) Measurement {
	if len(runs) == 0 {
		return Measurement{}
	}
	return Measurement{Value: max((usedMilli(runs)+999)/1000, 1), Runs: len(runs)}
}

// usedMilli is the 75th percentile of runs' CPU time over wall time, in thousandths of
// a core.
func usedMilli(runs []Outcome) int64 {
	milli := make([]int64, len(runs))
	for i, o := range runs {
		milli[i] = o.CPUMs * 1000 / o.DurationMs
	}
	return percentile(milli, 0.75)
}

// GrantRuns is a target's full runs that held one grant of slots.
type GrantRuns struct {
	// Slots is the grant every run counted here held.
	Slots int
	Runs  int
	// WallMs is the runs' median wall time.
	WallMs int64
	// CPUMilli is what [MeasuredRuns.UsedWidth] rounds up: the 75th percentile of CPU
	// time over wall time, in thousandths of a core.
	CPUMilli int64
}

// SlotSeconds is what one run at this grant costs the rest of the machine: the slots
// it held, for as long as it held them.
func (g GrantRuns) SlotSeconds() float64 {
	return float64(g.Slots) * float64(g.WallMs) / 1000
}

// Saturated reports whether the grant, rather than the target, set the runs' width.
// It is the rule [MeasuredRuns.Width] doubles a claim by.
func (g GrantRuns) Saturated() bool {
	return g.CPUMilli >= saturatedMilli*int64(g.Slots)
}

// Grants returns the full runs of each target in project, keyed by bare target name
// and grouped by the slots they held, narrowest first. Narrowed runs are left out, as
// a full run's claim leaves them out. Where several spells serve a target, it answers
// for the one whose runs used the most.
func (x MeasuredRuns) Grants(project string) map[string][]GrantRuns {
	out := map[string][]GrantRuns{}
	used := map[string]int64{}
	// Sorted, so two spells that used the same always answer with the same one.
	for _, key := range slices.Sorted(maps.Keys(x.projects[project])) {
		var runs []Outcome
		for _, o := range x.projects[project][key].RecentOutcomes {
			if measuredWidth(o) && !o.narrowed() {
				runs = append(runs, o)
			}
		}
		if len(runs) == 0 {
			continue
		}
		name := key
		if i := strings.LastIndex(key, "/"); i >= 0 {
			name = key[i+1:]
		}
		milli := usedMilli(runs)
		if _, seen := out[name]; seen && used[name] >= milli {
			continue
		}
		out[name], used[name] = grantRuns(runs), milli
	}
	return out
}

// grantRuns groups runs by the slots they held, narrowest first.
func grantRuns(runs []Outcome) []GrantRuns {
	held := map[int][]Outcome{}
	for _, o := range runs {
		held[o.Slots] = append(held[o.Slots], o)
	}
	out := make([]GrantRuns, 0, len(held))
	for slots, group := range held {
		wall := make([]int64, len(group))
		for i, o := range group {
			wall[i] = o.DurationMs
		}
		out = append(out, GrantRuns{Slots: slots, Runs: len(group), WallMs: percentile(wall, 0.5), CPUMilli: usedMilli(group)})
	}
	slices.SortFunc(out, func(a, b GrantRuns) int { return cmp.Compare(a.Slots, b.Slots) })
	return out
}

// widthSlots sizes a slot claim from runs that each measured a width, as
// [MeasuredRuns.Width] describes.
func widthSlots(runs []Outcome) Measurement {
	if len(runs) == 0 {
		return Measurement{}
	}
	var unsaturated []int64
	var saturatedClaim, unsaturatedClaim int
	for _, o := range runs {
		// Thousandths of a core, so percentile's integer interpolation keeps the
		// fraction that decides which way a width rounds.
		milli := o.CPUMs * 1000 / o.DurationMs
		if milli >= saturatedMilli*int64(o.Slots) {
			saturatedClaim = max(saturatedClaim, o.Slots)
			continue
		}
		unsaturated = append(unsaturated, milli)
		unsaturatedClaim = max(unsaturatedClaim, o.Slots)
	}
	var width int64
	if len(unsaturated) > 0 {
		width = max((percentile(unsaturated, 0.75)+999)/1000, 1)
	}
	if saturatedClaim >= unsaturatedClaim && saturatedClaim > 0 {
		width = max(width, 2*int64(saturatedClaim))
	}
	return Measurement{Value: width, Runs: len(runs)}
}

// FoldTargetHistories combines every spell history a project recorded for target into
// one, and reports whether any existed.
//
// Callers outside this package name the bare target a magusfile declares, while the
// history is keyed "<spell>/<target>", so a map index finds nothing. A project bound to
// several spells runs each implementation, which is why this ADDS rather than picking:
// durations and counters sum, outcomes concatenate newest last, and a failure in any of
// them failed the target. Buckets are dropped: they are per spell, and a folded row has
// no bucket set that would mean anything.
func (h *History) FoldTargetHistories(project, target string) (Stats, bool) {
	targets, ok := h.Projects[project]
	if !ok {
		return Stats{}, false
	}
	found := targetHistories(targets, target)
	if len(found) == 0 {
		return Stats{}, false
	}
	out := found[0]
	out.Buckets = nil
	for _, s := range found[1:] {
		out.P75Ms += s.P75Ms
		out.Samples += s.Samples
		out.HitCount += s.HitCount
		out.MissCount += s.MissCount
		out.PassCount += s.PassCount
		out.FailCount += s.FailCount
		out.VolatileCount += s.VolatileCount
		if s.LastUpdated.After(out.LastUpdated) {
			out.LastUpdated = s.LastUpdated
		}
		out.RecentOutcomes = append(append([]Outcome{}, out.RecentOutcomes...), s.RecentOutcomes...)
	}
	if n := out.HitCount + out.MissCount; n > 0 {
		out.HitRate = float64(out.HitCount) / float64(n)
	}
	slices.SortStableFunc(out.RecentOutcomes, func(a, b Outcome) int { return a.At.Compare(b.At) })
	if len(out.RecentOutcomes) > OutcomeWindow {
		out.RecentOutcomes = out.RecentOutcomes[len(out.RecentOutcomes)-OutcomeWindow:]
	}
	return out, true
}
