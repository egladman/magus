package cache

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/egladman/magus/internal/ci/annotate"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/httpx"
	"github.com/egladman/magus/internal/interactive"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/proc/spawn"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/types"
)

// Cache is an on-disk content-addressed build cache handle.
//
// The local store separates blobs (cas/), manifests and logs. An optional types.CacheBackend
// restores misses and publishes builds to a shared store.
type Cache struct {
	// dir holds what one checkout keeps: its output store, run journals, mtime memo,
	// in-flight records and live build logs.
	dir string
	// store holds the content-addressed entries (cas/, manifests/, logs/), which name no
	// checkout and so may be shared by every checkout of a repository. dir unless
	// WithStoreDir names another.
	store string
	// inflight records running targets on disk so a killed run can be reported by the
	// next one; nil when the cache has no directory to write into.
	inflight *inflight
	// machine arbitrates concurrency slots and declared memory across every magus on
	// the host; nil when no arbiter was wired, which admits every step as before. Built
	// in Open from the fields below, which is where the caller's logger exists.
	machine         *machineGate
	machineAdmitter MachineAdmitter
	machineRequired bool
	machineWait     time.Duration
	// The tiers Run walks, local first, built once in Open from the option inputs below.
	local          *localTier
	remote         *remoteTier // nil when no backend is configured
	tiers          []tier
	localWrite     bool
	remoteWrite    *bool // nil = follow localWrite; set = declared, and required when true
	backend        types.CacheBackend
	remoteDown     *remoteUnavailable // a wired backend that did not start; see WithRemoteUnavailable
	sizeMB         int
	maxImportBytes int64 // per-entry cap for Import; 0 uses defaultMaxImportBytes
	log            *slog.Logger
	logFormat      string     // log.format; a step's captured log renders in it
	logLevel       slog.Level // effective minimum level; used by captureRun
	silent         bool       // silent output mode: bounded failure dumps + bubbled important lines
	collapse       bool       // collapse-on-success: withhold live subprocess output, replay it only on failure
	recordsOnly    bool       // -o jsonl: no free text on the terminal; see WithRecordOnlyOutput
	hits           atomic.Int64
	misses         atomic.Int64
	permitted      atomic.Int64
	errs           atomic.Int64
	savedMs        atomic.Int64 // summed Manifest.DurationMs over hits: work replayed instead of run
	files          atomic.Int64 // summed Result.Files over every step that reached a result
	slots          atomic.Int64 // widest Claim.Slots any step ran under
	diskMu         sync.Mutex   // guards the memoized on-disk size below
	diskBytes      int64        // last computed cache size in bytes
	diskAt         time.Time    // when diskBytes was computed (zero = never)
	mtimes         *mtimeStore  // mtime fast-path for source hashing
	outputs        *OutputStore // per-execution captured-output store (target output refs)
	coverage       coverageQueue
	exportMu       sync.RWMutex // guards Export/Import against concurrent Run writes
	evictMu        sync.Mutex   // serializes evictLRU so concurrent Runs don't over-evict each other's fresh manifests
	failureHinted  sync.Map     // cache key -> struct{}: keys emitUnchangedFailureHint already spoke for
	writers        writeWindows // running steps, so MGS4011 never blames a peer's write
	// annotator folds failure output and raises notices for whichever CI
	// provider is running the job; Nop off CI, so call sites never branch.
	// annotateMu serializes a whole failure block (group open, dump, group
	// close): projects run concurrently, and a peer's output landing between
	// a group's markers would fold that peer's log into this project's
	// section.
	annotator  annotate.Annotator
	annotateMu sync.Mutex

	// Remote-artifact signing: signer signs on push, verifier authenticates on
	// import. signingSeed/trustedKeys hold the raw option inputs until Open builds
	// the keys, so option application stays error-free and keys validate once.
	signer         *signer
	verifier       *verifier
	signingSeed    []byte
	trustedKeys    [][]byte
	insecureRemote bool // explicit opt-out: allow a remote backend with no trust set

	// platform is runtime.GOOS+"/"+runtime.GOARCH, stamped onto every manifest this
	// Cache writes and checked against every manifest it reads (readManifest,
	// importArtifact); see Manifest.Platform. Set from runtime.* in Open; a test-only
	// Option overrides it so both branches of the guard are reachable without two
	// machines.
	platform string
}

const defaultMaxImportBytes int64 = 10 << 30

// Stats holds per-Cache counters reported in the end-of-run summary.
type Stats struct {
	Hit   int
	Miss  int
	Error int
	// Permitted counts targets that ran and passed by a deviation ledger. They
	// are not in Miss: a reader of `ran` must not take them for a plain pass.
	Permitted int
	// SavedMs is the summed recorded duration of the runs those hits replayed. Measured, not
	// modeled: each figure is how long that exact target took on this machine when it last ran.
	// Understates when entries predate Manifest.DurationMs, and never overstates.
	SavedMs int64
	// Files sums the input files the steps' keys hashed. A hit counts too.
	Files int
	// Slots is the widest grant any step ran under. Zero when none ran.
	Slots int
}

// Step is the hashable description of a cached build step.
//
// Every glob list here is a union of declared globs, each carrying its own exclusions
// (types.Glob), relative to WorkspaceRoot.
type Step struct {
	ProjectPath string       // repo-relative project directory
	Sources     []types.Glob // for the cache key
	// BeforeKey are the skip_cache targets whose artifacts Sources reads. RunAll runs them
	// through WithTargetRunner after the upstreams finish and before hashing the key.
	BeforeKey []types.TargetRef
	// IgnoreDirs are the non-source dir names this project's resolved spells generate
	// (vendor, node_modules, ...); pruned from the source walk so they are never hashed.
	// The field itself is not written into the key; only the resulting file set is, so
	// two ignore sets that yield the same files hash identically.
	IgnoreDirs []string
	EnvAllow   []string // env var names whose values contribute to the key
	// ExecOverrides are per-op ctx.withEnv / ctx.withCwd execution overrides ("env:K=V", "cwd:V"), extracted
	// statically. Unlike EnvAllow, which names env vars whose PROCESS value is read, a
	// derived override's value lives in the magusfile, so it is hashed directly.
	ExecOverrides []string
	// Observations are per-target ctx.observes declarations ("key=value"): facts OUTSIDE
	// the tree that the target's answer depends on and no other key input can see: a
	// vulnerability feed's id, a remote schema's revision. Hashed directly like
	// ExecOverrides, since both halves are written in the magusfile; unlike
	// ExecOverrides they change nothing about how the target runs, so they get their own
	// line class rather than reusing exec:. The value is opaque here: magus compares it
	// and never interprets it.
	Observations []string
	Outputs      []types.Glob // snapshotted into cache and replayed on hit
	// RequiredOutputs is the subset of Outputs that must each match at least one file,
	// rather than the whole set merely matching something. It carries the globs another
	// project's build order depends on (a cross-project output), where producing nothing
	// is a build failure rather than an empty result: the manifest would omit the file
	// and later cache hits would replay a partial output set into a tree this target does
	// not own. Ordinary outputs stay lenient: a glob that legitimately matches nothing
	// is common, and only a total miss is suspicious.
	RequiredOutputs []types.Glob
	// NestedDirs are the workspace-relative dirs of the projects nested under this one.
	// A file inside one belongs to that project, so an output glob stops at its boundary
	// unless the glob itself is rooted inside it (a declared cross-project output).
	// Unhashed: it narrows what a snapshot records and a replay writes, never the key.
	NestedDirs []string

	// OutputsDeclared reports that Outputs came from the TARGET (ctx.writesFiles) rather than
	// being inherited from the project or a bound spell. Only then does producing nothing mean
	// the target broke its promise.
	//
	// Inherited globs routinely match nothing: binding the typescript spell contributes
	// `dist/**` to every target on the project, so a check-only target like a test (which
	// produces no files at all) would otherwise fail its snapshot for a glob it never claimed.
	// That failure hid for a long time because snapshot only runs on a cache MISS, and those
	// targets always replayed.
	OutputsDeclared bool
	// ForeignOutputs are globs another target declares with ctx.writesFiles that this
	// step's inherited Outputs can overlap. They are carved out of what a snapshot records
	// and a hit writes, so a target that only reads a generated tree (a lint over a
	// project whose baseline claims gen/**) never records it as found and never replays
	// that copy over a regeneration. Unhashed, and still in Outputs for the source walk,
	// so no key moves.
	ForeignOutputs []types.Glob

	// Updates, Ops and OwnedOutputs are unhashed: the key already covers what they name, and
	// hashing them would change every existing key. They let checkSourceMutation tell a declared
	// write from an undeclared one (MGS4007). Updates are never snapshotted, so a run records
	// an entry only when every update file ended it with the bytes the key saw.
	Updates []types.Glob // ctx.writesFiles(..., editsExistingSource: true) globs, and a bare op's edits
	Ops     []string     // "spell::op" of each op a bare-op step runs; MGS4007 names its edits
	// SlotOps are the "spell::op" ops whose slot policies this step's claim folds, the
	// ops its body statically reaches. SlotFoldUnread reports a call the walk could not
	// name, so the claim falls to the workspace policy. Both are unhashed: a claim sizes
	// a run, never what it produces.
	SlotOps        []string
	SlotFoldUnread bool
	// ClaimErr is a slot policy that failed or answered an invalid claim (MGS1081)
	// while the step was built. admit fails the step with it. Never hashed.
	ClaimErr error
	// OwnedOutputs spans EVERY target in EVERY project, not the running one, because
	// ctx.needs puts a chained target's writes inside this step's window and a workspace
	// target does the same across projects.
	OwnedOutputs []types.Glob
	// WritePaths are absolute files and dirs a declaration other than
	// ctx.writesFiles claims: a spell's tool cache (GOCACHE), a relinked
	// binary. MGS4011 skips them. Unhashed.
	WritePaths []string

	Deps      []string // upstream project hashes folded into the key
	DependsOn []string // upstream project paths for scheduling (not hashed)
	// RunAfter is the batch steps this one must wait for, derived from declared
	// writer-before-reader footprints (DeriveTargetOrder). Unlike DependsOn it crosses
	// target names and is exact. Scheduling only: never hashed, never folded into Deps,
	// never part of the affected set.
	RunAfter      []types.TargetRef
	WorkspaceRoot string
	Target        string   // mixed into key to distinguish targets on the same sources
	Charms        []string // active charm names (sorted), mixed into key so charm-variant runs differ
	// UnreadCharms are the active charms this step cannot read, so they stay in its label
	// and out of its key: a run with one shares an entry with a run without it.
	UnreadCharms []string
	// ExtraArgs are the args after `--`, forwarded to the target. They change what
	// the target does, so like Charms they MUST key the cache: without them a run
	// with different args replays the previous run's result. Order is significant
	// (`-run X` is not `X -run`), so unlike Charms they are never sorted.
	ExtraArgs []string
	// Spell is the explicit `spell::op` filter of the invocation, empty on a plain
	// target run. It keys the cache because the filter selects WHICH DEFINITION
	// runs: an explicit op bypasses the magusfile export shadowing the same name,
	// so a compile-only go::go-build must not satisfy (or be satisfied by) the
	// go-build target's entry.
	Spell           string
	SpellDefVersion string // built-in spell registry fingerprint; forces miss on a spell change
	// Catalogs fingerprints the catalogs compiled into the running binary, set only for a
	// step whose body asks that binary for its answer (a magus\describe call, a nested
	// magus). Such an answer moves when a catalog does, with no file in the tree to key
	// on, and not when the binary is merely rebuilt. Empty writes no key line.
	Catalogs     string
	ToolVersions []string // "spell:tool:token" strings (run.go builds them); forces miss on toolchain upgrade
	// PlatformIndependent drops the host-platform line from the key, so one entry
	// serves every platform. Resolved from the target's declaration or its spells';
	// false (the default) keys the platform. See types.PlatformSensitivity.
	// IncludeOS and IncludeArch select which host facts key this step. Separate
	// because they move independently; see config.Cache's Include.
	IncludeOS   bool
	IncludeArch bool
	// Stamps are files a tool writes when its work completes, relative to WorkspaceRoot
	// or absolute for one outside the tree (a symbol index). They are not hashed: they
	// change DURING the run, so the key computed before it could never match an entry
	// filed after it. Instead the entry records each stamp's digest as the run left it,
	// and a hit replays only while every stamp still reads the same. A stamped entry
	// describes one local tree, so it is never fetched from or pushed to a remote.
	Stamps []string
	// VerifyOutputs makes a hit replay only while every file Outputs match reads as the
	// entry recorded it, mode included; a moved, missing or extra one is a miss. It is for
	// a target that COMPARES its outputs (a drift gate run without rw), whose hit would
	// otherwise restore fresh outputs over stale committed ones and pass without looking.
	// A tree that still matches replays, so a gate keyed on a costly generator still skips
	// it. Unhashed, and unlike Stamps it leaves the remote tier on: the entry records every
	// output's digest, so any tier's copy can be checked.
	VerifyOutputs bool
	NoCache       bool // when true, always run fn; never replay or snapshot (long-running targets)
	SkipReplay    bool // when true, never replay a hit (always run fn), but still snapshot on success: a forced rebuild that refreshes the entry, unlike NoCache which never snapshots either (magus run --no-cache)
	Slots         int  // RunAll only: concurrency slots held while running (0 or 1 = one slot); clamped to the limiter's capacity. Never hashed.
	// SlotsFloor is the fewest slots the step runs with. The machine
	// budget grants floor to Slots, and the step runs with the grant.
	// 0 means Slots, a fixed width. Never hashed.
	SlotsFloor int
	// MemoryMB is RunAll only: the declared peak memory this step will reach,
	// including every target it composes, carried alongside the slot count Slots
	// derives from the same figure. Slots throttle peers inside THIS process; the
	// figure is what machine-wide admission arbitrates, and a slot count cannot be
	// converted back into it (the conversion divides by a per-process budget). 0 means
	// undeclared: no claim, no refusal. Never hashed.
	MemoryMB int
	// MemoryDeclaredBy is RunAll only: the target whose policy MemoryMB came from,
	// which is not this step when the figure was inherited from a target it composes
	// with ctx.needs. A refusal names it so the reader is sent to the magusfile line
	// to change rather than to the target they typed. Never hashed.
	MemoryDeclaredBy string
	// MemorySizing says whether MemoryMB is the declaration or a figure sized from
	// measured runs, so a refusal names where it came from. Never hashed.
	MemorySizing budget.Sizing
	// MemoryProfile is the curve MemoryMB peaks over, zero when the claim is a peak
	// held flat. Never hashed.
	MemoryProfile budget.Profile
	// Under is "<project>:<target>" of the composer an inline member runs
	// under, "" otherwise. Never hashed.
	Under string
	Label string // display-only project name for logs (root reads as e.g. "magus", not "."); never hashed
	// Revision and Dirty are the VCS state the run's inputs were read at, resolved ONCE
	// per invocation by the caller (a per-target probe would spawn a VCS subprocess per
	// step) and copied onto every step. Display-only provenance for the output
	// descriptor (recordOutput), never hashed, so a run before vs. after a commit still
	// shares a cache entry when the tree content is unchanged.
	// VCSName is the provider the two above came from ("git", "hg", "sl", "jj"). Recorded
	// because a bare hash does not identify its own kind: a git SHA and an hg node id
	// are both 40 hex, and a colocated jj repo can yield either a git commit or a jj
	// commit_id. Comparing two revisions without it is a confident answer to the
	// wrong question.
	VCSName  string
	Revision string
	Dirty    bool
}

