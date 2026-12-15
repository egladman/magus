package magus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/observability/otlp"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/internal/sessions"
	codeclines "github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/types"
)

// CacheDescription returns the cache header's facts, for [Sink.EmitCache]: which tiers
// a run can reach ("local", or "<remote> + local"), whether it may write to them
// ("read-only" or "read+write"), and the directory holding the local tier's entries,
// shared by every checkout of the repository unless cache.dir moves it. Empty on an
// Inspect workspace, which has no cache.
func (m *Magus) CacheDescription() (tier, mode, dir string) {
	if m.cache == nil {
		return "", "", ""
	}
	return m.cache.Description()
}

// PruneCache removes entries older than cutoff and GC-collects orphaned blobs.
func (m *Magus) PruneCache(ctx context.Context, cutoff time.Time, dryRun bool) (removed int, freed int64, err error) {
	if m.cache == nil {
		return 0, 0, types.ErrNoCache
	}
	return m.cache.Prune(ctx, cutoff, dryRun)
}

// PruneRemoteCache evicts entries from the configured remote cache backend per a
// retention policy (age and/or newest-N). Errors when no remote backend is wired, the
// backend can't prune, or it's inactive here. Scalar args keep this public facade free
// of the internal cache.RetentionPolicy type.
func (m *Magus) PruneRemoteCache(ctx context.Context, olderThan time.Duration, keepLast int, dryRun bool) error {
	if m.cache == nil {
		return types.ErrNoCache
	}
	return m.cache.PruneRemote(m.ContextWithSecrets(ctx), cache.RetentionPolicy{OlderThan: olderThan, KeepLast: keepLast, DryRun: dryRun})
}

// ExportCache writes the entire cache to w as a gzip-compressed tar archive.
// Returns [types.ErrNoCache] on Inspect workspaces.
func (m *Magus) ExportCache(ctx context.Context, w io.Writer) error {
	if m.cache == nil {
		return types.ErrNoCache
	}
	return m.cache.Export(ctx, w)
}

// ImportCache extracts a gzip-compressed tar archive produced by [Magus.ExportCache].
// Returns [types.ErrNoCache] on Inspect workspaces.
func (m *Magus) ImportCache(ctx context.Context, r io.Reader) error {
	if m.cache == nil {
		return types.ErrNoCache
	}
	return m.cache.Import(ctx, r)
}

// SpellCache is what saving or restoring one spell's declared caches did.
type SpellCache struct {
	Spell string
	// Key is the remote key stored, found stored, or restored; "" when a restore found
	// no verified bundle.
	Key string
	// Exact reports a restore whose lockfiles matched the workspace's.
	Exact bool
	// Present reports a save that found the day's bundle already stored.
	Present bool
	// Inactive reports a restore that found the remote backend inactive here.
	Inactive bool
	Files    int
	Bytes    int64
	// Skipped is the unused entries a save left out, or the files a restore found present.
	Skipped     int
	Transferred int64
	// Refused names each bundle that failed verification, with the reason.
	Refused []string
	// Dirs are the directories bundled or restored into, as ENV=path.
	Dirs []string
}

// SaveSpellCaches signs the caches every spell the workspace resolves declares, one
// bundle per spell, and stores them in the remote tier. Of a cache whose tool dates
// what it uses, only entries dated since the last restore are kept. It errors when no
// remote is wired or this run may not write it; a workspace whose spells declare no
// cache saves nothing.
func (m *Magus) SaveSpellCaches(ctx context.Context) ([]SpellCache, error) {
	return m.eachSpellCache(ctx, m.cache.SaveSpellCache)
}

// RestoreSpellCaches restores, for every spell the workspace resolves that declares
// caches, the newest verified bundle from the remote tier. Finding none is not an
// error; a bundle that fails verification is never restored and is named in Refused.
func (m *Magus) RestoreSpellCaches(ctx context.Context) ([]SpellCache, error) {
	return m.eachSpellCache(ctx, m.cache.RestoreSpellCache)
}