// withoutForeignOutputs is s with every ForeignOutputs pattern added to the exclusions
// of each output glob it can overlap: the set a snapshot records and a hit replays.
func (s Step) withoutForeignOutputs() Step {
	if len(s.ForeignOutputs) == 0 {
		return s
	}
	outs := make([]types.Glob, len(s.Outputs))
	for i, g := range s.Outputs {
		g.Except = slices.Clone(g.Except)
		for _, f := range s.ForeignOutputs {
			if types.GlobsOverlap(g.Pattern, f.Pattern) && !slices.Contains(g.Except, f.Pattern) {
				g.Except = append(g.Except, f.Pattern)
			}
		}
		outs[i] = g
	}
	s.Outputs = outs
	return s
}

// Result is the outcome of a Cache.Run call.
type Result struct {
	ProjectPath string
	Hash        string
	Hit         bool
	Duration    time.Duration
	Outputs     []string // absolute paths written or replayed
	Ref         string   // per-execution output reference id (see recordOutput); "" when the output store is absent or persistence failed
	// Saved is the per-hit half of [Stats.SavedMs]: the duration the entry recorded when it
	// was written, which this hit replayed instead of running. Zero on a miss, and zero for
	// an entry written before the manifest carried a duration: the same understatement
	// SavedMs carries, for the same reason.
	Saved time.Duration
	// HintID is the stable id of the advisory line this step printed, "" when it
	// printed none; today only [HintUnchangedFailure]. It rides the result the way Ref
	// does so a consumer counting a hint's uptake never has to match on its wording.
	HintID string
	// Claim is the admission the step ran under. A replay runs nothing, so it carries
	// none, even when a remote hit took a machine claim before it found the entry.
	Claim stepClaim
	// Files is the input file count the step's key hashed.
	Files int
	// MaxRSSBytes and CPUMs are what the processes the step ran cost; see
	// types.WithExecCost. Zero on a replay.
	MaxRSSBytes int64
	CPUMs       int64
	// Permitted is how many findings a deviation ledger let this step pass.
	Permitted int
}

// sizing names where c's memory came from, as a journal result spells it.
func (c stepClaim) sizing() journal.Sizing {
	switch {
	case c.MemoryMB == 0:
		return journal.SizingNone
	case c.Sizing.Measured():
		return journal.SizingMeasured
	default:
		return journal.SizingDeclared
	}
}

// stepClaim is the admission a step was granted before it ran.
type stepClaim struct {
	// Started is when the step held every seat it needed and began.
	Started time.Time
	// Waited is how long it queued for its machine claim and its local slots.
	Waited time.Duration
	Slots  int
	// MemoryMB and Sizing are the machine claim's memory, zero for a step admitted
	// beneath an ancestor's claim, which takes none of its own.
	MemoryMB int
	Sizing   budget.Sizing
}

type runCtx struct {
	step    *Step
	limiter *budget.Limiter
	// auditReplay judges the paths a hit just wrote; see AuditReplay.
	auditReplay func(ctx context.Context, s Step, written []string) error
	// localHit is the step's key when it was admitted as a local hit; see replayLocal.
	localHit string
	// files is the input file count behind the key.
	files int
	// sources is what the key hashed; nil under localHit.
	sources sourceFingerprint
	// onResults all fire after each Run (in registration order); multiple
	// observers (report, telemetry, diagnostic capture) coexist without clobbering.
	onResults []func(*Step, *Result, error)
	// deferMtimeFlush suppresses the per-Run mtime flush so a RunAll batch can
	// flush once after all steps complete instead of once per step.
	deferMtimeFlush bool
	// maxFailures bounds how many steps may fail before RunAll stops starting more.
	// Zero is unlimited: every step that can run, runs, and the batch reports all of
	// them. See RunAll for why that is the default.
	maxFailures int
	// runTarget runs a step's BeforeKey targets; see WithTargetRunner.
	runTarget func(context.Context, types.TargetRef) error
	// claim is the admission RunAll granted this step; see grantedClaim.
	claim stepClaim
}

// fireResults notifies every registered result observer, in registration order.
func (rc *runCtx) fireResults(step *Step, result *Result, err error) {
	for _, fn := range rc.onResults {
		fn(step, result, err)
	}
}

// deferMtimeFlush is an internal RunOption set by RunAll so member Run calls skip
// the per-call mtime flush; RunAll flushes the shared store once after the batch.
func deferMtimeFlush() RunOption {
	return func(rc *runCtx) { rc.deferMtimeFlush = true }
}

// privateDirPerm and privateFilePerm keep the cache to its owner. Its logs and
// outputs hold whatever a build printed, which redaction scrubs only in part.
const (
	privateDirPerm  os.FileMode = 0o700
	privateFilePerm os.FileMode = 0o600
)

// Open returns a Cache rooted at dir (created on demand). It reads no environment:
// every setting arrives as an Option, which the caller resolves from its config. It
// errors on a write configuration that cannot take effect (see buildTiers).
func Open(ctx context.Context, dir string, opts ...Option) (*Cache, error) {
	dir = filepath.Clean(dir)
	if err := os.MkdirAll(dir, privateDirPerm); err != nil {
		return nil, fmt.Errorf("magus/cache: mkdir %q: %w", dir, err)
	}
	c := &Cache{
		dir:        dir,
		inflight:   newInflight(dir),
		localWrite: true,
		log:        newLogger("", slog.LevelInfo),
		logLevel:   slog.LevelInfo,
		outputs:    NewOutputStore(dir),
		// Annotations go to stderr alongside the failure dump they wrap.
		annotator: annotate.Detect(),
		platform:  runtime.GOOS + "/" + runtime.GOARCH,
	}
	for _, o := range opts {
		o(c)
	}
	if c.store == "" {
		c.store = dir
	} else if err := os.MkdirAll(c.store, privateDirPerm); err != nil {
		return nil, fmt.Errorf("magus/cache: mkdir %q: %w", c.store, err)
	}
	// After the options, so its warnings reach the logger the caller chose.
	c.mtimes = newMtimeStore(dir, c.log)
	if c.machineAdmitter != nil {
		c.machine = &machineGate{admit: c.machineAdmitter, log: c.log, required: c.machineRequired, wait: c.machineWait}
	}
	if err := c.initSigning(); err != nil {
		return nil, err
	}
	if err := c.buildTiers(); err != nil {
		return nil, err
	}
	warnIfCoarseMtimeResolution(ctx, dir, c.log)
	return c, nil
}

// remoteUnavailable is a wired remote backend that did not start.
type remoteUnavailable struct {
	name string
	err  error
}

func (u *remoteUnavailable) Error() string {
	return fmt.Sprintf("remote %s unavailable: %v", u.name, u.err)
}

func (u *remoteUnavailable) Unwrap() error { return u.err }

// WithRemoteUnavailable records that the remote backend name was wired but did not
// start, in place of [WithRemoteBackend]. The cache runs local-only and names the reason
// in [Cache.Description]; with [WithRemoteWrite] declared true, Open fails instead,
// wrapping err.
func WithRemoteUnavailable(name string, err error) Option {
	return func(c *Cache) { c.remoteDown = &remoteUnavailable{name: name, err: err} }
}

// buildTiers decides, once, which tiers this cache may write. The remote tier is
// written only when the local tier is, since its entries are exported from the local
// store; unset, it is written when a signed entry could be, so a machine holding only
// the trust set reads the remote tier and never writes it. A declared WithRemoteWrite
// is a requirement: true with no way to honor it is an error, not a quiet no-op.
func (c *Cache) buildTiers() error {
	c.local = &localTier{c: c, write: c.localWrite}
	c.tiers = []tier{c.local}
	declared := c.remoteWrite != nil
	if declared && *c.remoteWrite && !c.localWrite {
		return errors.New("magus/cache: remote writes are on but local writes are off, " +
			"the remote tier is written from the local one, so enable local writes or turn remote writes off")
	}
	if c.backend == nil {
		if !declared || !*c.remoteWrite {
			return nil
		}
		if c.remoteDown != nil {
			return fmt.Errorf("magus/cache: remote writes are required but the backend is down, "+
				"fix it or set cache.remote.write.enabled false to run local-only: %w", c.remoteDown)
		}
		return errors.New("magus/cache: remote writes are required but no remote backend is wired, " +
			"wire one with magus\\cache.remote in the magusfile, or set cache.remote.write.enabled false")
	}
	r := &remoteTier{c: c, backend: c.backend}
	switch {
	case !c.localWrite:
		r.off = "local writes are off"
	case declared && !*c.remoteWrite:
		r.off = "remote writes are off"
	case c.verifier != nil && c.signer == nil:
		if declared {
			return errors.New("magus/cache: remote writes are required but there is no signing key (MAGUS_CACHE_SIGNING_KEY), " +
				"a trust set is declared, so every reader would refuse an unsigned entry")
		}
		r.off = "no signing key"
	default:
		r.write, r.required = true, declared
	}
	c.remote = r
	c.tiers = append(c.tiers, r)
	return nil
}

// annotations returns the CI annotator, falling back to Nop for a Cache
// built as a struct literal rather than through Open. Tests do that, and a
// nil interface would panic on the first Active call.
func (c *Cache) annotations() annotate.Annotator { //nolint:ireturn // annotate.Annotator: annotate.Nop or the provider Detect found
	if c.annotator == nil {
		return annotate.Nop{}
	}
	return c.annotator
}

// initSigning builds the signer and verifier from the raw option inputs, so a
// malformed key fails Open rather than at push/import time.
func (c *Cache) initSigning() error {
	if c.signingSeed != nil {
		s, err := newSigner(c.signingSeed)
		if err != nil {
			return err
		}
		c.signer = s
	}
	if c.trustedKeys != nil {
		v, err := newVerifier(c.trustedKeys)
		if err != nil {
			return err
		}
		c.verifier = v
	}
	// Defense in depth: the cache package is the trust boundary, so it enforces its
	// own invariant rather than relying on a caller to. A remote backend with no
	// verifier imports unsigned artifacts, so refuse it unless explicitly opted in.
	if c.backend != nil && c.verifier == nil && !c.insecureRemote {
		return errors.New("magus/cache: remote backend configured without a trust set, " +
			"pass WithTrustedKeys, or WithInsecureRemote to accept unsigned artifacts")
	}
	return nil
}

// sizeCap converts c.sizeMB to a byte count for eviction.
// Returns 0 (no cap) when sizeMB is zero or negative.
func (c *Cache) sizeCap() int64 {
	if c.sizeMB <= 0 {
		return 0
	}
	return int64(c.sizeMB) * (1 << 20)
}

// Stats returns a snapshot of the per-cache counters.
func (c *Cache) Stats() Stats {
	return Stats{
		Hit:       int(c.hits.Load()),
		Miss:      int(c.misses.Load()),
		Error:     int(c.errs.Load()),
		Permitted: int(c.permitted.Load()),
		SavedMs:   c.savedMs.Load(),
		Files:     int(c.files.Load()),
		Slots:     int(c.slots.Load()),
	}
}

// Dir returns the cache's root directory. Subsystems that write sibling artifacts
// next to the cache (the symbol index a `scip` op produces) resolve their paths under
// it, so those artifacts stay out of the working tree.
func (c *Cache) Dir() string { return c.dir }

// MachineArbitrated reports whether a machine admitter (WithMachineAdmission) decides
// each step's claim. False on a nil Cache.
func (c *Cache) MachineArbitrated() bool { return c != nil && c.machine != nil }

// RunningTargets names what this process has in flight right now, as "project:target".
//
// The stall report is the caller that needs it: a wedged invocation's last transition
// says which step was executing, and this says what else was still admitted alongside it,
// which is the difference between "one target is slow" and "everything is parked".
//
// A nil receiver reports nothing, so the watchdog on an Inspect workspace needs no guard
// of its own.
func (c *Cache) RunningTargets() []string {
	if c == nil {
		return nil
	}
	running := c.inflight.Running()
	out := make([]string, 0, len(running))
	for _, t := range running {
		out = append(out, fmt.Sprintf("%s:%s", t.Project, t.Target))
	}
	return out
}

// IsCached reports whether step s would replay from cache rather than run: its inputs hash
// to a manifest already present locally. It is Run's hash-and-lookup without the
// execution or the remote fetch: a read-only "is this up to date?" probe (e.g. status
// reporting whether a project's symbol index reflects current sources). A missing
// manifest is "not fresh", not an error; only a hashing failure returns one.
func (c *Cache) IsCached(ctx context.Context, s Step) (bool, error) {
	_, _, hit, err := c.probeLocal(ctx, &s)
	return hit, err
}

// probeLocal hashes s and reports whether the local store holds its key.
// The int is the input file count.
func (c *Cache) probeLocal(ctx context.Context, s *Step) (string, int, bool, error) {
	hash, files, err := c.hashStepFiles(ctx, s)
	if err != nil {
		return "", 0, false, err
	}
	manifest, mErr := c.readManifest(s.ProjectPath, hash)
	return hash, files, mErr == nil && !c.treeMoved(ctx, s, manifest), nil
}

// errLocalEntryGone is what Run returns under replayLocal when the entry the probe found
// is no longer replayable: evicted, or its blobs missing. Run returns it before any other
// tier or fn, so nothing executes unclaimed.
//
// The caller then gives its slot back, takes the machine claim, and admits the step again
// as a miss. Claiming there, under the slot, would invert the seat order claimMachine
// explains; refusing would fail a step on an eviction race nobody can act on.
var errLocalEntryGone = errors.New("magus/cache: the probed local entry is gone")

// replayLocal tells Run the step's key and that the local tier held it at admission, so
// Run neither hashes again nor falls through to another tier or to fn: the caller took no
// machine claim on the strength of that hit.
func replayLocal(hash string, files int) RunOption {
	return func(rc *runCtx) { rc.localHit, rc.files = hash, files }
}

// localHitKey returns s's key when its entry is in the local store and a machine claim
// would otherwise be taken for it, else "". A hit replays without spending the machine
// budget, so a fully cached run is never refused for memory it would not use.
//
// No claim is at stake when there is no admitter or an ancestor's claim already covers
// this step, and a NoCache or SkipReplay step never replays, so none of those hash here.
// A hashing error answers "" and leaves Run to hash again and report it.
func (c *Cache) localHitKey(ctx context.Context, s *Step) (string, int) {
	if c.machine == nil || budget.MachineClaimHeld(ctx) || s.NoCache || s.SkipReplay {
		return "", 0
	}
	hashCtx, endHash := tracerFromContext(ctx).StartSpan(ctx, "magus.cache.hash")
	hash, files, hit, err := c.probeLocal(hashCtx, s)
	endHash(err)
	if err != nil || !hit {
		return "", 0
	}
	return hash, files
}

// Run executes fn under the cache. On a hash match it replays recorded outputs;
// otherwise fn runs and its outputs are snapshotted. Per-hash locking prevents
// manifest races when multiple RunAll goroutines share the same key.
func (c *Cache) Run(ctx context.Context, s Step, fn func(context.Context) error, opts ...RunOption) (Result, error) {
	// One recorder per step, so remote-cache waiting is attributed to the target that
	// waited rather than smeared across the run. Installed here because Run is the only
	// place a step's context is established, and both the hit and miss paths report from
	// it below.
	netRec := &httpx.Recorder{}
	ctx = httpx.WithRecorder(ctx, netRec)

	rc := &runCtx{step: &s}
	for _, o := range opts {
		o(rc)
	}

	start := time.Now()
	result := Result{ProjectPath: s.ProjectPath}
	tracer := tracerFromContext(ctx)

	hash := rc.localHit
	if hash == "" {
		hashCtx, endHash := tracer.StartSpan(ctx, "magus.cache.hash")
		var err error
		hash, rc.files, rc.sources, err = c.hashStepSources(hashCtx, rc.step)
		endHash(err)
		if err != nil {
			return result, fmt.Errorf("magus/cache: hash %q: %w", s.ProjectPath, err)
		}
	}
	result.Hash = hash
	result.Files = rc.files

	// The inputs that produced the cache key, summarized: the starting point for
	// "why did this rebuild?". Counts (not per-file hashes) keep it cheap and off
	// the pinned hashStep hot path; -vv surfaces it for every step. Diagnostics go
	// to the default logger (stderr), not c.log (stdout cache-result events).
	if slog.Default().Enabled(ctx, slog.LevelDebug) {
		slog.LogAttrs(ctx, slog.LevelDebug, "cache.key",
			slog.String("project", s.ProjectPath),
			slog.String("target", s.Target),
			slog.String("hash", shortHash(hash)),
			slog.Int("sources", len(s.Sources)),
			slog.Int("deps", len(s.Deps)),
			slog.Any("tool_versions", s.ToolVersions),
			slog.Any("charms", s.Charms),
			slog.Int("env_allow", len(s.EnvAllow)),
			// Values, not a count, like tool_versions and unlike env_allow: an
			// observation is a literal in a committed magusfile, and WHICH fact moved
			// is the entire answer to "why did this rebuild".
			slog.Any("observations", s.Observations),
			slog.Bool("no_cache", s.NoCache),
			slog.Bool("skip_replay", s.SkipReplay),
		)
	}

	// hashStep records freshly computed file hashes in the mtime memo; persist
	// them. RunAll defers this to one flush after the whole batch (deferMtimeFlush)
	// so a cold N-step build doesn't rewrite shared shards N times.
	if !rc.deferMtimeFlush {
		c.mtimes.flush(ctx)
	}

	// exportMu.RLock ensures Export/Import cannot race with an active Run. Nesting is
	// safe because Export never queues as a writer; see lockForExport.
	c.exportMu.RLock()
	defer c.exportMu.RUnlock()

	// Named, so a wait here says which step holds the key and so the slot watch can see
	// that this step's seat is parked rather than working: this lock is one of the two
	// ways a step blocks while holding its slots.
	unlock, err := hashLocks.acquireNamed(ctx, hash, fmt.Sprintf("%s %s", displayProject(s.ProjectPath), s.Target), func(holder string) func() {
		return budget.MarkWaiting(ctx, fmt.Sprintf("the cache lock for %s, held by %s", shortHash(hash), displayLockParty(holder)))
	})
	if err != nil {
		return result, err
	}
	defer unlock()

	// NoCache targets (e.g. a long-running fs.watch loop) never consult the cache:
	// skip the replay path so they always run, and the snapshot below is skipped
	// too, so a re-run re-executes instead of replaying a stale success. SkipReplay
	// (magus run --no-cache) skips only this read path; the snapshot below still
	// runs on success, so the forced rebuild refreshes the entry instead of leaving
	// it stale for the next ordinary run.
	if !s.NoCache && !s.SkipReplay {
		// Each tier in order, local first. A replay that fails (a missing blob, a partial
		// restore) moves on to the next tier once rather than straight to a rebuild.
		tiers := c.tiers
		if rc.localHit != "" {
			tiers = tiers[:1]
		}
		for i, t := range tiers {
			e, err := t.lookup(ctx, &s, hash)
			if err != nil {
				if !errors.Is(err, errTierMiss) && t == tier(c.local) {
					c.log.WarnContext(ctx, "cache.warn", slog.String("msg",
						fmt.Sprintf("local entry %s (%s): %v", s.ProjectPath, shortHash(hash), err)))
				}
				continue
			}
			if r, ok := c.replayHit(ctx, rc, s, hash, e, start, netRec); ok {
				e.done()
				c.backfill(ctx, s, hash, i)
				if rc.auditReplay != nil {
					if err := rc.auditReplay(ctx, s, r.Outputs); err != nil {
						return r, err
					}
				}
				return r, nil
			}
			e.done()
		}
		if rc.localHit != "" {
			return result, errLocalEntryGone
		}
	}

	if err := ctx.Err(); err != nil {
		return result, err
	}

	result.HintID = c.emitUnchangedFailureHint(ctx, hash)
	result.Claim = rc.claim
	c.files.Add(int64(rc.files))
	for w := int64(rc.claim.Slots); ; {
		cur := c.slots.Load()
		if w <= cur || c.slots.CompareAndSwap(cur, w) {
			break
		}
	}
	return c.runMiss(ctx, rc, s, hash, fn, start, netRec, result)
}

// replayHit replays e into the workspace and reports the hit, or reports why it could
// not and returns false so Run tries the next tier. A remote entry counts as a remote
// hit only here, once its outputs are restored.
func (c *Cache) replayHit(ctx context.Context, rc *runCtx, s Step, hash string, e *entry, start time.Time, netRec *httpx.Recorder) (Result, bool) {
	result := Result{ProjectPath: s.ProjectPath, Hash: hash, Files: rc.files}
	replayCtx, endReplay := tracerFromContext(ctx).StartSpan(ctx, "magus.cache.replay")
	var paths []string
	owned, err := ownedOutputs(e.manifest, s.withoutForeignOutputs())
	if err == nil {
		paths, err = c.replayBlobs(replayCtx, owned, s.WorkspaceRoot, e.root)
	}
	endReplay(err)
	result.Duration = time.Since(start)
	if err != nil {
		if e.remote != "" {
			remoteStatsFromContext(ctx).failed(e.bytes)
		}
		c.log.WarnContext(ctx, "cache.warn", slog.String("msg",
			fmt.Sprintf("replay from %s failed for %s (%s): %v", cmp.Or(e.remote, "the local tier"), s.ProjectPath, shortHash(hash), err)))
		return result, false
	}
	if e.remote != "" {
		remoteStatsFromContext(ctx).hit(e.bytes)
	}
	// A hit in the local store is a use, whether it was already there or just promoted,
	// so it is the last thing eviction reaches.
	if e.root == c.store && c.local.writes() {
		c.markUsed(s.ProjectPath, hash)
	}
	if e.promoted {
		c.evictOldest(ctx, c.sizeCap())
	}
	result.Hit = true
	result.Outputs = paths
	// A hit never invokes the target, so re-capture the value the entry recorded.
	// Without this a target returning a value prints it on the first run and nothing
	// on the second.
	types.RecordReturn(ctx, s.ProjectPath, s.Target, e.manifest.Return)
	c.hits.Add(1)
	c.files.Add(int64(rc.files))
	// The work this hit avoided, as measured when the entry was written. Entries from
	// before the field existed carry zero and add nothing, so the total understates.
	c.savedMs.Add(e.manifest.DurationMs)
	result.Saved = time.Duration(e.manifest.DurationMs) * time.Millisecond
	logData, _ := os.ReadFile(logPathIn(e.root, s.ProjectPath, hash))
	// Quiet mode suppresses log replay; passing projects stay silent. Stderr, not
	// stdout, matching captureRun's miss path: stdout is reserved for structured
	// output (-o json|yaml|jsonl|template), so a replayed log on stdout corrupted it.
	if c.logLevel < slog.LevelError && !c.recordsOnly && len(logData) > 0 {
		_, _ = os.Stderr.Write(c.shownLog(ctx, s.ProjectPath, reproTarget(s), logData, e.manifest.LogRecords))
	}
	c.reportReplayedCheckout(ctx, s, e.manifest.Checkout, logData)
	// A new attempt, never an earlier one: an earlier attempt carries another run's
	// timestamp and lease, so a job's evidence would point at a run that is not its own.
	ref := c.recordOutput(ctx, s, hash, "", logData, result, nil, true)
	attrs := append(netAttrs(netRec),
		slog.String("project", s.ProjectPath),
		slog.String("label", s.Label),
		slog.String("target", reproTarget(s)),
		slog.Int64("duration", int64(result.Duration)),
		slog.String("hash", shortHash(hash)),
		slog.String("ref", ref),
	)
	if e.remote != "" {
		attrs = append(attrs, slog.String("remote", e.remote), slog.Int64("bytes", e.bytes))
	}
	c.log.InfoContext(ctx, "cache.hit", attrs...)
	result.Ref = ref
	rc.fireResults(rc.step, &result, nil)
	return result, true
}

// reportReplayedCheckout reports MGS8005 when a hit replayed a log another checkout
// recorded: a notice naming that checkout, or an error when the log names paths
// outside this one. The log itself replays unchanged.
func (c *Cache) reportReplayedCheckout(ctx context.Context, s Step, producer string, log []byte) {
	if producer == "" || s.WorkspaceRoot == "" || producer == s.WorkspaceRoot {
		return
	}
	under, outside := replayedPaths(log, producer, s.WorkspaceRoot)
	level := slog.LevelInfo
	msg := fmt.Sprintf("%s:%s replayed a log recorded in another checkout, %s; it names %d path(s) under that checkout (see %s)",
		s.ProjectPath, s.Target, producer, under, types.CodeURL(types.OutputReplayedFromAnotherCheckout))
	if outside > 0 {
		level = slog.LevelError
		msg = fmt.Sprintf("%s:%s replayed a log recorded in another checkout, %s; it names %d path(s) outside this checkout, %s, so those lines describe that checkout's files, not these; `magus run --no-cache` records this checkout's own (see %s)",
			s.ProjectPath, s.Target, producer, outside, s.WorkspaceRoot, types.CodeURL(types.OutputReplayedFromAnotherCheckout))
	}
	c.log.LogAttrs(ctx, level, msg, attr.Notice(string(types.OutputReplayedFromAnotherCheckout)))
}