func (m *Magus) eachSpellCache(ctx context.Context, do func(context.Context, cache.SpellCacheKey, []cache.SpellCacheRoot) (cache.SpellCacheResult, error)) ([]SpellCache, error) {
	if m.cache == nil {
		return nil, types.ErrNoCache
	}
	declared, err := m.spellCaches(ctx)
	if err != nil {
		return nil, err
	}
	ctx = m.ContextWithSecrets(ctx)
	out := make([]SpellCache, 0, len(declared))
	for _, d := range declared {
		res, err := do(ctx, d.key, d.roots)
		out = append(out, SpellCache{
			Spell: d.key.Spell, Key: res.Key, Exact: res.Exact, Present: res.Present, Inactive: res.Inactive,
			Files: res.Files, Bytes: res.Bytes, Skipped: res.Skipped, Transferred: res.Transferred,
			Refused: res.Refused, Dirs: d.dirs,
		})
		if err != nil {
			return out, fmt.Errorf("magus: %s's caches: %w", d.key.Spell, err)
		}
	}
	return out, nil
}

type declaredCaches struct {
	key   cache.SpellCacheKey
	roots []cache.SpellCacheRoot
	dirs  []string
}

// spellCaches resolves, for each spell a project resolved that declares caches, the
// bundle key and where each cache lives as the sandbox locates it under this process's
// environment. The key is the host platform and the spell's tool versions, as they key
// its targets, and the lockfiles its manifests name in those projects.
func (m *Magus) spellCaches(ctx context.Context) ([]declaredCaches, error) {
	bySpell := map[string]*spell.Spell{}
	projects := map[string][]*types.Project{}
	for _, p := range m.All() {
		for _, s := range p.ResolvedSpells {
			if sb := s.Sandbox(); sb == nil || len(sb.Caches) == 0 {
				continue
			}
			bySpell[s.Name()] = s
			projects[s.Name()] = append(projects[s.Name()], p)
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("locate spell caches: %w", err)
	}
	var out []declaredCaches
	for _, name := range slices.Sorted(maps.Keys(bySpell)) {
		s, sb := bySpell[name], bySpell[name].Sandbox()
		tools := []string{"platform:" + runtime.GOOS + "/" + runtime.GOARCH}
		byProject, err := m.toolVersionsByProject(ctx, projects[name])
		if err != nil {
			return nil, err
		}
		for _, lines := range byProject {
			for _, l := range lines {
				if strings.HasPrefix(l, name+":") {
					tools = append(tools, l)
				}
			}
		}
		locks, err := m.spellLocks(s, projects[name])
		if err != nil {
			return nil, err
		}
		// The process environment, never the workspace's (WithEnv): the spell's processes
		// inherit it, so it locates the caches they write.
		located := sandbox.CacheDirs(*sb, os.Environ(), home)
		d := declaredCaches{key: cache.NewSpellCacheKey(name, tools, locks)}
		for _, c := range sb.Caches {
			dir := located[c.Env]
			if dir == "" {
				return nil, fmt.Errorf("magus: spell %s declares the cache %s, which locates no directory here", name, c.Env)
			}
			d.roots = append(d.roots, cache.SpellCacheRoot{Name: c.Env, Dir: dir, StampsUse: c.StampsUse, Skip: c.Skip})
			d.dirs = append(d.dirs, fmt.Sprintf("%s=%s", c.Env, dir))
		}
		out = append(out, d)
	}
	return out, nil
}

// spellLocks reads the lockfiles s's manifests name in each of projects, keyed by
// workspace-relative path.
func (m *Magus) spellLocks(s *spell.Spell, projects []*types.Project) (map[string][]byte, error) {
	locks := map[string][]byte{}
	for _, p := range projects {
		for _, man := range s.Manifests() {
			if _, err := os.Stat(filepath.Join(p.Dir, man.Value)); err != nil {
				continue
			}
			for _, lock := range man.LockCandidates {
				path := filepath.Join(p.Dir, lock)
				data, err := os.ReadFile(path)
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				if err != nil {
					return nil, fmt.Errorf("magus: %w", err)
				}
				rel, err := filepath.Rel(m.ws.Root, path)
				if err != nil {
					return nil, err
				}
				locks[filepath.ToSlash(rel)] = data
			}
		}
	}
	return locks, nil
}

// CacheStats is this workspace's live cache counters (hits/misses/errors), a caller-facing
// projection of [cache.Stats] that carries no type from an internal/ package.
type CacheStats struct {
	Hit   int
	Miss  int
	Error int
	// Permitted counts targets that passed by a deviation ledger, apart from Miss.
	Permitted int
	// SavedMs is the summed recorded duration of the runs those hits replayed: work the cache
	// avoided, measured per entry rather than averaged. Understates when an entry predates the
	// recorded duration; never overstates.
	SavedMs int64
}

// CacheStats returns this workspace's live cache counters (hits/misses/errors) accumulated
// since the cache was opened. In server mode the cache is long-lived, so these grow across
// adopted runs: the source for the /dashboard cache-activity panel. Zero value when no cache
// is attached (an Inspect workspace).
func (m *Magus) CacheStats() CacheStats {
	if m.cache == nil {
		return CacheStats{}
	}
	s := m.cache.Stats()
	return CacheStats{Hit: s.Hit, Miss: s.Miss, Error: s.Error, SavedMs: s.SavedMs, Permitted: s.Permitted}
}

// CacheDiskBytes returns the approximate on-disk size of this workspace's cache in bytes
// (memoized; cheap to poll). Zero when no cache is attached.
func (m *Magus) CacheDiskBytes() int64 {
	if m.cache == nil {
		return 0
	}
	return m.cache.DiskBytes()
}

// SecretProvider returns the NAME of the secret-provider spell this workspace's magusfile
// selected, or "" when none is declared and the built-in environment provider applies.
//
// The name only. There is deliberately no accessor for the references a workspace can
// reach, let alone their values: a standing inventory of what a build can fetch is a map
// of what to go after, and magus does not store secrets in the first place: it reads them
// through a provider. Which provider is loaded is configuration a reader should be able to
// see; what it can reach is not magus's to publish.
func (m *Magus) SecretProvider() string { return m.choices.SecretProvider }

// MetricsSnapshot returns this workspace's current metrics as standard OTLP protobuf (an
// ExportMetricsServiceRequest), or (nil, nil) when metrics collection was not enabled at Open
// (the CLI default). A workspace opened with [WithMetricsCollection] can export this to any
// OTLP-compatible collector. Reuses magus's existing OTel instruments; no bespoke metrics
// contract. Its only caller today is the test suite.
func (m *Magus) MetricsSnapshot(ctx context.Context) ([]byte, error) {
	if m.tel == nil {
		return nil, nil
	}
	return m.tel.Snapshot(ctx)
}

// MetricsCollector wraps [otlp.Collector] for the SDK boundary: the same one in-process
// metricdata read, exposed without naming an internal/ type.
type MetricsCollector struct{ c *otlp.Collector }

// Collect gathers the current metricdata from the underlying reader. See
// [otlp.Collector.Collect].
func (c *MetricsCollector) Collect(ctx context.Context) (metricdata.ResourceMetrics, error) {
	return c.c.Collect(ctx)
}

// MetricsCollector returns a narrow accessor over this workspace's in-process metrics
// ManualReader for the server's derived-dashboard aggregation, or (nil, false) when metrics
// collection was not enabled at Open (the CLI default). Unlike [Magus.MetricsSnapshot] (OTLP
// bytes for external export), this reads raw metricdata (histogram buckets and counters)
// with no exporter hop and without exposing the generated dashboard proto here.
func (m *Magus) MetricsCollector() (*MetricsCollector, bool) {
	if m.tel == nil {
		return nil, false
	}
	c, ok := otlp.ManualCollector(m.tel)
	if !ok {
		return nil, false
	}
	return &MetricsCollector{c: c}, true
}

// DiskReclaim is what a reclaim reads off this workspace: every cache a
// resolved spell gives a trim budget, located under this process's environment,
// and the script serving event:disk-low. A budgeted cache that locates nowhere
// is an error.
func (m *Magus) DiskReclaim() (types.DiskReclaim, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return types.DiskReclaim{}, fmt.Errorf("locate spell caches: %w", err)
	}
	found := types.DiskReclaim{Caches: []types.SpellCache{}}
	seen := map[string]bool{}
	for _, p := range m.All() {
		for _, s := range p.ResolvedSpells {
			sb := s.Sandbox()
			if sb == nil || seen[s.Name()] {
				continue
			}
			seen[s.Name()] = true
			located := sandbox.CacheDirs(*sb, os.Environ(), home)
			for _, c := range sb.Caches {
				if c.TrimMB < 1 {
					continue
				}
				if located[c.Env] == "" {
					return found, fmt.Errorf("magus: spell %s gives the cache %s a trim budget, and it locates no directory here", s.Name(), c.Env)
				}
				found.Caches = append(found.Caches, types.SpellCache{Spell: s.Name(), Env: c.Env, Dir: located[c.Env], TrimMB: c.TrimMB})
			}
		}
	}
	slices.SortFunc(found.Caches, func(a, b types.SpellCache) int { return strings.Compare(a.Spell+a.Env, b.Spell+b.Env) })
	next, err := hint.MatchScripts(m.CacheDir(), hint.EventDiskLow, nil)
	if err != nil {
		return found, err
	}
	if len(next) > 0 {
		found.ListCommand = next[0].Run
	}
	return found, nil
}