// replayedPaths counts the paths under producer that log names, and how many of those
// lie outside here. A checkout nested in the producer (a linked worktree under the
// primary) has its own paths under the producer's root too, so those are subtracted.
func replayedPaths(log []byte, producer, here string) (under, outside int) {
	sep := string(filepath.Separator)
	under = bytes.Count(log, []byte(producer+sep))
	switch {
	case strings.HasPrefix(producer+sep, here+sep):
		return under, 0
	case strings.HasPrefix(here+sep, producer+sep):
		return under, under - bytes.Count(log, []byte(here+sep))
	}
	return under, under
}

// backfill hands an entry hit in tier i to every later tier that may be written, so a
// remote tier that lacks it gets it without this run waiting.
func (c *Cache) backfill(ctx context.Context, s Step, hash string, i int) {
	for _, t := range c.tiers[i+1:] {
		if b, ok := t.(backfiller); ok && t.writes() {
			b.backfill(ctx, s, hash)
		}
	}
}

// runMiss executes fn, then stores the entry in every tier this run may write.
func (c *Cache) runMiss(ctx context.Context, rc *runCtx, s Step, hash string, fn func(context.Context) error, start time.Time, netRec *httpx.Recorder, result Result) (Result, error) {
	tracer := tracerFromContext(ctx)
	preSources := rc.sources
	var preErr error
	if preSources == nil {
		preErr = errors.New("no fingerprint was taken with the key")
	}
	win := c.writers.open(rc.step, enclosingWriteWindow(ctx))
	defer c.writers.release(win)
	preTree, treeErr := stampProjectTree(rc.step)
	if treeErr != nil {
		c.log.DebugContext(ctx, "cache.debug", slog.String("msg",
			fmt.Sprintf("undeclared write check skipped for %s: %v", s.ProjectPath, treeErr)))
		preTree = nil
	}

	lp := c.logPath(s.ProjectPath, hash)
	ctx = recorder.WithPermits(types.WithExecCost(ctx))
	watchOverrun(ctx)
	// NewContext lets spell bindings (magus.bust_cache) reach the active cache.
	rawOutput, logged, runErr := c.captureRun(context.WithValue(NewContext(ctx, c), writeWindowKey{}, win), lp, s.ProjectPath, reproTarget(s), fn)
	c.writers.finish(win)
	result.MaxRSSBytes, result.CPUMs = types.PeakRSS(ctx), types.CPUMs(ctx)
	result.Permitted = recorder.Permits(ctx)

	// fail is every way this step can end badly after fn was invoked: the run itself, a
	// source the run mutated, a snapshot that would not write. All three record the same
	// facts in the same order, and they used to do it as three copies, so a fourth failure
	// mode would have been a fourth copy and a chance to omit one line of it.
	//
	// The captured output is persisted verbatim under a ref, so the exact failing output
	// stays retrievable with `magus query output <ref>`.
	fail := func(err error) (Result, error) {
		result.Duration = time.Since(start)
		c.errs.Add(1)
		ref := c.recordOutput(ctx, s, hash, "", rawOutput, result, err, false)
		result.Ref = ref
		c.log.ErrorContext(ctx,
			"cache.error",
			withWhy(err,
				slog.String("project", s.ProjectPath),
				slog.String("label", s.Label),
				slog.String("target", reproTarget(s)),
				slog.Int64("duration", int64(result.Duration)),
				// The concise cause: this record already carries project and target as their
				// own attrs, and the pretty handler prints both in the heading directly above
				// the cause line.
				slog.String("error", types.CauseText(err)),
				slog.String("ref", ref),
				// The captured log's path on disk, carried so the pretty handler can make the
				// ref a real hyperlink without resolving anything: a file:// link needs no
				// server running, so it cannot be dead.
				slog.String("log", lp),
			)...,
		)
		rc.fireResults(rc.step, &result, err)
		return result, ReportedError{Err: err}
	}

	if runErr != nil {
		return fail(runErr)
	}

	// fn may "win the race" and return success even after ctx was cancelled. Do
	// not snapshot/push such a run: its outputs may be incomplete, and publishing
	// them would poison the shared remote under a valid key. Surface the
	// cancellation instead so the entry is neither replayed nor exported.
	if err := ctx.Err(); err != nil {
		result.Duration = time.Since(start)
		result.Ref = c.recordOutput(ctx, s, hash, "", rawOutput, result, err, false)
		rc.fireResults(rc.step, &result, err)
		return result, err
	}

	// Before the snapshot, never after: an entry whose key no longer describes its
	// inputs must not reach the local store or the shared remote.
	postSources, postErr := c.fingerprintSources(ctx, rc.step)
	if mutErr := checkSourceMutation(rc.step, preSources, postSources); mutErr != nil {
		return fail(mutErr)
	}
	if err := c.checkUndeclaredWrites(ctx, rc.step, win, preTree, preSources); err != nil {
		return fail(err)
	}

	// The write phase of the read-execute-validate cycle this already performs: hashStep
	// read, fn executed, and this is the validation it was missing. An input that moved
	// after it was hashed means the key names a tree that no longer exists, so the entry
	// is skipped rather than filed. The run keeps its result and stays green.
	//
	// Without it a concurrent peer rewriting a generated file inside this window produced
	// an entry mapping the OLD key to output built from the NEW bytes, and the remote tier
	// handed that to every other machine. A failing stat was the lucky outcome; this is
	// the one that was silent.
	//
	// A permit is never stored: a replay would say cached, and the verdict
	// depends on a base the key does not hold.
	storable := c.local.writes() && !s.NoCache && result.Permitted == 0
	if storable {
		switch {
		case preErr != nil || postErr != nil:
			storable = false
			c.log.WarnContext(ctx, "cache.warn", slog.String("msg", fmt.Sprintf(
				"not recording %s:%s under %s: the inputs could not be re-checked after the run: %v",
				s.ProjectPath, s.Target, shortHash(hash), cmp.Or(preErr, postErr))))
		default:
			if moved, fresh := keyStillDescribesInputs(preSources, postSources); !fresh {
				storable = false
				c.reportUnrecorded(ctx, *rc.step, hash, moved)
			}
		}
	}

	var snap *Manifest
	if storable {
		_, endSnap := tracer.StartSpan(ctx, "magus.cache.snapshot")
		m, outs, err := c.snapshot(ctx, s.withoutForeignOutputs(), hash, time.Since(start))
		endSnap(err)
		if err != nil {
			// Reported like the sibling runErr path: fn already succeeded, so without
			// this the journal and any observer never see the step finish: it just
			// vanishes mid-run instead of failing loudly.
			return fail(fmt.Errorf("magus/cache: snapshot %q: %w", s.ProjectPath, err))
		}
		m.Checkout = s.WorkspaceRoot
		m.LogRecords = logged
		snap, result.Outputs = m, outs
	}

	result.Duration = time.Since(start)
	if result.Permitted > 0 {
		c.permitted.Add(1)
	} else {
		c.misses.Add(1)
	}
	ref := c.recordOutput(ctx, s, hash, c.settledKey(ctx, rc.step, preSources, postSources), rawOutput, result, nil, false)
	result.Ref = ref

	// Stored AFTER recordOutput, never before: the remote entry ships this run's output
	// descriptor and key inputs, and recordOutput is what writes them, so a consumer
	// resolves the producer's ref. Each tier in order, and a tier that may not be
	// written stops the walk: the remote tier is never written without the local one.
	if snap != nil {
		for _, t := range c.tiers {
			if !t.writes() {
				break
			}
			if err := t.store(ctx, &s, snap); err != nil {
				c.misses.Add(-1)
				return fail(err)
			}
		}
		c.evictOldest(ctx, c.sizeCap())
	}
	c.log.InfoContext(ctx,
		"cache.miss",
		append(netAttrs(netRec),
			slog.String("project", s.ProjectPath),
			slog.String("label", s.Label),
			slog.String("target", reproTarget(s)),
			slog.Int64("duration", int64(result.Duration)),
			slog.String("ref", ref),
		)...,
	)
	rc.fireResults(rc.step, &result, nil)
	return result, nil
}

// HintUnchangedFailure is the stable id of the line a step prints when its inputs are
// unchanged since a recorded failure. Carried on [Result.HintID] so a consumer counts the
// hint's uptake by id rather than by matching its wording, which is free to change.
const HintUnchangedFailure = "unchanged-failure"

// maxHintErrChars bounds the recorded failure message inside a hint that promises to be
// one line. The full message is behind the ref the line names.
const maxHintErrChars = 120

// emitUnchangedFailureHint names the recorded failure this step's cache key already
// holds, and returns [HintUnchangedFailure] when it said so. Nothing is replayed: a
// failure is deliberately not a cacheable result (docs/concepts/cache/output-refs.md),
// so the step runs either way and the line is context, never a verdict. It prints
// BEFORE the run, so it says the step runs again: under -s a passing re-run prints
// nothing else, and a bare "which failed" before exit 0 reads as a failure replayed as a
// pass. Empty when the key has no stored execution, when the newest one passed, when
// hints are off, when the recorded failure only restates a dependency's, or when this
// key was already hinted.
//
// The line names the failed ATTEMPT, not the step ref: the step ref resolves to the
// key's newest attempt, so once the re-run passes it shows that pass instead.
//
// Once per key rather than per target, because the fact reported is about the KEY: a
// re-run whose inputs moved hashes differently and deserves silence. The attempt id
// differs per failure, so interactive.Hint's whole-message dedupe cannot do this.
func (c *Cache) emitUnchangedFailureHint(ctx context.Context, hash string) string {
	// A record-only run carries the same pointer as run.target.result's next breadcrumbs.
	if c.outputs == nil || !interactive.HintsEnabled() || c.recordsOnly {
		return ""
	}
	d, err := c.outputs.newestDescriptor(hash)
	if err != nil || !d.Failed || d.Attempt == "" {
		return ""
	}
	// A failure that only restates a dependency's is that dependency's to report: its
	// own key carries the same hint, and a cascade would print one line per composite.
	if _, restated := causeSignature(d.ErrMsg, nil); restated {
		return ""
	}
	if _, dup := c.failureHinted.LoadOrStore(hash, struct{}{}); dup {
		return ""
	}
	msg, _, _ := strings.Cut(d.ErrMsg, "\n")
	if len(msg) > maxHintErrChars {
		msg = msg[:maxHintErrChars] + "..."
	}
	read := hint.QueryOutput.With(d.Attempt)
	if len(d.FailedNeeds) > 0 {
		read = failedNeedReads(d.Attempt, d.FailedNeeds)
	}
	interactive.Hint(ctx, fmt.Sprintf("inputs unchanged since %s, which failed: %s; running it again, read that failure with %s",
		d.Attempt, msg, read))
	return HintUnchangedFailure
}

// failedNeedReads names the command that reads each failed member. A member with
// no ref ran inline, so its failure is read in attempt, the composer's own output.
func failedNeedReads(attempt string, needs []types.FailedNeed) string {
	var reads, inline []string
	for _, n := range needs {
		if n.Ref == "" {
			inline = append(inline, n.Target)
			continue
		}
		reads = append(reads, fmt.Sprintf("%s (%s", hint.QueryOutput.With(n.Ref), n.Target))
	}
	if len(inline) > 0 {
		reads = append(reads, fmt.Sprintf("%s (%s, run inline with no output of its own", hint.QueryOutput.With(attempt), strings.Join(inline, ", ")))
	}
	if len(needs) == 1 {
		return reads[0] + ", the ctx.needs member that failed)"
	}
	return strings.Join(reads, "), ") + "), the ctx.needs members that failed"
}

// actingLease is the job lease a run recorded here acts under, resolved as the sandbox
// resolves it: the checkout's binding outranks the claim, which a worker can rewrite from
// its own shell.
func (c *Cache) actingLease(ctx context.Context) string {
	// No user state dir means no checkout record, so the claim answers, as the sandbox's does.
	stateBase, _ := xdg.StateDir()
	lease, _ := jobs.RunLease(ctx, jobs.Location{CacheDir: c.dir, StateBase: stateBase})
	return lease
}

// settledKey is the key s's inputs hash to after a passing run that moved only its
// declared updates. A job judges the run at that tree. Any other moved or new input
// answers "". It hashes as ComputeTargetKey does.
func (c *Cache) settledKey(ctx context.Context, s *Step, pre, post sourceFingerprint) string {
	if pre == nil || post == nil {
		return ""
	}
	if _, fresh := keyStillDescribesInputs(pre, post); fresh {
		return ""
	}
	// Both directions: one catches a source that changed or vanished, the other one that appeared.
	if len(mutatedSources(pre, post, s.Updates, nil)) > 0 || len(mutatedSources(post, pre, s.Updates, nil)) > 0 {
		return ""
	}
	key, _, now, err := c.hashStepSources(ctx, s)
	if err != nil {
		c.log.DebugContext(ctx, "cache.debug", slog.String("msg",
			fmt.Sprintf("no settled key for %s:%s: %v", s.ProjectPath, s.Target, err)))
		return ""
	}
	if !maps.Equal(post, now) {
		return ""
	}
	return key
}

// recordOutput persists a step's captured output events under a per-execution
// reference id and returns that ref for the result log event. It builds the target's
// `result` record (status/duration/error), persists the output events plus that
// result to the ref's JSONL file, and emits the result to the capture logger (for the
// invocation log / live stream). Persistence is best-effort: a store error logs a
// warning and yields an empty ref, so the run's own outcome never hinges on it. runErr
// nil means the step passed; non-nil means it failed. cacheHit is a separate axis and
// must come from the caller: by this point a hit and a fresh pass look identical.
func (c *Cache) recordOutput(ctx context.Context, s Step, hash, settled string, output []byte, r Result, runErr error, cacheHit bool) string {
	nowMs := time.Now().UnixMilli()
	dur := r.Duration
	inv := recorder.InvocationIDFromContext(ctx)
	target := reproTarget(s)

	// The descriptor: identity + outcome of this execution, stored beside the verbatim output
	// blob. The invocation id traces the output back to the run that produced it (`magus query
	// output <ref> -o json` and the viewer show this).
	d := OutputDescriptor{
		Project:     s.ProjectPath,
		Target:      target,
		Inv:         inv,
		Failed:      runErr != nil,
		TimestampMs: nowMs,
		DurationMs:  dur.Milliseconds(),
		Revision:    s.Revision,
		Dirty:       s.Dirty,
		Spell:       s.Spell,
		ExtraArgs:   s.ExtraArgs,
		VCSName:     s.VCSName,
		Platform:    c.platform,
		Lease:       c.actingLease(ctx),
		Cached:      cacheHit,
		SettledKey:  settled,
	}
	if runErr != nil {
		d.ErrMsg = runErr.Error()
		d.FailedNeeds = needFailures(runErr)
	}

	var ref string
	if c.outputs != nil {
		stored, err := c.outputs.Persist(ctx, hash, output, d)
		if err != nil {
			c.log.WarnContext(ctx, "cache.warn", slog.String("msg",
				fmt.Sprintf("persist output for %s (%s): %v", s.ProjectPath, shortHash(hash), err)))
		} else {
			ref = stored.Ref
		}
		// Persist the key's pre-hash lines beside the attempts: the explanation
		// `--identity` and `describe target --cache --against` diff. Recomputed (cheap:
		// source hashing is mtime-cached) rather than threaded from Run, and only
		// written when the recomputed key still equals the one being recorded, so a
		// source edited mid-run can never store lines that misdescribe the key.
		var lines []string
		h2, lerr := c.hashStepInputs(ctx, &s, &lines)
		if err == nil {
			stored.Key = hash
			c.queueCoverage(stored, lines, lerr == nil && h2 == hash)
		}
		switch {
		case lerr != nil:
			c.log.DebugContext(ctx, "cache.debug", slog.String("msg",
				fmt.Sprintf("key inputs for %s (%s): %v", s.ProjectPath, shortHash(hash), lerr)))
		case h2 != hash:
			// A source changed while the target ran, so these lines describe a
			// DIFFERENT key. Storing them would make a later --against blame the wrong
			// input; say so instead of dropping it silently.
			c.log.DebugContext(ctx, "cache.debug", slog.String("msg",
				fmt.Sprintf("key inputs for %s skipped: inputs changed during the run (%s -> %s)",
					s.ProjectPath, shortHash(hash), shortHash(h2))))
		default:
			if perr := c.outputs.PersistKeyInputs(ctx, hash, lines); perr != nil {
				c.log.DebugContext(ctx, "cache.debug", slog.String("msg",
					fmt.Sprintf("persist key inputs for %s (%s): %v", s.ProjectPath, shortHash(hash), perr)))
			}
		}
	}

	// Stream the result event to the capture logger (invocation log / live viewer), carrying
	// the freshly minted ref. Per-line output events already reached the journal during capture.
	result := journal.Run{
		Project: s.ProjectPath, Target: target,
		Level: "info", Status: journal.StatusPass, Duration: dur, Ref: ref,
		CacheKey: hash,
		Started:  r.Claim.Started,
		Slots:    r.Claim.Slots, MemoryMB: r.Claim.MemoryMB, Sizing: r.Claim.sizing(),
		Waited: r.Claim.Waited, MaxRSSBytes: r.MaxRSSBytes, CPU: time.Duration(r.CPUMs) * time.Millisecond,
	}
	if cacheHit {
		result.Status = journal.StatusCached
	}
	if r.Permitted > 0 {
		result.Status = journal.StatusPermitted
	}
	if runErr != nil {
		result.Status = journal.StatusFail
		result.Level = "error"
		result.Error = runErr.Error()
		// A gate reads the code to tell a host that could not run the target
		// from a target that failed.
		var coded *types.DiagnosticError
		if errors.As(runErr, &coded) && types.CapabilityAbsent(coded.Code) {
			result.DiagnosticCode = string(coded.Code)
		}
	}
	recorder.Emit(ctx, result)
	return ref
}

// reproTarget renders the step's target with its active charms the way the CLI
// spells it ("name" or "name:charm1,charm2"), so the pretty reporter can print a
// copy-pasteable `magus run <target> <project>` for the just-run project.
func reproTarget(s Step) string {
	if len(s.Charms) == 0 {
		return s.Target
	}
	return fmt.Sprintf("%s:%s", s.Target, strings.Join(s.Charms, ","))
}

// claimMachine takes the machine-wide half of a step's admission: the concurrency slot
// and the declared memory arbitrated across every magus on the host. It returns ctx
// marked as holding the claim, plus the release that hands it back. A process group
// spawn.Exec starts under that ctx rides the claim and ends with it.
//
// Only a step that will execute takes it. A step whose entry is in the local store
// ([Cache.localHitKey]) replays under its local slot alone: replay spends none of the
// memory the claim reserves, and claiming it anyway let two fully cached runs of a large
// target refuse each other with MGS3009 though neither would run anything. A remote hit
// still claims, since the remote tier is only consulted after the claim.
//
// It is the FIRST seat a step takes, ahead of the run-isolation lease and the local
// limiter slot, because it is the only one whose wait is other processes' to end. Held
// the other way round, a step queued for the machine occupies the gate while it waits,
// so an exclusive peer waiting for that gate waits on strangers this process cannot
// hurry. Taking it first instead means a step holds machine-wide memory while it waits
// for a local lock or slot, a wait that ends on its own: the gate's holders took their
// claims first and can run to completion. The claim goes back LAST, after the slot and
// the lease.
//
// A step beneath a claim holder rides it: the holder waits on the step, so a second claim
// queued behind it never seats (2026-09-08: `magus affected ci` sat 27 minutes at 13s of
// CPU). A holder waiting on ctx.needs lends its claim instead ([LendMachineClaim]), and
// its members claim their own. The retake is fallible, since a stranger can refuse it
// after they ran, but a held wait hung on a need shared by siblings filling every slot.
func (c *Cache) claimMachine(ctx context.Context, s Step, slots int) (context.Context, func(), error) {
	if budget.MachineClaimHeld(ctx) {
		return withMachineHold(ctx, nil), func() {}, nil
	}
	h := &machineHold{gate: c.machine, claim: budget.Claim{
		Project: s.ProjectPath, Target: s.Target, DeclaredBy: s.MemoryDeclaredBy,
		MemoryMB: s.MemoryMB, Profile: s.MemoryProfile, Sizing: s.MemorySizing, Slots: slots,
		SlotsFloor: min(max(s.SlotsFloor, 0), slots),
		PID:        os.Getpid(), Dir: workingDir(),
		Invocation: selfInvocation(ctx), Ancestors: ancestorInvocations(ctx),
		Under: s.Under,
	}}
	if c.machine != nil {
		h.claim.Weight = jobWeight(ctx, c.dir)
	}
	seat, err := c.machine.claim(ctx, h.claim)
	if err != nil {
		return ctx, nil, err
	}
	h.id, h.release, h.slots = seat.id, seat.release, seat.slots
	ctx = withMachineHold(ctx, h)
	if seat.id != "" {
		ctx = withStepGroups(ctx, c.machine.admit, h.current)
		ctx = withOverrunWatch(ctx, c.machine.admit, h.current, s.MemoryProfile)
	}
	return budget.WithMachineClaim(ctx, true), h.close, nil
}

// reportRefusal puts a step that was refused before it started on the record a failed
// step is put on: counted, logged as cache.error, and handed to the result observers.
// Run's fail does that for a step that ran; a refusal never reaches Run, and the CLI
// prints no error of its own for an ExitError, so this is the only place it is said.
func (c *Cache) reportRefusal(ctx context.Context, rc *runCtx, s *Step, err error) {
	c.errs.Add(1)
	c.log.ErrorContext(ctx,
		"cache.error",
		withWhy(err,
			slog.String("project", s.ProjectPath),
			slog.String("label", s.Label),
			slog.String("target", reproTarget(*s)),
			slog.String("error", types.CauseText(err)),
			slog.Bool("refused", true),
		)...,
	)
	rc.fireResults(s, &Result{ProjectPath: s.ProjectPath}, err)
	emitRefusal(ctx, s, err)
}

// emitRefusal journals a refusal as a failed result carrying its MGS code, so the
// invocation's facts, `magus session` and its brief show a run that did nothing. There is
// no ref: nothing ran, so nothing was captured. Callers journal only a refusal made while
// ctx was live: one that is the run's own cancellation is not a finding.
func emitRefusal(ctx context.Context, s *Step, err error) {
	var code string
	var coded *types.DiagnosticError
	if errors.As(err, &coded) {
		code = string(coded.Code)
	}
	recorder.Emit(ctx, journal.Run{
		Project: s.ProjectPath, Target: reproTarget(*s),
		Level: "error", Status: journal.StatusFail, Error: types.CauseText(err), DiagnosticCode: code,
	})
}

// ReportedError is a step failure the cache already logged as a cache.error record, so a
// caller printing errors at the top of a command does not print it a second time.
type ReportedError struct{ Err error }

func (e ReportedError) Error() string { return e.Err.Error() }
func (e ReportedError) Unwrap() error { return e.Err }

// withWhy returns attrs as log arguments, followed by err's rationale as [attr.Why] when
// err carries one.
func withWhy(err error, attrs ...slog.Attr) []any {
	args := make([]any, 0, len(attrs)+1)
	for _, a := range attrs {
		args = append(args, a)
	}
	if why := types.DiagnosticRationale(err); why != "" {
		args = append(args, attr.Why(why))
	}
	return args
}

// admit takes the in-process seats a step needs before it executes and puts it on the
// record every observer reads: the local limiter slots, the inflight set a killed run is
// reported from, and the invocation heartbeat the stall watchdog compares against. A step
// reaches here already holding its machine claim, or as a local hit that needs none;
// claimMachine says why the claim cannot be taken under the isolation lease. It returns a context carrying the hold, the clamped
// slot count, and one release that gives the seats back.
//
// The returned context is what a blocking wait inside the step marks itself on
// ([budget.MarkWaiting]), so the slot watch can tell a seat doing work from one that cannot
// proceed. A caller that ran the step under the context it passed IN would take every
// wait as progress.
//
// Factored out of RunAll so work running OUTSIDE the batch is accounted the same way
// rather than through a second, quietly divergent path; see [Cache.RunAside].
func (c *Cache) admit(ctx context.Context, s Step, lim *budget.Limiter) (context.Context, int, func(), error) {
	if s.ClaimErr != nil {
		return ctx, 0, nil, s.ClaimErr
	}
	slots := grantedSlots(ctx, s, stepSlots(s, lim))
	ctx, releaseSeat, err := lim.Seat(ctx, slots, fmt.Sprintf("%s %s", displayProject(s.ProjectPath), s.Target))
	if err != nil {
		return ctx, 0, nil, err
	}
	// Report occupancy on both edges of the slot's life, so an interactive run can show a
	// live pool counter. Handlers that render no status line ignore the event, so piped
	// and CI output are unchanged.
	c.logPool(ctx, lim)
	// Record the target as running BEFORE fn and clear it after, so a magus that is
	// killed outright leaves the set behind for the next run to report (see inflight).
	// This is the only edge that knows a target is actually executing rather than
	// queued behind a dep or a slot.
	doneInflight := c.inflight.start(s.ProjectPath, s.Target)
	prog := ProgressFromContext(ctx)
	prog.Record(Mark{Project: s.ProjectPath, Target: reproTarget(s), What: "running"})
	return ctx, slots, func() {
		doneInflight()
		releaseSeat()
		c.logPool(ctx, lim)
		prog.Record(Mark{Project: s.ProjectPath, Target: reproTarget(s), What: "finished"})
	}, nil
}

type sharedStepBaseKey struct{}

// WithSharedStepBase marks ctx as the cancellation that work COMPOSED beneath this
// scheduled target should run under. Set once per scheduled target, after its own ceiling
// has been applied and before its body can narrow it further.
func WithSharedStepBase(ctx context.Context) context.Context {
	return context.WithValue(ctx, sharedStepBaseKey{}, ctx)
}

// SharedStepContext returns ctx's values under the scheduled target's cancellation
// instead of the caller's: the context a step that several parents reach has to run on.
//
// A composed target is dispatched once and awaited by everyone who needs it (the Buzz
// pool's TargetRuns), so whichever parent asks first supplies the context the work runs
// under. When that parent declares a timeout, its ceiling silently becomes the ceiling of
// a step its siblings also depend on: on 2026-09-10 `security` (15m) reached `generate`
// first, and when it expired the whole codegen chain died with "context deadline exceeded"
// under it, taking lint, build and test with it. A ceiling is a claim about the target
// that declared it, never about a sibling that happens to share a dependency.
//
// What still rides is everything above the base: Ctrl-C, the stall watchdog, a failing
// batch, and the ceiling of the unit the user actually scheduled (this repository's `ci`
// declares 45m for exactly that reason). Outside a scheduled target this is a
// pass-through, so a bare Cache.Run stays governed by its caller.
func SharedStepContext(ctx context.Context) context.Context {
	base, _ := ctx.Value(sharedStepBaseKey{}).(context.Context)
	if base == nil {
		return ctx
	}
	return sharedStepContext{values: ctx, cancel: base}
}