// FileDiskAttention opens the attention request a reclaim files for a person.
// It keeps one id, so a request still open is not filed again.
func (m *Magus) FileDiskAttention(ctx context.Context, message string) error {
	dir, err := sessions.Dir(m.ws.Root)
	if err != nil {
		return err
	}
	_, _, err = sessions.OpenRequest(ctx, dir, diskAttentionSource, sessions.AttentionOpen{
		Outcome:  string(types.OutcomeDiagnostic),
		Severity: string(types.SeverityWarning),
		Source:   diskAttentionSource,
		Message:  message,
	}, session.InvocationStart{Origin: recorder.LocalOrigin(ctx), Workspace: m.ws.Root})
	return err
}

const diskAttentionSource = "magus/disk-reclaim"

// CacheDir returns the resolved workspace cache directory: the same location the
// journal run logs and per-ref output store live under. Callers that persist their own
// adjacent stores (e.g. the MCP audit log) hang them off this so everything shares one
// cache root and one retention regime.
func (m *Magus) CacheDir() string {
	return resolveCacheDir(m.ws.Root, m.cfg)
}

// ResolveCacheDir returns the cache directory that an Open or Inspect workspace rooted at root
// would use without discovering projects or evaluating magusfiles. Auxiliary writers that need the
// shared cache location before a command runs use this narrow path so instrumentation does not pay
// workspace-load cost merely to append an event.
func ResolveCacheDir(root string, opts ...Option) (string, error) {
	cfg, err := loadConfig(root, opts...)
	if err != nil {
		return "", err
	}
	return resolveCacheDir(root, cfg), nil
}

// StoreDir is the store every checkout of the workspace's repository shares; see
// [config.StoreDir].
func (m *Magus) StoreDir() (string, error) {
	return config.StoreDir(m.ws.Root, m.cfg)
}

// ResolveStoreDir is the store an Open of the workspace at root would share, read without
// opening it, as ResolveCacheDir reads the cache directory.
func ResolveStoreDir(root string, opts ...Option) (string, error) {
	cfg, err := loadConfig(root, opts...)
	if err != nil {
		return "", err
	}
	return config.StoreDir(root, cfg)
}

// CacheKeyVersion is the hashing-scheme version this binary computes cache keys
// with. Two keys from different schemes are not comparable, which is what makes a
// mismatch worth reporting rather than treating as changed inputs.
const CacheKeyVersion = cache.KeyVersion

// OutputDescriptor is a stored target execution's identity and outcome, the metadata
// behind a target-output ref.
type OutputDescriptor = types.OutputDescriptor

func newOutputDescriptor(d cache.OutputDescriptor) OutputDescriptor {
	return OutputDescriptor{
		Ref: d.Ref, Project: d.Project, Target: d.Target, Inv: d.Inv,
		Failed: d.Failed, ErrMsg: d.ErrMsg, FailedNeeds: d.FailedNeeds,
		TimestampMs: d.TimestampMs, DurationMs: d.DurationMs,
		Key: d.Key, KeyVersion: d.KeyVersion, SettledKey: d.SettledKey, Attempt: d.Attempt, MagusVersion: d.MagusVersion,
		Revision: d.Revision, Dirty: d.Dirty,
		Spell: d.Spell, ExtraArgs: d.ExtraArgs, VCSName: d.VCSName, Platform: d.Platform,
		Lease: d.Lease,
	}
}

// OutputByRef resolves a target-output reference id (or a unique prefix, git-style)
// to its reconstructed raw text and metadata. It reads the output store directly from
// the resolved cache dir, so it works on Inspect workspaces too (no live cache needed)
// - the retrieval path for `magus query output <ref>` (print). Returns fs.ErrNotExist when no
// ref matches, or *cache.AmbiguousRefError when a prefix matches several.
//
// A ref this checkout does not hold is read from the checkout the repo-wide session store
// records as having run it, read-only, with a notice naming that checkout on ctx's logger.
// A miss is a *cache.RefNotFoundError (through errors.As) that names that checkout and the
// command to read it there.
func (m *Magus) OutputByRef(ctx context.Context, ref string) ([]byte, OutputDescriptor, error) {
	var data []byte
	var d cache.OutputDescriptor
	err := m.readRef(ctx, ref, func(dir string) (err error) {
		data, d, err = cache.NewOutputStore(dir).ByRef(ref)
		return err
	})
	if err != nil {
		return nil, OutputDescriptor{}, err
	}
	return data, newOutputDescriptor(d), nil
}