// sharedStepContext splices one context's values onto another's cancellation. No
// goroutine and nothing to close: both halves outlive the step, so the merge is a pair of
// pointers rather than a forwarded channel.
type sharedStepContext struct {
	values context.Context //nolint:containedctx // class a: sharedStepContext implements context.Context over two of them
	cancel context.Context //nolint:containedctx // class a: see values
}

func (c sharedStepContext) Deadline() (time.Time, bool) { return c.cancel.Deadline() }
func (c sharedStepContext) Done() <-chan struct{}       { return c.cancel.Done() }
func (c sharedStepContext) Err() error                  { return c.cancel.Err() }
func (c sharedStepContext) Value(key any) any           { return c.values.Value(key) }

// RunAside runs one step OUTSIDE a batch under the same accounting a batch step gets:
// [Cache.admit]'s limiter slots, machine claim, inflight record and heartbeat, wrapped
// around [Cache.Run]'s captured log, output ref and journal result event.
//
// It exists because post-batch work is still work. A re-run dispatched
// straight at the interpreter claims nothing and emits no journal event. Every
// observer then reports an idle machine while it holds every project lock.
// On 2026-09-04 a settle pass wedged a gate for over an hour this way.
//
// Concurrency is the caller's to arrange; unlike RunAll it waits on no upstreams.
// The step still joins the invocation's isolation scope, so an exclusive off-batch step
// cannot overlap a batch step or another dynamic child.
func (c *Cache) RunAside(ctx context.Context, s Step, fn func(context.Context) error, opts ...RunOption) (Result, error) {
	rc := &runCtx{}
	for _, o := range opts {
		o(rc)
	}
	lim := rc.limiter
	if lim == nil {
		lim = NewLimiter(DefaultConcurrency())
	}
	if key, files := c.localHitKey(ctx, &s); key != "" {
		r, err := c.runAsideAdmitted(ctx, s, lim, fn, slices.Concat(opts, []RunOption{replayLocal(key, files)}))
		if !errors.Is(err, errLocalEntryGone) {
			return r, err
		}
	}
	ctx, releaseMachine, err := c.claimMachine(ctx, s, stepSlots(s, lim))
	if err != nil {
		if ctx.Err() == nil {
			emitRefusal(ctx, &s, err)
		}
		return Result{ProjectPath: s.ProjectPath}, err
	}
	defer releaseMachine()
	return c.runAsideAdmitted(ctx, s, lim, fn, opts)
}

// runAsideAdmitted is RunAside past the machine claim, which ctx carries if one was taken.
func (c *Cache) runAsideAdmitted(ctx context.Context, s Step, lim *budget.Limiter, fn func(context.Context) error, opts []RunOption) (Result, error) {
	ctx, slots, release, err := c.admit(ctx, s, lim)
	if err != nil {
		return Result{ProjectPath: s.ProjectPath}, err
	}
	defer release()
	return c.Run(ctx, s, func(ctx context.Context) error {
		return runSeated(ctx, lim, slots, fn)
	}, opts...)
}

// RunAll schedules steps concurrently (bounded by WithLimiter, or DefaultConcurrency).
// Step.DependsOn (same-target) and Step.RunAfter (exact target refs) impose
// scheduling order for in-scope steps only; out-of-scope deps are ignored. A
// cyclic graph over either edge kind is rejected before any goroutine
// launches. Upstream cache keys fold into dependent Step.Deps transitively
// (happens-before: complete writes the key before waitForUpstreams returns in
// dependents). Every goroutine launches immediately and blocks on deps without
// holding a slot, so the pool never deadlocks and g.Wait() always drains cleanly.
func (c *Cache) RunAll(ctx context.Context, steps []Step, fn func(context.Context, Step) error, opts ...RunOption) ([]Result, error) {
	rc := &runCtx{}
	for _, o := range opts {
		o(rc)
	}

	lim := rc.limiter
	if lim == nil {
		lim = NewLimiter(DefaultConcurrency())
	}

	if err := checkAcyclic(steps); err != nil {
		return nil, err
	}

	upstreams := newUpstreamRuns(steps)
	c.logPlan(ctx, steps)

	var keysMu sync.Mutex
	resolvedKeys := make(map[types.TargetRef]string, len(steps))

	// optimization: coalesce the mtime-store flush to once per batch instead of once
	// per step. A per-step flush rewrites every shard a completing step shares with
	// earlier steps, so a cold N-step build's shard writes grow super-linearly.
	//   measured: BenchmarkRunAllColdMtime (24 projects x 64 files) -44.9% sec/op,
	//   -81.0% B/op, -28.7% allocs/op (benchstat, n=10, p=0.000).
	//   trade-off: a build killed mid-flight persists the memo once at the end
	//   (WithoutCancel below) rather than incrementally per spell; equivalent net
	//   coverage, slightly more re-hashing only if the process is hard-killed.
	// Member Run calls skip the per-call mtime flush; the batch flushes once below.
	opts = append(opts, deferMtimeFlush())

	// Report what a PREVIOUS run was killed mid-way through, before starting work that
	// will scroll it off. Warn, not fail: the evidence is about a run that is over, and
	// this one has no reason to refuse on its behalf.
	if dead := c.inflight.takeAbandoned(); len(dead) > 0 {
		// Structured, not just a sentence: an agent reading -o json needs the count and
		// the targets as fields, not prose to re-parse.
		c.log.WarnContext(ctx, abandonedMessage(dead, time.Now()),
			slog.Int("abandoned", len(dead)),
			slog.String("project", dead[0].Project),
			slog.String("target", dead[0].Target))
	}

	// A failing step does NOT cancel its peers by default. errgroup cancels the group
	// on the first non-nil error a goroutine returns, which is fail-fast for the whole
	// batch, so one project's failure killed every INDEPENDENT project mid-flight, and
	// a run reported one failure per invocation no matter how many were really there.
	// Dependents are a different matter and are already handled without any of this:
	// waitForUpstreams reads the upstream's recorded error, so the things
	// that genuinely could not proceed still stop.
	//
	// So step errors are collected here instead of returned to the group, and only a
	// spent WithMaxFailures budget returns one (which cancels, deliberately). Indexed by
	// step so the joined error reads in batch order rather than completion order.
	var failMu sync.Mutex
	stepErrs := make([]error, len(steps))
	failedCount := 0
	// recordFailure stores e and reports whether the budget is now spent.
	recordFailure := func(i int, e error) bool {
		failMu.Lock()
		defer failMu.Unlock()
		stepErrs[i] = e
		failedCount++
		return rc.maxFailures > 0 && failedCount >= rc.maxFailures
	}

	results := make([]Result, len(steps))
	g, gctx := errgroup.WithContext(ctx)
	for i, s := range steps {
		g.Go(func() error {
			// stepErr is this step's REAL verdict and complete always gets it, even when
			// nil is returned to the group. The two must not be the same value: the group
			// learns of a failure only to cancel, while a dependent asks its upstream's
			// run whether it succeeded. Collapsing them into a named return would tell
			// every dependent its upstream passed.
			var stepErr error
			// ran distinguishes a step that reached fn from one that never started: a
			// dependency failed, or the batch was already cancelled. Only the first kind
			// is an independent finding, so only it spends the failure budget and only it
			// appears in the joined error; the rest are consequences already explained by
			// the failure that caused them.
			ran := false
			// complete on every exit so a failing upstream cascades to its dependents,
			// carrying this step's own result so a dependent's wait can tell success
			// from failure rather than just "done" (see waitForUpstreams).
			defer func() {
				upstreams.complete(stepRef(s), stepErr)
				c.logStep(gctx, s, StepDone)
			}()
			// fail routes a step's outcome: its run always records it, the group only
			// when the budget is spent (returning non-nil is what cancels the batch).
			fail := func(e error) error {
				stepErr = e
				if e == nil || !ran || gctx.Err() != nil {
					return nil //nolint:nilerr // swallowing here is the point: the step's run has the real error (stepErr), and returning it would cancel every peer
				}
				if recordFailure(i, e) {
					return e
				}
				return nil
			}

			// Trace the DAG progression (blocked-on-deps, then admitted) so a
			// "why is this serialized / what is it waiting on?" question can be read
			// off the log at -vvv without a profiler.
			if len(s.DependsOn) > 0 && slog.Default().Enabled(gctx, levelTrace) {
				slog.LogAttrs(gctx, levelTrace, "schedule.wait",
					slog.String("project", s.ProjectPath), slog.String("target", s.Target),
					slog.Any("depends_on", s.DependsOn))
			}
			// Wait for upstreams before acquiring a slot: holding a slot while
			// blocked on a dep would deadlock a saturated limiter.
			if err := upstreams.waitForUpstreams(gctx, s); err != nil {
				return fail(err)
			}
			// Fold upstream keys into Deps for transitive cache-key propagation. Before
			// the local-hit probe, which hashes the full key.
			if len(s.DependsOn) > 0 {
				keysMu.Lock()
				depKeys := make([]string, 0, len(s.DependsOn))
				for _, dep := range s.DependsOn {
					if k, ok := resolvedKeys[types.TargetRef{Project: dep, Target: s.Target}]; ok {
						depKeys = append(depKeys, k)
					}
				}
				keysMu.Unlock()
				if len(depKeys) > 0 {
					s.Deps = slices.Concat(s.Deps, depKeys)
				}
			}
			if rc.runTarget != nil && !s.NoCache {
				for _, ref := range s.BeforeKey {
					if err := rc.runTarget(gctx, ref); err != nil {
						ran = gctx.Err() == nil
						return fail(err)
					}
				}
			}

			// The wait a step reports starts here: its upstreams are done, and what follows
			// is queueing for seats.
			queued := time.Now()
			c.logStep(gctx, s, StepQueued)
			// admitAndRun takes the local slot beneath whatever machine seat machineCtx
			// carries and runs the step there.
			admitAndRun := func(machineCtx context.Context, claim stepClaim, runOpts []RunOption) (Result, error) {
				// A slot-acquire failure is usually this batch's own cancellation, which
				// fail swallows regardless. A deadlocked pool is the exception: nothing
				// upstream failed and the batch was not cancelled, so it is an independent
				// finding and has to count as one, or a run that did nothing reports success.
				stepCtx, slots, release, admitErr := c.admit(machineCtx, s, lim)
				if admitErr != nil {
					ran = errors.Is(admitErr, types.BuildSlotsDeadlocked) && gctx.Err() == nil
					return Result{}, admitErr
				}
				defer release()
				claim.Slots, claim.Started = slots, time.Now()
				claim.Waited = claim.Started.Sub(queued)
				if slog.Default().Enabled(gctx, levelTrace) {
					slog.LogAttrs(gctx, levelTrace, "schedule.run",
						slog.String("project", s.ProjectPath), slog.String("target", s.Target),
						slog.Int("slots", slots))
				}
				// Re-check after the slot, not just before it. A step that is failing
				// releases its slot in a DEFER, and that defer runs strictly before errgroup
				// observes its error and cancels the group, so a waiter can be admitted in
				// the window between those two moments and would otherwise start work the
				// batch has already given up on. At concurrency 1 that window is every time:
				// the waiter is always parked on exactly the slot the failing step is about
				// to release.
				if err := gctx.Err(); err != nil {
					return Result{}, err
				}
				// Past every gate: from here a failure is this step's own, not a consequence
				// of someone else's, so it counts against the budget and is worth reporting.
				ran = true
				c.logStep(gctx, s, StepRunning)
				return c.Run(stepCtx, s, func(ctx context.Context) error {
					return runSeated(ctx, lim, slots, func(ctx context.Context) error { return fn(ctx, s) })
				}, slices.Concat(runOpts, []RunOption{grantedClaim(claim)})...)
			}

			var r Result
			var err error
			key, files := c.localHitKey(gctx, &s)
			if key != "" {
				r, err = admitAndRun(gctx, stepClaim{}, slices.Concat(opts, []RunOption{replayLocal(key, files)}))
			}
			if key == "" || errors.Is(err, errLocalEntryGone) {
				ran = false
				var claim stepClaim
				if !budget.MachineClaimHeld(gctx) {
					claim.MemoryMB, claim.Sizing = s.MemoryMB, s.MemorySizing
				}
				// The machine budget comes before the slot, so a step queues for it holding
				// nothing a peer needs in order to finish; claimMachine carries the
				// interleaving that ordering answers.
				machineCtx, releaseMachine, machineErr := c.claimMachine(gctx, s, stepSlots(s, lim))
				if machineErr != nil {
					// A machine refusal is an independent finding: nothing upstream failed
					// and the batch was not cancelled, the machine refused this step on its
					// own account. Without this the refusal takes the never-started path,
					// where it spends no failure budget and joins no error, and a run that
					// did nothing reports success.
					ran = gctx.Err() == nil
					if ran {
						c.reportRefusal(gctx, rc, &s, machineErr)
					}
					return fail(machineErr)
				}
				defer releaseMachine()
				// claimMachine hands a free budget over without consulting the context, so
				// a sibling that failed while this step queued for it is only observed
				// here. lim.Acquire would catch it too, except on an unlimited limiter,
				// where it returns nil without consulting ctx.
				if err := gctx.Err(); err != nil {
					return fail(err)
				}
				r, err = admitAndRun(machineCtx, claim, opts)
			}
			// Write key before complete; the complete→waitForUpstreams happens-before edge
			// ensures dependents see the key when they unblock.
			if r.Hash != "" {
				keysMu.Lock()
				resolvedKeys[stepRef(s)] = r.Hash
				keysMu.Unlock()
			}
			results[i] = r
			return fail(err)
		})
	}
	waitErr := g.Wait()
	// Flush the shared mtime memo once for the whole batch. WithoutCancel so a
	// cancelled run still persists the hashing already done (the per-step flush this
	// replaced also persisted completed steps before cancellation).
	c.mtimes.flush(context.WithoutCancel(ctx))
	// The steps' own failures are the answer when there are any: every one of them, in
	// batch order, rather than whichever happened to be first. waitErr is what is left
	// for the cases the tally deliberately does not hold: the parent context being
	// cancelled (a Ctrl-C, a timeout), which is not a step's verdict about anything.
	if joined := errors.Join(stepErrs...); joined != nil {
		return results, joined
	}
	return results, waitErr
}