// OutputAttempts lists every stored execution of the step ref names, newest first: the
// keep-last-K history behind one portable ref, for `magus query output <ref> --attempts`.
// Like OutputByRef it reads the store straight off the resolved cache dir, so Inspect
// workspaces work too, and reads another checkout's as OutputByRef does. Returns an error
// that is fs.ErrNotExist when no ref matches, or *cache.AmbiguousRefError when a prefix
// matches several.
func (m *Magus) OutputAttempts(ctx context.Context, ref string) ([]OutputDescriptor, error) {
	var list []cache.OutputDescriptor
	err := m.readRef(ctx, ref, func(dir string) (err error) {
		list, err = cache.NewOutputStore(dir).Attempts(ref)
		return err
	})
	if err != nil {
		return nil, err
	}
	out := make([]OutputDescriptor, len(list))
	for i, d := range list {
		out[i] = newOutputDescriptor(d)
	}
	return out, nil
}

// PublishOutput uploads the run behind ref to the configured remote cache as a signed
// OUTPUT BUNDLE, and returns the ref a teammate can then resolve. A passing run's
// output already travels with its cache artifact; this is what makes a FAILING run
// (never cached, never pushed) shareable, and it is always an explicit act because
// captured output can contain anything the target printed. The bundle carries no
// manifest and no blobs, so it can never be replayed as a cache hit. Requires a
// remote backend and a signing key; [types.ErrNoCache] on an Inspect workspace.
func (m *Magus) PublishOutput(ctx context.Context, ref string) (string, error) {
	if m.cache == nil {
		return "", types.ErrNoCache
	}
	return m.cache.PublishOutput(m.ContextWithSecrets(ctx), ref)
}

// OutputByRefRemote resolves a ref to its captured bytes and descriptor, falling back
// to the remote published-output namespace when the ref is unknown locally, so an
// inspect line pasted from CI or a teammate resolves even on a machine that never ran
// the target. Requires a live cache (the remote backend and trust set live there); on
// an Inspect workspace it degrades to the local-only path.
func (m *Magus) OutputByRefRemote(ctx context.Context, ref string) ([]byte, OutputDescriptor, error) {
	data, desc, err := m.OutputByRef(ctx, ref)
	var miss *refMiss
	if m.cache == nil || !errors.As(err, &miss) {
		return data, desc, err
	}
	// Another checkout's store is local and free; the remote namespace is a network call,
	// so it is asked last.
	data, d, err := m.cache.OutputByRef(m.ContextWithSecrets(ctx), ref)
	var missing *cache.RefNotFoundError
	if errors.As(err, &missing) {
		miss.foldInto(missing)
	}
	return data, newOutputDescriptor(d), err
}

// OutputDescriptorByRef resolves a ref to just its stored descriptor, without reading
// the output blob. The metadata views (`query output <ref> --meta`, `describe target
// --cache --against <ref>`) want the identity, not the bytes, and a captured log can
// be large. It reads another checkout's store as [Magus.OutputByRef] does.
func (m *Magus) OutputDescriptorByRef(ctx context.Context, ref string) (OutputDescriptor, error) {
	var d cache.OutputDescriptor
	err := m.readRef(ctx, ref, func(dir string) (err error) {
		d, err = cache.NewOutputStore(dir).DescriptorByRef(ref)
		return err
	})
	if err != nil {
		return OutputDescriptor{}, err
	}
	return newOutputDescriptor(d), nil
}

// OutputKeyInputs returns the pre-hash key inputs stored behind ref: the deterministic
// label:value lines hashStep consumed to mint the step's cache key, secret-redacted at
// write. They feed `magus query output <ref> --meta`
// (component-class digests) and `describe target --cache --against <ref>` (the exact
// disagreeing line). Returns fs.ErrNotExist when the ref resolves but the run predates
// key-input persistence. A ref this checkout does not know is read from another
// checkout's store as [Magus.OutputByRef] does, without a notice: the descriptor lookup
// that precedes this call has already said which checkout answered.
func (m *Magus) OutputKeyInputs(ctx context.Context, ref string) ([]string, error) {
	store := cache.NewOutputStore(resolveCacheDir(m.ws.Root, m.cfg))
	lines, err := store.KeyInputsByRef(ref)
	if !errors.Is(err, fs.ErrNotExist) {
		return lines, err
	}
	// A ref that resolves here but has no lines predates persistence; only an unknown ref
	// is another checkout's.
	if _, derr := store.DescriptorByRef(ref); derr == nil {
		return nil, err
	}
	// The search ends at the first checkout whose descriptor resolves, so the lines
	// always come from the store that holds the descriptor the caller already read.
	var predates error
	_, err = m.searchOtherCheckouts(ctx, ref, func(dir string) error {
		other := cache.NewOutputStore(dir)
		if _, err := other.DescriptorByRef(ref); err != nil {
			return err
		}
		var err error
		lines, err = other.KeyInputsByRef(ref)
		if errors.Is(err, fs.ErrNotExist) {
			predates = err
			return nil
		}
		return err
	})
	if predates != nil {
		return nil, predates
	}
	return lines, err
}