// Delete removes cached manifests for the given project paths (all if none given).
// The blobs only those manifests held are collected at once; other unreferenced blobs
// wait out blobGrace, since another checkout sharing the store may hold them.
func (c *Cache) Delete(ctx context.Context, projectPaths ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	manifestsDir := filepath.Join(c.store, "manifests")
	// The entries' logs and, in a checkout whose store is shared, the live logs its runs wrote.
	logsDirs := slices.Compact([]string{filepath.Join(c.store, "logs"), filepath.Join(c.dir, "logs")})
	outputsDir := filepath.Join(c.dir, "outputs")

	released := map[string]struct{}{}
	held := []string{manifestsDir}
	if len(projectPaths) > 0 {
		held = nil
		for _, path := range projectPaths {
			held = append(held, filepath.Join(manifestsDir, flattenPath(path)))
		}
	}
	for _, dir := range held {
		blobs, err := c.manifestBlobs(ctx, dir)
		if err != nil {
			return err
		}
		maps.Copy(released, blobs)
	}

	if len(projectPaths) == 0 {
		// Clean everything.
		for _, sub := range slices.Concat([]string{manifestsDir, outputsDir}, logsDirs) {
			if err := ctx.Err(); err != nil {
				return err
			}
			entries, err := os.ReadDir(sub)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return fmt.Errorf("magus/cache: clean list %s: %w", sub, err)
			}
			for _, e := range entries {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := os.RemoveAll(filepath.Join(sub, e.Name())); err != nil {
					return fmt.Errorf("magus/cache: clean remove %s: %w", e.Name(), err)
				}
			}
		}
	} else {
		for _, path := range projectPaths {
			if err := ctx.Err(); err != nil {
				return err
			}
			flat := flattenPath(path)
			for _, sub := range append([]string{manifestsDir}, logsDirs...) {
				if err := os.RemoveAll(filepath.Join(sub, flat)); err != nil {
					return fmt.Errorf("magus/cache: clean remove %s: %w", path, err)
				}
			}
			// The output store is keyed by cache key, not project path, so it can't
			// be wiped by a flattened-path RemoveAll; match its metadata on project.
			if c.outputs != nil {
				c.outputs.removeForProject(path)
			}
		}
	}
	return c.gcBlobs(ctx, released)
}

// safePathIn joins name (a tar entry's slash-separated path) onto a store root and
// rejects any result that escapes it. It is the single definition of the
// path-traversal guard shared by [Cache.Import] and importArtifact.
func safePathIn(root, name string) (string, error) {
	clean := filepath.Clean(filepath.Join(root, filepath.FromSlash(name)))
	if !strings.HasPrefix(clean, root+string(filepath.Separator)) && clean != root {
		return "", fmt.Errorf("magus/cache: unsafe path %q", name)
	}
	return clean, nil
}

// importLimit is the per-entry byte cap applied when extracting a tar, guarding
// against tar-bomb input. Shared by [Cache.Import] and importArtifact.
func (c *Cache) importLimit() int64 {
	if c.maxImportBytes == 0 {
		return defaultMaxImportBytes
	}
	return c.maxImportBytes
}

// exportLockPoll paces lockForExport's retries.
const exportLockPoll = 20 * time.Millisecond

// lockForExport takes exportMu for writing without ever queueing as a writer.
//
// A blocked sync.RWMutex.Lock holds off every new RLock. Runs nest: a composed member, a
// run adopted from a nested magus, and a target delegated to its lock's owner all take a
// read lock while the run waiting on them still holds one. Queued behind a waiting Export,
// the nested run never starts, the outer run never finishes, and the Export waits on the
// outer run forever. Polling TryLock leaves readers free, so an Export waits instead for a
// moment with no run in flight, or until ctx ends.
func (c *Cache) lockForExport(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for !c.exportMu.TryLock() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(exportLockPoll):
		}
	}
	return nil
}

// Export writes the cache as a gzip-compressed tar archive (paths relative to
// the cache root, so Import can extract into any target directory).
func (c *Cache) Export(ctx context.Context, w io.Writer) error {
	if err := c.lockForExport(ctx); err != nil {
		return err
	}
	defer c.exportMu.Unlock()

	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)

	// One archive, laid out as one cache dir: a shared store's entries first, then this
	// checkout's own files, whose live logs would collide with the entries' logs.
	walk := func(root string) error {
		return filepath.WalkDir(root, func(path string, d os.DirEntry, werr error) error {
			if werr != nil {
				return werr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if root != c.store && d.IsDir() && storeOwned(rel) {
				return filepath.SkipDir
			}
			return exportEntry(tw, path, rel, d)
		})
	}
	err := walk(c.store)
	if err == nil && c.dir != c.store {
		err = walk(c.dir)
	}
	if err != nil {
		return fmt.Errorf("magus/cache: export walk: %w", err)
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("magus/cache: export tar close: %w", err)
	}
	if err := gz.Close(); err != nil {
		return fmt.Errorf("magus/cache: export gzip close: %w", err)
	}
	return nil
}

// storeOwned reports whether rel, slash-separated and relative to a cache dir, lies in
// the part a shared store holds: cas/, manifests/ or logs/.
func storeOwned(rel string) bool {
	top, _, _ := strings.Cut(rel, "/")
	return top == "cas" || top == "manifests" || top == "logs"
}

// exportEntry writes path, rel within its cache dir, to tw. The cache dir itself and a
// spell's caches write nothing.
func exportEntry(tw *tar.Writer, path, rel string, d os.DirEntry) error {
	if d.IsDir() {
		if rel == "." {
			return nil
		}
		if rel == spellCachesDir {
			return filepath.SkipDir
		}
		return tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeDir,
			Name:     rel + "/",
			Mode:     0o755,
		})
	}
	info, err := d.Info()
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg,
		Name:     rel,
		Size:     info.Size(),
		Mode:     0o644,
		ModTime:  info.ModTime(),
	}); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(tw, f)
	return err
}

// Import extracts a gzip-compressed tar archive produced by Export into the cache directory.
// Existing files are overwritten; entries older than what is on disk are skipped.
func (c *Cache) Import(ctx context.Context, r io.Reader) error {
	if err := c.lockForExport(ctx); err != nil {
		return err
	}
	defer c.exportMu.Unlock()

	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("magus/cache: import gzip: %w", err)
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(gz)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("magus/cache: import tar: %w", err)
		}

		root := c.dir
		if storeOwned(path.Clean(hdr.Name)) {
			root = c.store
		}
		clean, err := safePathIn(root, hdr.Name)
		if err != nil {
			return err
		}
		if top, _, _ := strings.Cut(path.Clean(hdr.Name), "/"); top == spellCachesDir {
			return fmt.Errorf("magus/cache: import %q: a spell's caches are restored only from a signed bundle", hdr.Name)
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(clean, privateDirPerm); err != nil {
				return fmt.Errorf("magus/cache: import mkdir %q: %w", clean, err)
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(clean), privateDirPerm); err != nil {
				return fmt.Errorf("magus/cache: import mkdir parent: %w", err)
			}
			if !hdr.ModTime.IsZero() {
				if existing, err := os.Stat(clean); err == nil && existing.ModTime().After(hdr.ModTime) {
					continue
				}
			}
			// A cas/ entry is content-addressed: its bytes must hash to the name it
			// is stored under, so a poisoned archive cannot slip content that never
			// hashes to its address into the store (replay never re-hashes on read).
			// Manifests are NOT authenticated here: `magus config cache import` is an
			// explicit operator action (the operator vouches for the archive by running
			// it), and replay-side path containment bounds where any imported manifest
			// can write. The size cap is per member, as the archive is the operator's.
			rel, err := filepath.Rel(root, clean)
			if err != nil {
				return fmt.Errorf("magus/cache: import rel %q: %w", clean, err)
			}
			rel = filepath.ToSlash(rel)
			wantSum := ""
			if strings.HasPrefix(rel, "cas/") {
				wantSum = path.Base(rel)
			}
			limit := c.importLimit()
			if _, err := writeCacheFile(tr, clean, wantSum, &limit); err != nil {
				return fmt.Errorf("magus/cache: import %q: %w", clean, err)
			}
		}
	}
	return nil
}

// gcBlobs removes CAS blobs not referenced by any surviving manifest and not written or
// claimed within blobGrace. A blob in released skips the grace: an explicit clean
// deleted the entries holding it, and a replay of them has lost its entry anyway.
func (c *Cache) gcBlobs(ctx context.Context, released map[string]struct{}) error {
	referenced, err := c.manifestBlobs(ctx, filepath.Join(c.store, "manifests"))
	if err != nil {
		return err
	}
	if err := filepath.WalkDir(filepath.Join(c.store, "cas"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		blob := filepath.Base(p)
		if _, ok := referenced[blob]; ok {
			return nil
		}
		if _, ok := released[blob]; !ok {
			// Statted now rather than from the walk's entry: a claim landing between the two
			// is the case the grace exists for.
			if info, err := os.Lstat(p); err != nil || time.Since(info.ModTime()) < blobGrace {
				return nil //nolint:nilerr // a blob gone since the walk listed it needs no removal
			}
		}
		_ = os.Remove(p) // p is always under c.store; symlink escapes are not a concern for a local cache
		return nil
	}); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("magus/cache: gc walk cas: %w", err)
	}
	return nil
}

// manifestBlobs returns the blobs the manifests under dir reference. A missing dir holds
// none; an unreadable or corrupt manifest is warned about and skipped.
func (c *Cache) manifestBlobs(ctx context.Context, dir string) (map[string]struct{}, error) {
	referenced := map[string]struct{}{}
	if err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".json") {
			return err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		data, err := os.ReadFile(p) // p is always under c.store; symlink escapes are not a concern for a local cache
		if err != nil {
			c.log.WarnContext(ctx, "cache.warn", slog.String("msg", fmt.Sprintf("gc: read %s: %v", p, err)))
			return nil
		}
		var m Manifest
		if jErr := json.Unmarshal(data, &m); jErr != nil {
			c.log.WarnContext(ctx, "cache.warn", slog.String("msg", fmt.Sprintf("gc: corrupt manifest %s: %v", p, jErr)))
			return nil
		}
		for _, out := range m.Outputs {
			if out.Blob != "" {
				referenced[out.Blob] = struct{}{}
			}
		}
		return nil
	}); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("magus/cache: gc walk manifests: %w", err)
	}
	return referenced, nil
}

func (c *Cache) logPath(projectPath, hash string) string {
	return logPathIn(c.dir, projectPath, hash)
}

// errStepLogEnded is what [LogToStep] returns once the step's body has
// returned: its log file is closed, so the record is not in its output.
var errStepLogEnded = errors.New("the target's step has ended, so its captured output is closed")

// logSpan locates one magus log record in a step's captured log: Length
// bytes from byte Offset. A hit replays the record only when the console
// shows its Level, as the run that captured it did.
type logSpan struct {
	Offset int64      `json:"offset"`
	Length int64      `json:"length"`
	Level  slog.Level `json:"level"`
}

// stepLog is one target step's captured log. Its mutex orders a record
// against end, so none reaches the log file after captureRun closes it.
// A record reaches tap in one write, so sink notes one span for it.
type stepLog struct {
	mu    sync.Mutex
	h     slog.Handler
	buf   bytes.Buffer
	tap   *lineTap
	sink  *recordSink
	ended bool
}

type stepLogKey struct{}

func (l *stepLog) end() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ended = true
}

// records returns where each record went, in log order.
func (l *stepLog) records() []logSpan {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sink.records
}

// recordSink writes a step's log records into the log the taps share and
// notes where each landed. It takes the log's own lock so the offset it
// reads and the bytes it writes cannot be split by a tap's write.
type recordSink struct {
	log     *syncWriter
	raw     *bytes.Buffer // the log's in-memory copy, whose length is the offset
	level   slog.Level    // of the record being written; set under stepLog.mu
	records []logSpan
}

func (s *recordSink) Write(p []byte) (int, error) {
	s.log.mu.Lock()
	defer s.log.mu.Unlock()
	off := s.raw.Len()
	n, err := s.log.w.Write(p)
	if wrote := s.raw.Len() - off; wrote > 0 {
		s.records = append(s.records, logSpan{Offset: int64(off), Length: int64(wrote), Level: s.level})
	}
	return n, err
}