// LastRecordedRun returns the most recent cache entry recorded for target in projectPath
// together with the key inputs behind it: the peer `describe target --cache` compares a
// live key against to explain why a run here would MISS. Wraps fs.ErrNotExist when
// nothing is recorded for that target; [types.ErrNoCache] on an Inspect workspace; the
// context's error when ctx is already done.
func (w internals) LastRecordedRun(ctx context.Context, projectPath, target string) (cache.RecordedRun, error) {
	m := w.Magus
	if m.cache == nil {
		return cache.RecordedRun{}, types.ErrNoCache
	}
	if err := ctx.Err(); err != nil {
		return cache.RecordedRun{}, err
	}
	return m.cache.LastRecordedRun(projectPath, target)
}

// InvocationByID resolves an invocation id (OutputDescriptor.Inv) to its run header (the command
// lineage (subcommand/args/trigger), timing, and outcome) read from the union run log. It is the
// lineage source for `magus query output <ref> --meta` and the viewer. Returns fs.ErrNotExist when
// the run log has aged out.
func (m *Magus) InvocationByID(inv string) (Invocation, error) {
	raw, err := journal.ReadInvocation(context.Background(), m.runsDir(), inv)
	return newInvocation(raw), err
}

func (m *Magus) runsDir() string {
	return filepath.Join(resolveCacheDir(m.ws.Root, m.cfg), cache.RunsDir)
}

// InvocationEventsByID resolves an invocation id to its run header AND the events behind it.
// [Magus.InvocationByID] answers "what was this run"; this answers "what happened during it",
// which is what an audit of a run's credential reads needs. Returns fs.ErrNotExist when the run
// log has aged out.
func (m *Magus) InvocationEventsByID(inv string) (Invocation, []Event, error) {
	ctx := context.Background()
	raw, err := journal.ReadInvocation(ctx, m.runsDir(), inv)
	if err != nil {
		return Invocation{}, nil, err
	}
	var events []Event
	for r, err := range journal.Records(ctx, m.runsDir(), inv) {
		if errors.Is(err, codeclines.ErrUndecodable) {
			continue
		}
		if err != nil {
			return Invocation{}, nil, err
		}
		ev, err := newEvent(r)
		if err != nil {
			return Invocation{}, nil, err
		}
		events = append(events, ev)
	}
	return newInvocation(raw), events, nil
}

// TailLog returns the log-file path of the most recent cache entry for projectPath,
// optionally restricted to target. Wraps fs.ErrNotExist when not found; [types.ErrNoCache] on Inspect.
func (m *Magus) TailLog(projectPath, target string) (logPath string, err error) {
	if m.cache == nil {
		return "", types.ErrNoCache
	}
	if target != "" {
		_, logPath, err = m.cache.LastEntryForTarget(projectPath, target)
		return logPath, err
	}
	_, logPath, err = m.cache.LastEntry(projectPath)
	return logPath, err
}

// ListArtifacts returns every cached version of the workspace-relative wsPath,
// newest first, with identical consecutive content collapsed.
//
// Returns types.ErrNoCache on an Inspect workspace: "no versions" and "no store to
// look in" are different answers.
func (w internals) ListArtifacts(ctx context.Context, projectPath, wsPath string) ([]cache.ArtifactVersion, error) {
	m := w.Magus
	if m.cache == nil {
		return nil, types.ErrNoCache
	}
	return m.cache.ListArtifacts(ctx, projectPath, wsPath)
}

// GetArtifact writes a cached version to dst, cloning from the store when
// the filesystem supports reflink.
func (w internals) GetArtifact(ctx context.Context, v cache.ArtifactVersion, dst string) error {
	m := w.Magus
	if m.cache == nil {
		return types.ErrNoCache
	}
	return m.cache.GetArtifact(ctx, v, dst)
}