// LogToStep writes r into the captured output of the target step ctx runs
// in, at any level and in the cache's log format. It drops the time, so a
// rerun stores the same bytes. The console never sees it. It reports false
// outside a step, and an error once the step has finished.
func LogToStep(ctx context.Context, r slog.Record) (bool, error) {
	l, ok := ctx.Value(stepLogKey{}).(*stepLog)
	if !ok {
		return false, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ended {
		return true, errStepLogEnded
	}
	l.buf.Reset()
	if err := l.h.Handle(ctx, r); err != nil {
		return true, err
	}
	l.sink.level = r.Level
	_, err := l.tap.Write(l.buf.Bytes())
	return true, err
}

// errLogRecordsMismatch is why a log replays whole: its record spans do not
// fall on its lines.
var errLogRecordsMismatch = errors.New("its log records do not match its log")

// logAtLevel returns data without the records below level. Records come in
// log order, each a whole number of lines. A span that is not is an error,
// returned beside data whole.
func logAtLevel(data []byte, records []logSpan, level slog.Level) ([]byte, error) {
	var out []byte
	var at int64
	for _, r := range records {
		end := r.Offset + r.Length
		if r.Offset < at || r.Length <= 0 || end > int64(len(data)) || data[end-1] != '\n' {
			return data, fmt.Errorf("%w: %d bytes at offset %d in a %d-byte log", errLogRecordsMismatch, r.Length, r.Offset, len(data))
		}
		if r.Level >= level {
			continue
		}
		if out == nil {
			out = make([]byte, 0, len(data))
		}
		out = append(out, data[at:r.Offset]...)
		at = end
	}
	if out == nil {
		return data, nil
	}
	return append(out, data[at:]...), nil
}

func withoutTime(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.TimeKey {
		return slog.Attr{}
	}
	return a
}

// captureRun runs fn while teeing stdout/stderr to logPath via context writers.
// Quiet mode (logLevel >= Error) suppresses live terminal output; on failure it
// dumps the captured log to stderr.
//
// Silent mode (WithSilent) bubbles up only target-marked notice lines, and on
// failure dumps just the log's tail.
//
// The log file is retained in every mode: Run persists it to the output store
// under a ref, so a failing target's exact output stays retrievable. It is
// overwritten on the next run of the key.
//
// Output is also line-tapped into structured journal events for the output store
// and the run's sink. The raw paths are untouched so the live view and failure
// dumps stay verbatim.
func (c *Cache) captureRun(ctx context.Context, logPath, projectPath, target string, fn func(context.Context) error) ([]byte, []logSpan, error) {
	quiet := c.logLevel >= slog.LevelError
	// Collapse withholds live output the same way quiet does, but at default
	// verbosity: a passing project shows only its status line; a failing one has its
	// captured output replayed below. Silent has its own stricter rules, so it takes
	// precedence and collapse stays off under it.
	collapse := c.collapse && !c.silent && !quiet
	// A record-only run withholds in every mode: a raw line on either stream is one no
	// JSONL reader can parse. The failure is carried by run.target.result and its ref.
	withhold := quiet || collapse || c.recordsOnly

	// A log-path failure fails the run outright rather than degrading silently:
	// running fn without capture writers, journal step tagging, or failure-dump
	// machinery would leave observers and the journal never seeing the step
	// finish, and no log file for a later hit to replay.
	if err := os.MkdirAll(filepath.Dir(logPath), privateDirPerm); err != nil {
		return nil, nil, fmt.Errorf("magus/cache: create log dir for %s: %w", logPath, err)
	}
	logF, err := os.OpenFile(logPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, privateFilePerm)
	if err != nil {
		return nil, nil, fmt.Errorf("magus/cache: create log file %s: %w", logPath, err)
	}

	col := newLineEmitter(ctx, projectPath, target)
	// os/exec drives stdout and stderr from separate goroutines, so both taps write to the log
	// file concurrently; guard it so lines never interleave mid-write in the durable log. The
	// same guarded stream is tee'd into rawBuf so captureRun returns the VERBATIM bytes (what
	// the process wrote, in write order); the output store keeps these as-is, no reconstruction.
	var rawBuf bytes.Buffer
	safeLogF := &syncWriter{w: io.MultiWriter(logF, &rawBuf)}
	var stdoutTap, stderrTap *lineTap
	if withhold {
		stdoutTap = col.newLineTap(safeLogF, journal.Stdout)
		stderrTap = col.newLineTap(safeLogF, journal.Stderr)
	} else {
		// Both live copies go to STDERR, including the target's stdout. Stdout
		// belongs to the structured answer (-o json|yaml|jsonl|template) and to
		// nothing else: every other thing magus prints, from the status lines to
		// failure dumps to notices, is already on stderr.
		//
		// Streaming a target's stdout to os.Stdout interleaved a subprocess's
		// chatter into the JSON document, so `magus run <t> -o json` with streaming
		// on emitted a stdout that no parser would accept. The log file still
		// receives the verbatim bytes on the original stream, so the journal and
		// `magus query output <ref>` are unchanged.
		stdoutTap = col.newLineTap(io.MultiWriter(os.Stderr, safeLogF), journal.Stdout)
		stderrTap = col.newLineTap(io.MultiWriter(os.Stderr, safeLogF), journal.Stderr)
	}
	// The log file and journal only: the console shows a log record through the
	// process logger, which filters it by level.
	format := c.logFormat
	if c.recordsOnly {
		format = "json" // one JSON object per line, as a -o jsonl reader expects
	}
	records := &stepLog{sink: &recordSink{log: safeLogF, raw: &rawBuf}}
	logTap := col.newLineTap(records.sink, journal.Stderr)
	records.tap = logTap
	records.h = NewLogHandler(&records.buf, format, &slog.HandlerOptions{
		Level:       slog.Level(math.MinInt),
		ReplaceAttr: withoutTime,
	})
	captureCtx := spawn.WithOutputWriters(ctx, stdoutTap, stderrTap)
	captureCtx = context.WithValue(captureCtx, stepLogKey{}, records)
	// A quiet child's lines skip the taps, yet a nested run's wait for a
	// seat is still this step's progress (MGS3012).
	captureCtx = spawn.WithActivity(captureCtx, ProgressFromContext(ctx).Beat)
	// Tag the step so subprocesses run under fn emit exec events labeled with this
	// project/target (the run primitive reads this from ctx; see internal/proc/spawn).
	captureCtx = recorder.WithStep(captureCtx, projectPath, target)
	// So an error raised below can name the log a reader should open. Nothing in the
	// engine can construct this path: it is the store's own layout.
	captureCtx = types.WithCaptureLog(captureCtx, logPath)
	// Re-mark now that there is a log to point at: a stall report's most useful field is
	// the path a reader can open, and it does not exist until here.
	ProgressFromContext(ctx).Record(Mark{Project: projectPath, Target: target, What: "executing", Log: logPath})

	runErr := fn(captureCtx)
	records.end()
	logged := records.records()
	// Emit any trailing partial lines before the records are read.
	stdoutTap.flush()
	stderrTap.flush()
	logTap.flush()
	if cerr := logF.Close(); cerr != nil && runErr == nil {
		runErr = cerr
	}

	// Silent mode bubbles up only the lines the target marked as notices, the
	// sole output for an otherwise-silent passing run.
	if c.silent {
		for _, msg := range extractNotices(logPath) {
			// Past the level gate, which -s raises to error: a notice is the one line a
			// silent passing run prints, so it reaches the handler whatever the level.
			r := slog.NewRecord(time.Now(), slog.LevelInfo, fmt.Sprintf("%s: %s", projectPath, msg), 0)
			r.AddAttrs(attr.Notice("notice"))
			if c.recordsOnly {
				// The -o jsonl wire shape: readers match its "notice" attribute.
				r = slog.NewRecord(time.Now(), slog.LevelInfo, "cache.notice", 0)
				r.AddAttrs(slog.String("project", projectPath), slog.String("notice", msg))
			}
			_ = c.log.Handler().Handle(ctx, r)
		}
	}

	if runErr != nil && !c.recordsOnly {
		// Under GitHub Actions, fold the dump into a collapsible section and
		// raise the failure itself as an annotation. The dump is verbose and
		// belongs behind a fold; the annotation is what reaches the pull
		// request, so a reviewer sees which target failed without opening the
		// log at all. Groups are cosmetic elsewhere, so nothing changes for
		// any other host.
		ann := c.annotations()
		if ann.Active() {
			c.annotateMu.Lock()
			defer c.annotateMu.Unlock()
			what := projectPath
			if target != "" {
				what += " " + target
			}
			// Expanded, not folded: a failure is the one thing the reader must
			// not have to click for. Providers that cannot express an expanded
			// section leave the output inline instead of hiding it.
			groupID := "magus-fail-" + what
			_ = ann.StartGroup(annotate.Group{ID: groupID, Title: "failed: " + what})
			defer func() {
				_ = ann.EndGroup(groupID)
				_ = ann.Annotate(annotate.Annotation{
					Level:   annotate.LevelError,
					Title:   "magus: " + what,
					File:    projectPath,
					Message: runErr.Error(),
				})
			}()
		}
		shown := c.shownLog(ctx, projectPath, target, rawBuf.Bytes(), logged)
		switch {
		case c.silent:
			// Bound the dump AND filter it: a plain tail of a test log is mostly
			// successful lines, so the diagnostics that explain the failure scroll
			// off the top exactly when they are the only thing wanted. Use the same
			// diagnostic-focused excerpt the default display uses, and keep the
			// full-log path so nothing is unreachable.
			if len(shown) > 0 {
				excerpt, omitted := failureExcerpt(shown, maxFailTailLines)
				_, _ = fmt.Fprintf(os.Stderr, "\n-- %s (failed) --\n", projectPath)
				if omitted > 0 {
					_, _ = fmt.Fprintf(os.Stderr, "... %d line(s) omitted; showing likely diagnostics; full log: %s\n", omitted, logPath)
				}
				_, _ = io.WriteString(os.Stderr, ann.Defang(string(excerpt)))
				if len(excerpt) > 0 && excerpt[len(excerpt)-1] != '\n' {
					_, _ = fmt.Fprintln(os.Stderr)
				}
			}
		case collapse:
			// The live view (status + indented stage lines) went to stderr while the
			// project ran. Show a small, diagnostic-focused excerpt rather than replaying
			// the entire raw log: the latter often hides the cause under successful test
			// lines. The cache error emitted immediately afterward supplies the output
			// ref for the complete, verbatim log.
			if len(shown) > 0 {
				_, _ = fmt.Fprintf(os.Stderr, "\n-- %s (failed) --\n", projectPath)
				excerpt, omitted := failureExcerpt(shown, maxFailureExcerptLines)
				if omitted > 0 {
					_, _ = fmt.Fprintf(os.Stderr, "... %d log line(s) omitted; showing likely diagnostics\n", omitted)
				}
				_, _ = io.WriteString(os.Stderr, ann.Defang(string(excerpt)))
				if len(excerpt) > 0 && excerpt[len(excerpt)-1] != '\n' {
					_, _ = fmt.Fprintln(os.Stderr)
				}
			}
		case quiet:
			if len(shown) > 0 {
				_, _ = fmt.Fprintf(os.Stderr, "\n-- %s (failed) --\n", projectPath)
				_, _ = io.WriteString(os.Stderr, ann.Defang(string(shown)))
				_, _ = fmt.Fprintln(os.Stderr)
			}
		default:
			// The structured formats (text, json) stream target output live and
			// carry project, target, error and ref on the cache.error record, so
			// there is nothing to replay and no header to add. Spelled out rather
			// than left implicit: an unvalidated log.format used to land here and
			// print nothing at all, which is why config is re-validated after the
			// environment is applied.
		}
		// The failed log is retained (not removed): Run persists it to the output
		// store under a ref so the exact failing output stays retrievable via
		// `magus query ref...`. It is overwritten on the next run of the same key.
	}
	return rawBuf.Bytes(), logged, runErr
}

// shownLog is a step's captured log as the console shows it at c's level.
// A record index that does not match the log shows it whole, and says so.
func (c *Cache) shownLog(ctx context.Context, projectPath, target string, data []byte, records []logSpan) []byte {
	shown, err := logAtLevel(data, records, c.logLevel)
	if err != nil {
		c.log.WarnContext(ctx, "cache.warn", slog.String("msg", fmt.Sprintf(
			"showing %s:%s's whole log, records below %s included: %v", projectPath, target, c.logLevel, err)))
	}
	return shown
}

// netAttrs returns the remote-I/O attribute for a step, or nothing when the step did
// no remote work. Absent rather than zero: a "remote: 0s" on every local build is noise
// that trains people to skip the line, and the number is only interesting when it is
// large enough to explain a wait.
func netAttrs(rec *httpx.Recorder) []any {
	if rec.Calls() == 0 {
		return nil
	}
	return []any{slog.Int64("remote_ns", int64(rec.Elapsed()))}
}

// logPool emits one cache.pool event carrying the limiter's current occupancy, the feed
// behind the interactive pool status line.
//
// The numbers are a point-in-time sample: peers acquire and release while this reads
// them, so a reader may see a count that never existed at any single instant. Cheap and
// current is the right trade for a status line, and it is why nothing downstream should
// compute from these values; [Limiter.Snapshot] is the authoritative view.
func (c *Cache) logPool(ctx context.Context, lim *budget.Limiter) {
	if lim == nil {
		return
	}
	// Only a handler with a live region can show this. Emitting regardless would put two
	// events per step into JSON output on stdout, where machine consumers read results,
	// and would bury the results in CI logs.
	ph, ok := c.log.Handler().(*PrettyHandler)
	if !ok || !ph.RendersBand() {
		return
	}
	s := lim.Snapshot()
	c.log.LogAttrs(ctx, slog.LevelInfo, "cache.pool",
		slog.Int("capacity", s.Capacity),
		slog.Int("running", s.Running),
		slog.Int("queued", s.Queued),
	)
}
