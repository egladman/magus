package magus

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/egladman/magus/internal/audit"
	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/ci/annotate"
	"github.com/egladman/magus/internal/ci/forecast"
	"github.com/egladman/magus/internal/ci/volatility"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/describe"
	"github.com/egladman/magus/internal/file/diff"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/handler/mcp/origin"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/observability"
	"github.com/egladman/magus/internal/pipe"
	"github.com/egladman/magus/internal/proc/spawn"
	"github.com/egladman/magus/internal/race"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/report"
	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/internal/service"
	"github.com/egladman/magus/internal/symbols"
	"github.com/egladman/magus/internal/sys/mem"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/text/plural"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/spells"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
	"golang.org/x/sync/errgroup"
)

// RunOption configures a [Magus.Run], [Magus.RunCI], [Magus.RunAffected] or [Magus.RunGate]
// invocation.
type RunOption func(*run)

// run is the accumulated state of a Run/CI/RunAffected call.
type run struct {
	DryRun          bool
	Charms          []string       // execution charms propagated via context; "rw" enables mutating targets
	sink            *Sink          // nil reports through a text sink on stderr. See WithSink
	report          *report.Writer // sink's record stream; nil unless its format records
	lockReport      *report.Writer // report, unless the sink prints lock decisions as prose
	VolatilityRetry bool           // retry volatile targets; applyRunOptions defaults it true
	BaseRef         string
	Race            bool     // MGS4001/4002/4004 race diagnostics; near-zero overhead
	RaceReplay      bool     // MGS4003 determinism replay; orthogonal to Race
	Spell           string   // when set, restricts execution to this spell; unmatched projects are skipped
	Step            bool     // forces Concurrency=1; StepGate comes from ctx
	ExtraArgs       []string // forwarded to spells via project.WithExtraArgs
	Cache           bool     // replay cache hits; false forces a fresh run that still refreshes the entry (magus run --no-cache); applyRunOptions defaults it true
	Gate            bool     // this invocation is the workspace's gate; admits it to lock supersession (MGS3014)
	Background      bool     // index work; any run that wants its locks stops it
	UnderAncestor   bool     // index work; runs under a lock its ancestor holds
	narrowing       *project.OpNarrowing
	session         string // the host session the guard judges the run for; see WithSession
	observer        types.Observer
	results         func(types.TargetResult) // see WithTargetResults
	failures        func([]cache.TargetFailure)
}

// lockRole is what the run's project locks admit it to.
func (o run) lockRole() []lockerOption {
	switch {
	case o.Gate:
		return []lockerOption{asGate()}
	case o.Background:
		return []lockerOption{asBackground()}
	case o.UnderAncestor:
		return []lockerOption{underAncestorLock()}
	}
	return nil
}

// typed reports whether somebody asked for this run, as opposed to index work a read or the
// watcher started (Background) or a read's rebuild under its ancestor's lock
// (UnderAncestor). Only a typed run may install a project's dependencies (ADR 0052).
func (o run) typed() bool { return !o.Background && !o.UnderAncestor }

type typedRunKey struct{}

// inTypedRun reports whether ctx belongs to a run somebody typed.
func inTypedRun(ctx context.Context) bool {
	typed, _ := ctx.Value(typedRunKey{}).(bool)
	return typed
}

// out is the sink the run reports through.
func (o run) out(m *Magus) *Sink {
	if o.sink != nil {
		return o.sink
	}
	return m.textSink()
}

// WithDryRun prints what would run without invoking any handler.
func WithDryRun() RunOption { return func(o *run) { o.DryRun = true } }

// WithWrite enables mutating mode for format/generate targets; sugar for the "rw" charm.
func WithWrite() RunOption { return WithCharms(types.CharmReadWrite) }

// WithCharms sets execution charms propagated to spells via context.
func WithCharms(charms ...string) RunOption {
	return func(o *run) { o.Charms = append(o.Charms, charms...) }
}

// WithVolatilityRetry sets whether the volatility auto-retry logic runs; the default is true.
func WithVolatilityRetry(on bool) RunOption { return func(o *run) { o.VolatilityRetry = on } }

// WithBaseRef overrides MAGUS_VCS_BASE_REF for RunAffected invocations.
func WithBaseRef(ref string) RunOption { return func(o *run) { o.BaseRef = ref } }

// WithSpellFilter restricts Run to projects that have the named spell.
func WithSpellFilter(name string) RunOption { return func(o *run) { o.Spell = name } }

// WithStep enables per-subprocess stepping mode; forces Concurrency=1.
func WithStep() RunOption { return func(o *run) { o.Step = true } }

// WithExtraArgs forwards args to spells via project.WithExtraArgs.
func WithExtraArgs(args []string) RunOption { return func(o *run) { o.ExtraArgs = args } }

// WithRace enables race-condition diagnostics (MGS4001/4002/4004). Diagnostic only.
func WithRace() RunOption { return func(o *run) { o.Race = true } }

// WithRaceReplay enables determinism replay (MGS4003). Compose with WithRace for MGS4001/4002/4004.
func WithRaceReplay() RunOption { return func(o *run) { o.RaceReplay = true } }

// WithCache sets whether selected targets may replay a cache hit; the default is true.
// WithCache(false) runs every selected target fresh. Unlike a skip_cache target policy
// (which never snapshots), such a run still refreshes the cache entry on success, so a
// subsequent ordinary run replays the rebuilt result instead of the stale one.
func WithCache(on bool) RunOption { return func(o *run) { o.Cache = on } }

// WithGate marks this invocation as the workspace's gate: the whole ci target, run to
// judge the tree as it stands rather than to build one part of it.
//
// It is what admits the run to lock supersession in both directions. A gate takes a
// project lock from an EARLIER gate on the same workspace root instead of queueing behind
// it, and yields its own locks to a LATER one, which stops with MGS3014. Nothing else
// about the run changes, and every non-gate invocation queues as before.
func WithGate() RunOption { return func(o *run) { o.Gate = true } }

// WithSession names the agent host session the run is made for, so the guard judges it
// against what that session did before: its fire-once advice, its spawn records, the lease
// it acts under. Without it the run is judged as a caller no host named.
func WithSession(session string) RunOption { return func(o *run) { o.session = session } }

// WithObserver reports every dependency-graph build and query the run makes to o, the
// affected-set computation of RunAffected included. The observer rides the run alone: two
// runs on one workspace each report to their own.
func WithObserver(o types.Observer) RunOption { return func(r *run) { r.observer = o } }

// WithTargetResults calls fn once per target the run finishes, a cache
// replay included, before Run returns. Calls never overlap, so fn needs no
// lock of its own. A target the guard denied never starts and reports none.
func WithTargetResults(fn func(types.TargetResult)) RunOption {
	return func(r *run) { r.results = fn }
}

// serialized wraps fn so its calls never overlap: steps finish concurrently.
// A nil fn stays nil.
func serialized(fn func(types.TargetResult)) func(types.TargetResult) {
	if fn == nil {
		return nil
	}
	var mu sync.Mutex
	return func(out types.TargetResult) {
		mu.Lock()
		defer mu.Unlock()
		fn(out)
	}
}

// observed returns ctx carrying the run's observer, when it has one.
func (o run) observed(ctx context.Context) context.Context {
	if o.observer == nil {
		return ctx
	}
	return types.ContextWithGraphObserver(ctx, o.observer)
}

func applyRunOptions(opts []RunOption) run {
	o := run{Cache: true, VolatilityRetry: true}
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// Run executes targets against their projects. Independent pairs run concurrently
// up to the limiter budget. "ci" is an ordinary magusfile target (compose its
// pipeline with magus.needs); magus no longer hardcodes a CI chain.
//
// Before anything runs, the guard judges each target as `magus run <target> <project>`,
// with ` -- <args>` for WithExtraArgs, the line the CLI would be judged by. A deny returns
// a *verdict.DeniedError and runs nothing; a judgment that cannot be made returns its
// error. A ctx the CLI marked with guard.WithHostJudged is not judged again.
func (m *Magus) Run(ctx context.Context, targets []types.Target, opts ...RunOption) error {
	o := applyRunOptions(opts)
	ctx = o.observed(ctx)
	lines, err := runLines(targets, o.ExtraArgs)
	if err != nil {
		return err
	}
	if err := m.judgeRun(ctx, o, lines); err != nil {
		return err
	}
	return m.runTargets(ctx, targets, o)
}

// runTargets is Run without the guard's judgment, for a run magus makes on its own behalf
// inside a call that was already judged.
func (m *Magus) runTargets(ctx context.Context, targets []types.Target, o run) error {
	if len(targets) == 0 {
		return nil
	}
	return m.redactError(m.runResolved(ctx, targets, o))
}

// undeclaredScopeEvent builds the run's scope event when any selected project was
// seeded by files nothing declares (MGS1028), reporting false when none was.
//
// It is emitted HERE rather than from Affected because the journal only exists once
// the invocation has opened, and the CLI expands the affected set before that. The
// answer is not recomputed: it rides types.Target.Undeclared from the expansion, so
// the event cannot disagree with what `magus affected --explain` prints.
//
// One event for the whole run, carrying no target, for the reason the CLI's own
// MGS1028 hint gives: the fact is about the SCOPE, and a per-project frame would
// have a reader dismissing the same finding once per project. Splitting the files
// into Inputs is what lets a consumer tell a stale verdict from a wasted rerun.
func undeclaredScopeEvent(targets []types.Target) (journal.Scope, bool) {
	var seeds []journal.UndeclaredSeed
	seen := make(map[string]bool, len(targets))
	for _, t := range targets {
		if len(t.Undeclared) == 0 || seen[t.Path] {
			continue // several targets of one project describe one scope
		}
		seen[t.Path] = true
		s := journal.UndeclaredSeed{Project: t.Path, Files: slices.Clone(t.Undeclared)}
		for _, f := range t.Undeclared {
			if types.LooksLikeBuildInput(f) {
				s.Inputs = append(s.Inputs, f)
			}
		}
		seeds = append(seeds, s)
	}
	if len(seeds) == 0 {
		return journal.Scope{}, false
	}
	slices.SortFunc(seeds, func(a, b journal.UndeclaredSeed) int {
		return strings.Compare(a.Project, b.Project)
	})
	return journal.Scope{Undeclared: seeds}, true
}

// redactError masks any resolved secret in err's MESSAGE while leaving the error chain
// intact.
//
// The boundary where a run's error stops being something magus handles with a context
// and becomes text a caller prints: the CLI's final line is `slog.Error(err.Error())`
// with no context, so the handler's redaction cannot reach it, and a magusfile's
// `throw "auth failed: " + magus\secret.read(...)` propagates all the way there.
// Redacting once here covers every consumer instead of asking each to remember.
//
// The chain is preserved through Unwrap, so errors.Is/As keep working.
func (m *Magus) redactError(err error) error {
	if err == nil {
		return nil
	}
	msg, rerr := m.resolver.RedactString(err.Error())
	if rerr != nil {
		// The message cannot be shown masked, so it is not shown: the chain still answers
		// errors.Is and errors.As.
		return redactedError{msg: rerr.Error(), err: err}
	}
	if msg == err.Error() {
		return err
	}
	return redactedError{msg: msg, err: err}
}

// redactedError carries a masked message over the original error.
type redactedError struct {
	msg string
	err error
}

func (e redactedError) Error() string { return e.msg }
func (e redactedError) Unwrap() error { return e.err }

// runResolved groups targets by name and executes them with already-applied
// options. Shared by Run and the read-only RunCI entry point.
func (m *Magus) runResolved(ctx context.Context, targets []types.Target, o run) error {
	ctx = attributeRun(ctx)
	if scope, ok := undeclaredScopeEvent(targets); ok {
		recorder.Emit(ctx, scope)
	}
	type targetGroup struct {
		name    string
		targets []types.Target
	}
	var groups []targetGroup
	targetIdx := make(map[string]int, 4)
	for _, t := range targets {
		if i, ok := targetIdx[t.Name]; ok {
			groups[i].targets = append(groups[i].targets, t)
		} else {
			targetIdx[t.Name] = len(groups)
			groups = append(groups, targetGroup{name: t.Name, targets: []types.Target{t}})
		}
	}

	stages := make([]stage, 0, len(groups))
	for _, g := range groups {
		projects := m.targetProjects(g.targets)
		handler := m.targetHandler(g.name)
		if o.Spell != "" {
			handler = m.makeSpellFilteredHandler(g.name, o.Spell)
		}
		stages = append(stages, stage{target: g.name, handler: handler, projects: projects})
	}
	return m.executeStages(ctx, stages, TargetLabel(targets, ""), o)
}

// CharmsForCI returns charms with the write-granting ones removed, which is what a ci
// run actually executes under. Exported because the CLI has to print the same set it
// runs: a header reporting the RESOLVED charms would announce "charms: rw" for
// `magus run ci` and then run read-only, since RunCI strips them afterwards. Whoever
// reads that header is checking exactly this, so both sides read it from here.
func CharmsForCI(charms []string) []string {
	return slices.DeleteFunc(slices.Clone(charms), func(s string) bool {
		n := types.NormalizeCharm(s)
		return n == types.CharmReadWrite || n == types.CharmUpdate
	})
}

// RunCI runs the ci target(s) with write mode forced off. "ci" is an ordinary
// magusfile-defined target; magus keeps it only as the affected-set anchor,
// not a hardcoded preflight...test chain. The magusfile composes the pipeline
// order via magus.needs.
//
// Every pass verifies under [CharmsForCI]. Under rw, the nearest declared
// writer at or above each original failure runs under rw, then the targets
// verify again. A run whose repairs changed files fails with a
// [types.UncommittedRepairError]. A dry run or a tree with no VCS repairs
// nothing. [WithTargetResults] hears every verify pass.
//
// It is judged as Run is, each target as `magus run <target> <project>`: `magus run ci`
// is the verb that reaches it.
func (m *Magus) RunCI(ctx context.Context, targets []types.Target, opts ...RunOption) error {
	o := applyRunOptions(opts)
	ctx = o.observed(ctx)
	lines, err := runLines(targets, o.ExtraArgs)
	if err != nil {
		return err
	}
	if err := m.judgeRun(ctx, o, lines); err != nil {
		return err
	}
	// Both write-granting charms come off: rw so check-only targets stay check-only,
	// and update so a ci run verifies the pinned upstream state rather than refreshing
	// it against whatever the registry or the feed serves today.
	carried := o.Charms
	o.Charms = CharmsForCI(o.Charms)

	// ci is the one target that must not silently no-op when undefined. Ordinary
	// targets fan out and skip projects that lack them, but ci is the anchor that
	// `magus affected ci` and `magus affected --plan` key off: a missing ci would
	// otherwise exit 0 having run nothing, a green gate that gated nothing. So when
	// the run scope has projects but none declare ci, fail with an actionable
	// message and hint. (An empty scope, e.g. affected with no changes, is a
	// legitimate no-op and is left alone.) Only block when we definitely scanned the
	// scope and found no ci: a scan error (unreadable magusfile) must not masquerade
	// as "no ci" and abort the gate; let runResolved surface the real read failure.
	if projects := m.targetProjects(targets); len(projects) > 0 {
		if has, scanErr := anyProjectDeclaresCI(projects); !has && scanErr == nil {
			// The hint has to name the fix the scope can actually apply: a provided
			// project has no magusfile to declare ci in, so telling its user to edit
			// one sends them somewhere that does not exist.
			advice := "define a ci target in your magusfile to compose the gate, e.g.  " +
				hint.CITargetExample + "  (run 'magus describe targets' to see available stages)"
			if allProvided(projects) {
				advice = "these projects come from a workspace provider, so ci lives on the provider spell: " +
					"expose a \"ci\" op in its mgs_listTargets and the anchor is satisfied"
			}
			o.out(m).EmitNotice(ctx, slog.LevelInfo, "", advice)
			return types.DiagnosticErrorf(types.NoCITarget,
				"no %q target defined in the selected project(s); it is the anchor %q and %q key off, "+
					"so this run would do nothing", types.TargetCI, "magus affected ci", "magus affected --plan")
		}
	}
	if !carriesReadWrite(carried) {
		return m.redactError(m.runResolved(ctx, targets, o))
	}
	return m.redactError(m.verifyAndRepair(ctx, o, carried, func(ctx context.Context, o run) ([]cache.TargetFailure, error) {
		return collectFailures(o, func(o run) error { return m.runResolved(ctx, targets, o) })
	}))
}

func carriesReadWrite(charms []string) bool {
	return slices.ContainsFunc(charms, func(c string) bool {
		return types.NormalizeCharm(c) == types.CharmReadWrite
	})
}

// verifyPass is one verify pass of a ci run under o: the failures it
// recorded and its error.
type verifyPass func(ctx context.Context, o run) ([]cache.TargetFailure, error)

// collectFailures runs fn under o and returns what every run fn makes recorded
// failing, with fn's error.
func collectFailures(o run, fn func(run) error) ([]cache.TargetFailure, error) {
	var failed []cache.TargetFailure
	o.failures = func(f []cache.TargetFailure) { failed = append(failed, f...) }
	err := fn(o)
	return failed, err
}

// verifyAndRepair is the loop of a ci run whose charms carry rw. Each
// writer is repaired at most once and each stale output retried at most
// once, so it ends.
func (m *Magus) verifyAndRepair(ctx context.Context, o run, carried []string, pass verifyPass) error {
	tree, why, err := m.repairCheckout(ctx, o)
	if err != nil {
		return err
	}
	if why != "" {
		o.out(m).EmitNotice(ctx, slog.LevelInfo, "", fmt.Sprintf("rw is carried, but %s, so this ci run verifies only", why))
		_, err := pass(ctx, o)
		return err
	}
	before, err := tree.snapshot(ctx)
	if err != nil {
		return err
	}
	loop := repairLoop{repaired: map[types.TargetRef]bool{}, retried: map[types.TargetRef]bool{}}
	runErr := m.repairPasses(ctx, o, carried, pass, &loop)
	if ctx.Err() != nil {
		// A cut-short run is no verdict, so what it changed is not compared.
		if errors.Is(runErr, ctx.Err()) {
			return runErr
		}
		return errors.Join(runErr, ctx.Err())
	}
	after, err := tree.snapshot(ctx)
	if err != nil {
		return errors.Join(runErr, err)
	}
	files := m.repairedFiles(tree, diff.DiffContent(before, after), after, &loop)
	if len(files) == 0 {
		return runErr
	}
	return errors.Join(runErr, uncommittedRepair(loop.writers, files))
}

// repairPasses verifies, repairs what loop decides, and verifies again until
// a pass passes or nothing is left to try.
func (m *Magus) repairPasses(ctx context.Context, o run, carried []string, pass verifyPass, loop *repairLoop) error {
	for {
		failed, runErr := pass(ctx, o)
		if runErr == nil || ctx.Err() != nil {
			return runErr
		}
		repairs, retry, again := loop.decide(m, failed)
		if len(repairs) == 0 && !retry {
			return errors.Join(runErr, again)
		}
		if err := m.repair(ctx, o, carried, repairs); err != nil {
			return errors.Join(runErr, err)
		}
	}
}

// repairLoop is what one ci run has already done to its failures.
type repairLoop struct {
	repaired map[types.TargetRef]bool
	retried  map[types.TargetRef]bool
	// writers are the repaired writers and retried stale steps, in order.
	writers []types.TargetRef
	// repairs are the repaired writers alone. A changed file inside their
	// chains' declared writes is theirs.
	repairs []types.TargetRef
	// drifted are the retried stale steps. A changed file inside the outputs
	// their drift gate hashed is theirs.
	drifted []types.TargetRef
}

// ciRepair is one declared writer to run under rw and the original failure
// at or beneath it that chose it.
type ciRepair struct{ writer, failure types.TargetRef }

// decide reads one verify pass's failures. An original failure is retried
// once when it is a stale output, and otherwise repaired through its nearest
// declared writers. again names each writer that failed after its repair.
func (l *repairLoop) decide(m *Magus, failed []cache.TargetFailure) (repairs []ciRepair, retry bool, again error) {
	f := newFailureSet(m, failed)
	var notes []error
	queued := map[types.TargetRef]bool{}
	for _, ref := range f.originals() {
		if drift := (*types.OutputDriftError)(nil); errors.As(f.errs[ref], &drift) {
			if !l.retried[ref] {
				l.retried[ref], retry = true, true
				l.writers = append(l.writers, ref)
				l.drifted = append(l.drifted, ref)
			}
			continue
		}
		for _, w := range f.nearestWriters(ref) {
			if queued[w] {
				continue
			}
			queued[w] = true
			if l.repaired[w] {
				notes = append(notes, fmt.Errorf("%s: it failed again after its write arm ran", w.Ref()))
				continue
			}
			repairs = append(repairs, ciRepair{writer: w, failure: ref})
		}
	}
	for _, r := range repairs {
		l.repaired[r.writer] = true
		l.writers = append(l.writers, r.writer)
		l.repairs = append(l.repairs, r.writer)
	}
	return repairs, retry, errors.Join(notes...)
}

// failureSet is one pass's failures, keyed by normalized ref, with the
// static chain beneath each.
type failureSet struct {
	m      *Magus
	errs   map[types.TargetRef]error
	chains map[types.TargetRef][]types.TargetRef
}

func newFailureSet(m *Magus, failed []cache.TargetFailure) failureSet {
	s := failureSet{m: m, errs: map[types.TargetRef]error{}, chains: map[types.TargetRef][]types.TargetRef{}}
	for _, f := range failed {
		s.errs[types.TargetRef{Project: f.Ref.Project, Target: types.Normalize(f.Ref.Target)}] = f.Err
	}
	return s
}

func (s failureSet) failed(ref types.TargetRef) bool {
	_, ok := s.errs[ref]
	return ok
}

// sorted is every failure by project, then target.
func (s failureSet) sorted() []types.TargetRef {
	return slices.SortedFunc(maps.Keys(s.errs), func(a, b types.TargetRef) int {
		return cmp.Or(cmp.Compare(a.Project, b.Project), cmp.Compare(a.Target, b.Target))
	})
}

// beneath is every target ref's chain reaches, ref left out. The lookup
// resolves a cross-project step, which WalkChain skips without one.
func (s failureSet) beneath(ref types.TargetRef) []types.TargetRef {
	if chain, ok := s.chains[ref]; ok {
		return chain
	}
	var chain []types.TargetRef
	visit := func(v types.ChainVisit) error {
		if v.Depth > 0 {
			chain = append(chain, types.TargetRef{Project: v.Project.Path, Target: types.Normalize(v.Target)})
		}
		return nil
	}
	_ = types.WalkChain(s.m.Get(ref.Project), ref.Target, s.m.Get, visit) // visit never errs, so neither does the walk
	s.chains[ref] = chain
	return chain
}

// originals are the failures with no other failure beneath them.
func (s failureSet) originals() []types.TargetRef {
	return slices.DeleteFunc(s.sorted(), func(ref types.TargetRef) bool {
		return slices.ContainsFunc(s.beneath(ref), s.failed)
	})
}

// nearestWriters are the failed declared writers that are failure or reach
// it, less each one that reaches another of them.
func (s failureSet) nearestWriters(failure types.TargetRef) []types.TargetRef {
	candidates := slices.DeleteFunc(s.sorted(), func(ref types.TargetRef) bool {
		reaches := ref == failure || slices.Contains(s.beneath(ref), failure)
		return !reaches || !s.m.declaresWriter(ref)
	})
	return slices.DeleteFunc(slices.Clone(candidates), func(w types.TargetRef) bool {
		return slices.ContainsFunc(s.beneath(w), func(o types.TargetRef) bool { return slices.Contains(candidates, o) })
	})
}

// declaresWriter reports a target ci may repair. It declares its own write
// and reads rw, so rw is the remedy its failure names.
func (m *Magus) declaresWriter(ref types.TargetRef) bool {
	p := m.Get(ref.Project)
	return p != nil && declaresOwnWrite(p, ref.Target) && m.readsCharm(p, ref.Target, types.CharmReadWrite)
}

// declaresOwnWrite reports target's own in-place updates or outputs in p.
// Unlike declaresOutput it walks no chain: a composer of a writer is not one.
func declaresOwnWrite(p *types.Project, target string) bool {
	return len(p.TargetUpdates[target]) > 0 || len(p.TargetOutputs[target]) > 0
}

// repairRun is the run a repair makes, as `magus run <target>:rw` would.
// The cache is off: a replay of an in-place update writes nothing. The
// pass's narrowing and collectors stay behind.
func repairRun(o run, carried []string) run {
	o.Charms = slices.DeleteFunc(slices.Clone(carried), func(c string) bool {
		return types.NormalizeCharm(c) == types.CharmUpdate
	})
	o.Cache, o.results, o.failures, o.narrowing = false, nil, nil, nil
	return o
}

// repair runs each writer under [repairRun]. A member it composes sees rw
// too.
func (m *Magus) repair(ctx context.Context, o run, carried []string, repairs []ciRepair) error {
	o = repairRun(o, carried)
	for _, r := range repairs {
		why := "it failed its check"
		if r.failure != r.writer {
			why = r.failure.Ref() + " failed beneath it"
		}
		o.out(m).EmitNotice(ctx, slog.LevelInfo, "", fmt.Sprintf("repairing %s under rw: %s", r.writer.Ref(), why))
		if err := m.runResolved(ctx, []types.Target{{Path: r.writer.Project, Name: r.writer.Target}}, o); err != nil {
			return fmt.Errorf("repairing %s under rw: %w", r.writer.Ref(), err)
		}
	}
	return nil
}

// repairedFiles are the changed paths a repair wrote, each with its digest
// in after. A repair wrote what its chains declare or a retried step gates.
// A path no longer dirty needs no commit.
func (m *Magus) repairedFiles(tree repairTree, changed []string, after diff.ContentSnap, loop *repairLoop) []types.RepairedFile {
	var writes []types.Glob
	for _, w := range loop.repairs {
		for _, n := range cache.DeclaredNodes(m.Get(w.Project), w.Target, m.Get) {
			writes = append(writes, n.Writes...)
		}
	}
	for _, d := range loop.drifted {
		if p := m.Get(d.Project); p != nil {
			for _, g := range p.AllOutputs() {
				writes = append(writes, g.Root(p.Path))
			}
		}
	}
	var out []types.RepairedFile
	for _, p := range changed {
		sum, dirty := after[p]
		rel, inside := tree.workspacePath(p)
		if !dirty || !inside {
			continue
		}
		if !slices.ContainsFunc(writes, func(g types.Glob) bool { return g.Match(rel) }) {
			continue
		}
		out = append(out, types.RepairedFile{Path: p, Digest: hex.EncodeToString(sum[:])})
	}
	slices.SortFunc(out, func(a, b types.RepairedFile) int { return cmp.Compare(a.Path, b.Path) })
	return out
}

// uncommittedRepair is the error a run whose repairs changed files ends
// with.
func uncommittedRepair(writers []types.TargetRef, files []types.RepairedFile) error {
	refs := make([]string, len(writers))
	for i, w := range writers {
		refs[i] = w.Ref()
	}
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = f.Path
	}
	return &types.UncommittedRepairError{
		Writers: slices.Clone(writers),
		Files:   files,
		Diagnostic: types.DiagnosticErrorf(types.UncommittedRepair,
			"ci repaired %s through %s: %s. Commit them and run ci again; an uncommitted repair gets no verdict",
			plural.Count(len(files), "file", "files"), strings.Join(refs, ", "), strings.Join(paths, ", ")),
	}
}

// UncommittedRepairs returns those of files, recorded from a ci run's
// [types.UncommittedRepairError], that drv lists dirty in the checkout
// holding dir and that still hold their recorded digest. A file since
// committed, discarded or edited further is not returned.
func UncommittedRepairs(ctx context.Context, drv types.VCSDriver, dir string, files []types.RepairedFile) ([]types.RepairedFile, error) {
	tree, err := newRepairTree(ctx, drv, dir)
	if err != nil {
		return nil, err
	}
	dirty, err := tree.dirty(ctx)
	if err != nil {
		return nil, err
	}
	var held []types.RepairedFile
	for _, f := range files {
		if !slices.Contains(dirty, f.Path) {
			continue
		}
		sum, err := tree.hash(f.Path)
		if err != nil {
			return nil, err
		}
		if hex.EncodeToString(sum[:]) == f.Digest {
			held = append(held, f)
		}
	}
	return held, nil
}

// repairTree is the checkout a repairing ci run compares before and after.
type repairTree struct {
	vcs  types.VCSDriver
	root string // the checkout's top level
	dir  string // the workspace root
	// prefix is dir relative to root in slash form, "." when they are one.
	prefix string
}

// repairCheckout resolves the checkout a repair is told apart in. why says
// why no repair can be made, "" when one can.
func (m *Magus) repairCheckout(ctx context.Context, o run) (repairTree, string, error) {
	if o.DryRun {
		return repairTree{}, "a dry run executes nothing", nil
	}
	res, err := vcs.Resolve(ctx, m.ws.Root, "", m.ws.VCSOptions)
	if err != nil {
		return repairTree{}, "", fmt.Errorf("resolving the VCS a ci repair is told apart in: %w", err)
	}
	if res.VCS == nil || res.Source == types.VCSSourceDefault {
		return repairTree{}, "no version control claims " + m.ws.Root, nil
	}
	tree, err := newRepairTree(ctx, res.VCS, m.ws.Root)
	return tree, "", err
}

func newRepairTree(ctx context.Context, drv types.VCSDriver, dir string) (repairTree, error) {
	root, err := drv.Root(ctx, dir)
	if err != nil {
		return repairTree{}, fmt.Errorf("reading the checkout root from %s for a ci repair: %w", drv.Name(), err)
	}
	// A driver reports its root with symlinks resolved, so both sides are
	// resolved before they are compared.
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return repairTree{}, fmt.Errorf("resolving the checkout root %s for a ci repair: %w", root, err)
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return repairTree{}, fmt.Errorf("resolving the workspace root %s for a ci repair: %w", dir, err)
	}
	rel, err := filepath.Rel(realRoot, realDir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return repairTree{}, fmt.Errorf("the workspace %s lies outside its checkout %s", dir, root)
	}
	return repairTree{vcs: drv, root: root, dir: dir, prefix: filepath.ToSlash(rel)}, nil
}

// workspacePath is p, relative to the checkout root, made relative to the
// workspace root. false means p lies outside the workspace.
func (t repairTree) workspacePath(p string) (string, bool) {
	if t.prefix == "." {
		return p, true
	}
	return strings.CutPrefix(p, t.prefix+"/")
}

// dirty lists the changed paths, relative to the checkout root.
func (t repairTree) dirty(ctx context.Context) ([]string, error) {
	paths, err := t.vcs.DirtyFiles(ctx, t.dir, nil)
	if err != nil {
		return nil, fmt.Errorf("listing the changed files for a ci repair: %w", err)
	}
	return paths, nil
}

// hash reads p literally, never through a glob, since a dirty path may hold
// glob characters. A missing path or a directory hashes as zero.
func (t repairTree) hash(p string) ([32]byte, error) {
	sum, err := hashTreeFile(filepath.Join(t.root, filepath.FromSlash(p)))
	if err != nil {
		return sum, fmt.Errorf("reading %s for a ci repair: %w", p, err)
	}
	return sum, nil
}

// snapshot hashes the tree's changed paths by content. An untracked
// directory's files are not seen.
func (t repairTree) snapshot(ctx context.Context) (diff.ContentSnap, error) {
	paths, err := t.dirty(ctx)
	if err != nil {
		return nil, err
	}
	snap := make(diff.ContentSnap, len(paths))
	for _, p := range paths {
		if snap[p], err = t.hash(p); err != nil {
			return nil, err
		}
	}
	return snap, nil
}

func hashTreeFile(path string) ([32]byte, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return [32]byte{}, nil
	}
	if err != nil {
		return [32]byte{}, err
	}
	defer func() { _ = f.Close() }() // opened read-only: a close error loses no bytes
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return [32]byte{}, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return [32]byte{}, err
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

// allProvided reports whether every project in the scope came from a workspace
// provider, which is the case where the no-ci hint must point at the provider
// spell rather than at a magusfile none of them have.
func allProvided(projects []*types.Project) bool {
	for _, p := range projects {
		if _, ok := p.Origin.Provider(); !ok {
			return false
		}
	}
	return true
}

// anyProjectDeclaresCI reports whether any project in scope declares a ci target.
// ci lives in the magusfile (composed via magus.needs), never in a spell, except
// for a provided project, which has no magusfile at all, so its bound spell's ci
// op is the only place ci can live. A magusfile project is checked by extracting
// its declared target nodes statically (the same AST extractor TargetGraph uses,
// never a raw text scan, so `ci` in a comment or string can't false-positive) and
// short-circuiting on the first ci found; a spell op named ci must NOT satisfy the
// anchor there, since the magusfile is the definition. The returned error is
// non-nil if a source couldn't be located, so a (false, err) result means "couldn't
// determine", not "definitely no ci"; the caller must not block on it.
func anyProjectDeclaresCI(projects []*types.Project) (bool, error) {
	var scanErr error
	for _, p := range projects {
		if _, ok := p.Origin.Provider(); ok {
			for _, s := range p.ResolvedSpells {
				if slices.Contains(s.Targets(), types.TargetCI) {
					return true, nil
				}
			}
			continue
		}
		srcs, err := interp.FindAll(p.Dir)
		if err != nil {
			scanErr = err
			continue
		}
		for _, src := range srcs {
			if src.Engine != "buzz" {
				continue
			}
			source := concatSource(src)
			for _, n := range describe.Extract(source) {
				// The extractor emits a node for every exported function (ctx-form
				// included) with names already normalized, so this matches the run
				// path's target-name resolution.
				if n.Name == types.TargetCI {
					return true, nil
				}
			}
		}
	}
	return false, scanErr
}

// RunAffected computes the VCS-diff target set and runs target on it.
//
// It is judged as Run is, once, as `magus affected <target>`, with ` --base <ref>` for
// WithBaseRef.
func (m *Magus) RunAffected(ctx context.Context, target string, opts ...RunOption) error {
	o := applyRunOptions(opts)
	ctx = o.observed(ctx)
	lines, err := affectedLine(target, o.BaseRef)
	if err != nil {
		return err
	}
	if err := m.judgeRun(ctx, o, lines); err != nil {
		return err
	}
	targets, source, fellBack, err := m.ExpandAffected(ctx, target, o.BaseRef)
	if err != nil {
		return err
	}
	if fellBack {
		// Selecting every project is the SAFE direction (magus would rather over-build
		// than let a gate pass having checked nothing), but a run that quietly reverts to
		// a full build while looking incremental is worth saying out loud. The commonest
		// cause is a CI checkout too shallow to contain the base ref; source carries the
		// underlying reason.
		//
		// This is for the NON-TERMINAL callers. `magus affected` already reveals it on a
		// terminal, because the scope line renders source ("projects: . (affected: cannot
		// compute affected set ...)"). RunAffected's real caller is the MCP run_affected
		// tool, where there is no scope line and an agent would otherwise be told only
		// that the run passed, with no way to know it had just built the whole workspace.
		o.out(m).EmitNotice(ctx, slog.LevelWarn, types.AffectedSetUncomputable, fmt.Sprintf(
			"affected: could not compute a changed-file set, so EVERY project was selected. "+
				"This runs a full build, not an incremental one. Reason: %s (see %s)",
			source, types.CodeURL(types.AffectedSetUncomputable)))
	}
	if len(targets) == 0 {
		return nil
	}
	return m.redactError(m.runResolved(ctx, targets, o))
}

// undeclaredCharms returns the active charms that no selected target declares,
// excluding magus's reserved built-in charms (write, cd); candidates for a
// soft typo warning.
func undeclaredCharms(active []string, declared map[string]struct{}) []string {
	var out []string
	for _, c := range active {
		if types.IsReservedCharm(c) {
			continue
		}
		if _, ok := declared[c]; !ok {
			out = append(out, c)
		}
	}
	return out
}

// checkUndeclaredCharms is the soft typo guard: it warns for an active charm no selected
// target declares, since a function target may still read one. A retired built-in name is
// the exception and fails the run, because nothing answers to it and the grant it asked
// for would silently not happen.
func checkUndeclaredCharms(ctx context.Context, active []string, declared map[string]struct{}) error {
	for _, c := range undeclaredCharms(active, declared) {
		if err := types.RenamedCharmError(c); err != nil {
			return err
		}
		slog.With(attr.Component("magus")).WarnContext(ctx, "charm not declared by any selected target (typo? a function target may still read it)", "charm", c)
	}
	return nil
}

// targetProjects resolves targets to projects via workspace lookup.
func (m *Magus) targetProjects(targets []types.Target) []*types.Project {
	out := make([]*types.Project, 0, len(targets))
	for _, t := range targets {
		if p := m.ws.Get(t.Path); p != nil {
			out = append(out, p)
		}
	}
	return out
}

// TargetHandler runs one target on one resolved project. It is the single executor
// seam the run pipeline schedules: the same handler serves both a real run and a dry
// run: types.WithTrace(ctx) switches it, so under a tracing context the effect
// boundary (proc/spawn.Exec, fs, net) records each op's intent and skips it instead of
// executing. One path, two modes: no separate dry-run executor, just a tracing
// context over this one contract. (The in-browser evaluator in internal/dry is a
// different thing: it takes raw source, never a resolved *Project, so it sits before
// this seam and cannot implement it; see that package's doc.)
type TargetHandler func(context.Context, *types.Project) error

// stage is one target to run across a project set.
type stage struct {
	target   string
	handler  TargetHandler
	projects []*types.Project
}

type targetInterceptorFunc func(context.Context, string, func(context.Context) error) error

func (f targetInterceptorFunc) InterceptTarget(ctx context.Context, name string, invoke func(context.Context) error) error {
	return f(ctx, name, invoke)
}

// forcesNoCache reports whether o requires bypassing the cache entirely: race
// diagnostics, and a narrowed op.
//
// Race diagnostics must always observe a genuine execution. Race diagnostics (watch:
// MGS4001/4002/4004 via raceRT.TrackProject; replay: MGS4003 via runReplay)
// both need one: a cache hit skips the body entirely, so raceRT never wraps
// it, and replay's "before" snapshot would come from a stale artifact instead
// of this run. NoCache (not just skip-replay) also keeps a --race run from
// ever snapshotting: its steps carry no race-specific cache key of their own,
// so a snapshot here would otherwise sit in the ordinary entry and satisfy a
// later, non-race run.
//
// A narrowed op runs less than its target declares, under the same key, so a snapshot
// of that run would satisfy a later whole one.
func forcesNoCache(o run) bool {
	return o.Race || o.RaceReplay || o.narrowing != nil
}

// targetOutputGlobs is target's ctx.writesFiles declaration rooted at the workspace, in
// declaration order, each glob rooted at the project it writes into.
func targetOutputGlobs(p *types.Project, target string) []types.Glob {
	refs := p.TargetOutputs[target]
	out := make([]types.Glob, len(refs))
	for i, ref := range refs {
		out[i] = ref.Rooted(p.Path)
	}
	return out
}

// foreignOutputs is the globs other targets declare with ctx.writesFiles that overlap
// outputs, target's inherited baseline: the part of the baseline this step must neither
// record nor restore. A member of target's ctx.needs chain is left out: its writes land
// inside this step's run, so this step's entry keeps recording and restoring them. A
// chain walked only in part (a step in a project that does not resolve) carves out
// nothing, since a member it missed would lose the writes this step's own run made.
func (m *Magus) foreignOutputs(p *types.Project, target string, outputs []types.Glob) []types.Glob {
	composed := map[types.TargetRef]bool{}
	partial := false
	lookup := func(path string) *types.Project {
		q := m.Get(path)
		partial = partial || q == nil
		return q
	}
	if err := types.WalkChain(p, target, lookup, func(v types.ChainVisit) error {
		composed[types.TargetRef{Project: v.Project.Path, Target: v.Target}] = true
		return nil
	}); err != nil || partial {
		return nil
	}
	var out []types.Glob
	for _, proj := range m.All() {
		for name := range proj.TargetOutputs {
			if composed[types.TargetRef{Project: proj.Path, Target: name}] {
				continue
			}
			for _, g := range targetOutputGlobs(proj, name) {
				if slices.ContainsFunc(outputs, func(o types.Glob) bool { return types.GlobsOverlap(o.Pattern, g.Pattern) }) {
					out = append(out, g)
				}
			}
		}
	}
	return types.CompactGlobs(out)
}

// reservedOpOutput is the symbol index when target is the op that writes it.
func (m *Magus) reservedOpOutput(p *types.Project, target string) (string, bool) {
	if indexesSymbols(p, target, m.cfg.Spells) {
		return symbols.IndexPath(m.CacheDir(), p.Path, target), true
	}
	return "", false
}

// keyInputs is what one target's own declarations put in its cache key.
type keyInputs struct {
	sources       []types.Glob
	ignoreDirs    []string
	envAllow      []string
	execOverrides []string
	observations  []string
}

// ownKeyInputs is target's key on p before the targets it needs add theirs.
func (m *Magus) ownKeyInputs(p *types.Project, target string) keyInputs {
	base := m.baseStep(p)
	sources := m.footprintBaseline(p, target, base.Sources)
	for _, s := range p.ResolvedSpells {
		// A malformed list matches nothing, as it did before it was parsed.
		if globs, err := types.ParseGlobs(s.TargetSources()[target]); err == nil {
			sources = append(sources, globs...)
		}
	}
	// Per-target inputs declared via ctx.readsFiles define the cache footprint whenever
	// present. Each InputRef carries its owning project, rooted by the same rule as
	// outputs.
	for _, ref := range p.TargetInputs[target] {
		sources = append(sources, ref.Rooted(p.Path))
	}
	// Per-target ctx.writesFiles(..., editsExistingSource: true) refs fold into Sources exactly as inputs do, and into
	// Outputs not at all. That asymmetry IS the feature: staying out of the output set
	// keeps the file off the snapshot/replay path and out of magus clean's reach, while
	// landing in the source set means editing the authored prose around a generated
	// region invalidates the target that maintains that region. Declared as an output
	// instead, the file was excluded from the source hash, so an edit to it could not
	// invalidate anything.
	for _, ref := range p.TargetUpdates[target] {
		sources = append(sources, ref.Rooted(p.Path))
	}
	// Each install keys itself (installStep).
	if len(findInstallOps(p, target)) > 0 {
		sources = nil
	}
	return keyInputs{
		sources:    sources,
		ignoreDirs: base.IgnoreDirs,
		// Names, not values: hashStep reads each variable's process value at hash time.
		// An op's own EnvKeys travel with it regardless of whether target's body declared
		// ctx.envInputs: the op knows its result depends on the variable (GOOS, say), the
		// author composing it may not. Folded against the accumulated set so a name already
		// present via ctx.envInputs, or shared by two composed ops, is not hashed twice.
		envAllow: appendMissing(slices.Clone(p.TargetEnvAllow[target]), targetDrivenEnvKeys(p, target)),
		// ctx.withEnv / ctx.withCwd overrides fold into the KEY, not the sources: they change what the
		// tool does without naming a file, so two runs differing only by a derived env must
		// not share an entry.
		execOverrides: slices.Clone(p.TargetExecOverrides[target]),
		// ctx.observes: an external fact the answer depends on, keyed so the target stays
		// cacheable rather than having to opt out with skip_cache.
		observations: slices.Clone(p.TargetObservations[target]),
	}
}

// footprintBaseline is a copy of the source set target on p starts from:
// baseline, unless the target or its indexer narrows it.
func (m *Magus) footprintBaseline(p *types.Project, target string, baseline []types.Glob) []types.Glob {
	sources := baseline
	// An explicit target footprint is an ownership boundary, not an extra safety
	// margin.  Keeping the project-wide baseline here made a target that declared
	// its exact inputs indistinguishable from one that had not: unrelated spell
	// claims still invalidated it.  Retain the magusfiles (they define the target)
	// and the target-specific spell inputs, then let the body state the rest.
	if len(p.TargetInputs[target]) > 0 {
		sources = magusfileGlobs(p.Path)
		if p.Path != "." {
			sources = append(sources, magusfileGlobs(".")...)
		}
	}
	// The symbol indexer reads its language's sources and nothing else the project
	// declares. Keyed on the whole project, a rewrite of installed skills under the root
	// project marked its Go index out of date when no symbol could have moved.
	// An indexing spell that declares no sources keeps the whole project, which is the
	// claim that can only over-invalidate.
	// Each indexing spell's op keys on its own spell's sources, so binding the buzz spell
	// beside go leaves the Go index's key where it was.
	if indexesSymbols(p, target, m.cfg.Spells) {
		if indexed := symbolIndexSources(p, target, m.cfg.Spells); len(indexed) > 0 {
			sources = slices.Concat(magusfileGlobs(p.Path), indexed)
			if p.Path != "." {
				sources = append(sources, magusfileGlobs(".")...)
			}
		}
	}
	return slices.Clone(sources)
}

// neededKeyInputs unions ownKeyInputs over target's ctx.needs closure, which
// is what the needed targets' keys hold (ADR 0032 section 7). resolved is
// false when a needed project is missing, so no key covers it.
func (m *Magus) neededKeyInputs(p *types.Project, target string) (needed keyInputs, resolved bool) {
	resolved = true
	lookup := func(path string) *types.Project {
		q := m.Get(path)
		resolved = resolved && q != nil
		return q
	}
	err := types.WalkChain(p, target, lookup, func(v types.ChainVisit) error {
		if v.Depth == 0 {
			return nil
		}
		// A skip_cache member folds too: its declared inputs are still what it
		// reads. Its artifact enters through types.ChainSkipCacheOutputs.
		in := m.ownKeyInputs(v.Project, v.Target)
		needed.sources = append(needed.sources, in.sources...)
		needed.ignoreDirs = appendMissing(needed.ignoreDirs, in.ignoreDirs)
		needed.envAllow = appendMissing(needed.envAllow, in.envAllow)
		needed.execOverrides = appendMissing(needed.execOverrides, in.execOverrides)
		needed.observations = appendMissing(needed.observations, in.observations)
		return nil
	})
	return needed, resolved && err == nil
}

// appendMissing appends each of add that dst lacks. The key hashes a
// repeated line twice, so a shared name must enter once.
func appendMissing(dst, add []string) []string {
	for _, s := range add {
		if !slices.Contains(dst, s) {
			dst = append(dst, s)
		}
	}
	return dst
}

// claimDeclaredWrites gives step what the undeclared-write check (MGS4011) skips: every
// declared output, the nested projects' dirs and the paths a declaration other than
// ctx.writesFiles claims. Run it before step.Outputs narrows to one target's.
func (m *Magus) claimDeclaredWrites(step *cache.Step, p *types.Project) {
	// Every project's outputs, not just this one's. The reason is the reason OwnedOutputs
	// already spans every target rather than the running one (a chained target's writes land
	// inside this step's window), and a workspace target does the same across projects: `ci` at
	// the root runs another project's generate, so that project's output is written inside this
	// window too. A file some project declares as an output is generated by definition, which is
	// what MGS4007 exists NOT to report.
	owned := slices.Concat(step.OwnedOutputs, step.Outputs)
	for _, proj := range m.All() {
		if proj.Path != p.Path && (p.Path == "." || strings.HasPrefix(proj.Path, p.Path+"/")) {
			step.NestedDirs = append(step.NestedDirs, proj.Path)
		}
		for _, name := range slices.Sorted(maps.Keys(proj.TargetOutputs)) {
			owned = append(owned, targetOutputGlobs(proj, name)...)
		}
	}
	step.OwnedOutputs = types.CompactGlobs(owned)
	// Every spell's caches, relinked binary and product path, since a chained
	// target writes inside this window too. With no home dir, MGS4011 names
	// cache writes.
	home, homeErr := os.UserHomeDir()
	seen := map[string]bool{}
	for _, proj := range m.All() {
		for _, pol := range proj.TargetPolicies {
			for _, binary := range []string{pol.Relinks, pol.Product} {
				if binary != "" {
					step.WritePaths = append(step.WritePaths, filepath.Join(step.WorkspaceRoot, filepath.FromSlash(binary)))
				}
			}
		}
		for _, s := range proj.ResolvedSpells {
			sb := s.Sandbox()
			if homeErr != nil || sb == nil || seen[s.Name()] {
				continue
			}
			seen[s.Name()] = true
			step.WritePaths = slices.AppendSeq(step.WritePaths, maps.Values(sandbox.CacheDirs(*sb, os.Environ(), home)))
		}
	}
	slices.Sort(step.WritePaths)
	step.WritePaths = slices.Compact(step.WritePaths)
}

// buildStep assembles the cache.Step for running target on p. Its key
// carries the keys of the targets it needs (neededKeyInputs).
func (m *Magus) buildStep(p *types.Project, target string) cache.Step {
	step := m.baseStep(p)
	step.Target = target
	own := m.ownKeyInputs(p, target)
	needed, resolved := m.neededKeyInputs(p, target)
	m.claimDeclaredWrites(&step, p)
	// ctx.writesFiles completes the same ownership boundary for replay: once a target
	// names its own artifacts, do not inherit every project or spell output into
	// its snapshot. Otherwise an unrelated target can restore a stale tree merely
	// because it shares the project.
	if len(p.TargetOutputs[target]) > 0 {
		step.Outputs = nil
		step.RequiredOutputs = nil
		// The target named its own artifacts, so producing none of them is a real error and
		// snapshot should say so. Absent this, step.Outputs is the project/spell BASELINE,
		// which a check-only target never produces; see OutputsDeclared.
		step.OutputsDeclared = true
		step.VerifyOutputs = m.driftGateTargets[types.TargetRef{Project: p.Path, Target: target}]
	} else if len(step.Outputs) > 0 && slices.Contains(p.MagusfileTargets, target) {
		// Only a magusfile target is carved: a spell op run on its own (buf::buf-generate)
		// inherits the globs its spell says it provides, and may be the one writing them.
		step.ForeignOutputs = m.foreignOutputs(p, target, step.Outputs)
	}
	// A reserved op's product is its one output, so a fresh checkout
	// replays it. Outside the workspace it is a stamp instead.
	if out, ok := m.reservedOpOutput(p, target); ok {
		step.Outputs, step.RequiredOutputs, step.ForeignOutputs = nil, nil, nil
		if rel, err := filepath.Rel(step.WorkspaceRoot, out); err == nil && filepath.IsLocal(rel) {
			step.Outputs = []types.Glob{{Pattern: filepath.ToSlash(rel)}}
			step.OutputsDeclared = true
		} else {
			step.Stamps = append(step.Stamps, out)
		}
	}
	// Which host facts key this step. Workspace-wide today: a per-target override is a
	// narrower claim, and there is no evidence yet that anyone needs one axis on for
	// one target and off for another within the same workspace.
	// Workspace answer, then the target's override when it made one. A target that
	// says nothing inherits, which is what every target did before overrides existed.
	step.IncludeOS = m.cfg.Cache.IncludeOS()
	step.IncludeArch = m.cfg.Cache.IncludeArch()
	if pol, ok := p.TargetPolicies[target]; ok {
		if pol.IncludeOS != nil {
			step.IncludeOS = *pol.IncludeOS
		}
		if pol.IncludeArch != nil {
			step.IncludeArch = *pol.IncludeArch
		}
	}
	step.ExecOverrides = appendMissing(own.execOverrides, needed.execOverrides)
	step.EnvAllow = appendMissing(own.envAllow, needed.envAllow)
	step.Observations = appendMissing(own.observations, needed.observations)
	step.IgnoreDirs = appendMissing(step.IgnoreDirs, needed.ignoreDirs)
	if m.binaryAnswerTargets[types.TargetRef{Project: p.Path, Target: target}] {
		step.Catalogs = answerCatalogs()
	}
	updates := make([]types.Glob, 0, len(p.TargetUpdates[target]))
	for _, ref := range p.TargetUpdates[target] {
		updates = append(updates, ref.Rooted(p.Path))
	}
	// A replay of this step would skip every composed skip_cache target, so key on
	// their artifacts instead; see types.ChainSkipCacheOutputs.
	step.Sources = types.CompactGlobs(slices.Concat(own.sources,
		types.ChainSkipCacheOutputs(p, target, m.Get), needed.sources))
	// Also on its own: once folded into Sources the glob can no longer answer "was this
	// edit declared", which is what MGS4007 asks.
	//
	// A composed target's declared in-place edit lands inside this step's window, the
	// same way OwnedOutputs already covers a chained target's outputs. Updates only,
	// not Sources: the constituent's own step keys the file, and the check just needs
	// to know the edit was declared.
	step.Updates = types.CompactGlobs(slices.Concat(step.Updates, updates, types.ChainUpdates(p, target, m.Get)))
	foldOpEdits(&step, p, target, "")
	outputs := targetOutputGlobs(p, target)
	step.Outputs = types.CompactGlobs(slices.Concat(step.Outputs, outputs))
	for i, ref := range p.TargetOutputs[target] {
		// A cross-project output must actually be produced, so it is required rather
		// than best-effort. Another project's build order hangs off it: the owner runs
		// after this target specifically to see the finished bytes. If the write silently
		// produced nothing, the snapshot's "did ANY glob match" check would still pass on
		// this target's own outputs, the manifest would omit the file, and every later
		// cache hit would replay a partial output set into someone else's tree.
		if ref.Project == "" || ref.Project == p.Path {
			continue
		}
		step.RequiredOutputs = types.CompactGlobs(append(step.RequiredOutputs, outputs[i]))
	}
	// A folded edge orders only the target its ctx.needs names, not this one.
	step.DependsOn = slices.DeleteFunc(slices.Clone(p.DependsOn), func(dep string) bool {
		return slices.Contains(m.foldedEdges[p.Path], dep)
	})
	// A service op is a long-running process: it must never be cached, or a re-run
	// would replay a completed-target result instead of restarting the process. This
	// is inherent (not an author opt-in), so OR it into the explicit SkipCache policy.
	// A key missing a needed target's inputs could replay a stale pass.
	step.NoCache = alwaysRuns(p, target) || !resolved
	if !step.NoCache {
		step.BeforeKey = types.BeforeKey(p, target, m.Get)
	}
	// Resolve the two spellings of the same claim into the one number the limiter
	// understands. A target declaring memory_mb holds however many slots that memory
	// is worth on THIS host, so an 8GB suite throttles peers on a 16GB runner and
	// barely registers on a 64GB workstation, without the magusfile naming either.
	// Both halves of admission read the SAME figure. Slots throttle peers
	// inside this process; the machine budget arbitrates the host.
	//
	// The declarations as written. A run re-sizes them from its measured runs once it
	// knows its own shape (executeStages).
	m.sizeClaim(context.Background(), &step, p, target, nil)
	// A step that only runs installs dispatches each spell's install, and each keys
	// itself (installStep). Keyed here on the project baseline, a hit would skip the stamp
	// check that notices a deleted tree.
	//
	// Nor does it wait on the installs of the projects p depends on: a package manager
	// reads a dependency project's manifest, never its installed tree, so each install
	// level the scheduler walked was pure latency.
	if len(findInstallOps(p, target)) > 0 {
		step.Sources, step.Outputs, step.RequiredOutputs, step.BeforeKey = nil, nil, nil, nil
		step.DependsOn = nil
	}
	return step
}

// composedRunner runs the targets one run's steps compose, each at most once, through the
// run's TargetRuns: the skip_cache members a step's key reads, before that key, and the
// members an uncached composer's ctx.needs reaches, as cache steps of their own.
//
// skip_cache members run before the composer's key for two reasons: a cache hit never
// executes the body that would run them, and types.ChainSkipCacheOutputs puts each one's
// artifact in that key, so a member left for the body would rewrite a key input after the
// key was taken.
type composedRunner struct {
	m            *Magus
	runs         *cache.TargetRuns
	newStep      func(*types.Project, string) (cache.Step, error)
	sizeClaims   *claimSizer
	skipReplay   bool
	forceNoCache bool
	cacheOpts    []cache.RunOption
}

// beforeKey runs s's BeforeKey targets, the way RunAll does for a step it schedules; a
// member reached through an interceptor is run with RunAside, which does not.
func (r *composedRunner) beforeKey(ctx context.Context, s cache.Step) error {
	if s.NoCache {
		return nil // nothing is keyed, and the body runs the chain
	}
	for _, ref := range s.BeforeKey {
		if err := r.runSkipCache(ctx, ref); err != nil {
			return err
		}
	}
	return nil
}

// runSkipCache runs one skip_cache member before a key that reads it, or waits on whoever
// reached it first. As RunAll's target runner it runs after the step's upstreams finish
// and holds no slot of its composer's. cache.RunAside gives it the output, journal entry,
// machine claim and inflight record of a directly invoked target.
func (r *composedRunner) runSkipCache(ctx context.Context, ref types.TargetRef) error {
	owner := r.m.Get(ref.Project)
	if owner == nil {
		return nil
	}
	return r.runs.Once(ctx, ref, func() error {
		// No ExtraArgs and no Spell: `--` args and a spell::op filter belong to the target
		// the user named, the same boundary runBuzzDependencies draws for a dependency.
		handler := r.m.targetHandler(ref.Target)
		step, err := r.newStep(owner, ref.Target)
		if err != nil {
			return err
		}
		_, err = r.m.cache.RunAside(ctx, step, func(ctx context.Context) error {
			ctx = buzz.WithTargetRuns(ctx, buzz.NewTargetRuns(r.runs.Passed(owner.Path)...))
			return handler(buzz.WithTargetInterceptor(ctx, r.interceptor(owner)), owner)
		}, r.cacheOpts...)
		return err
	})
}

// runKeyedStep runs a step its caller keyed (a reader freshening the index it is about to
// read) inside this run: once per invocation through TargetRuns, cached through RunAside,
// and under the locks this run holds. The caller is a target body holding a slot, so the
// slot is yielded for the step's own admission, as a pool dispatch does.
func (r *composedRunner) runKeyedStep(ctx context.Context, p *types.Project, step cache.Step) error {
	run := func() error {
		return r.runs.Once(ctx, types.TargetRef{Project: p.Path, Target: step.Target}, func() error {
			handler := r.m.targetHandler(step.Target)
			_, err := r.m.cache.RunAside(budget.WithoutSlotHeld(ctx), step, func(ctx context.Context) error {
				ctx = buzz.WithTargetRuns(ctx, buzz.NewTargetRuns(r.runs.Passed(p.Path)...))
				// The caller's args are not this step's.
				ctx = project.WithExtraArgs(ctx, step.ExtraArgs)
				return handler(r.withBodyInterceptor(ctx, p, step), p)
			}, r.cacheOpts...)
			return err
		})
	}
	lim := cache.LimiterFromContext(ctx)
	if lim == nil || !budget.SlotHeld(ctx) {
		return run()
	}
	return lim.Yield(ctx, run)
}

// interceptor is the one an uncached composer in p runs its body under. Each same-project
// ctx.needs member it reaches becomes an independently admitted cache step: GopherBuzz
// resolves the branch and glob, claims the body's TargetRuns, then delegates here.
func (r *composedRunner) interceptor(p *types.Project) targetInterceptorFunc {
	return func(memberCtx context.Context, name string, invoke func(context.Context) error) error {
		// The member is dispatched once and awaited by every composer that needs it, so it
		// runs under the scheduled unit rather than under whichever composer asked first; see
		// cache.SharedStepContext for the ceiling this stops from leaking sideways.
		memberCtx = cache.SharedStepContext(memberCtx)
		member, err := r.newStep(p, name)
		if err != nil {
			return err
		}
		member.SkipReplay = r.skipReplay
		member.NoCache = member.NoCache || r.forceNoCache
		return runOnce(memberCtx, r.runs, types.TargetRef{Project: p.Path, Target: name}, func() error {
			if err := r.beforeKey(memberCtx, member); err != nil {
				return err
			}
			// The member's body shares the composer's record, seeded when its step began;
			// without the members just run, it would run them again inline.
			if body := buzz.TargetRunsFromContext(memberCtx); body != nil {
				body.MarkDone(r.runs.Passed(p.Path)...)
			}
			res, err := r.m.cache.RunAside(memberCtx, member, func(workerCtx context.Context) error {
				if !member.NoCache {
					// A cacheable member is now the lexical cache boundary: its own needs
					// calls stay inline on a miss and take claims, not entries.
					workerCtx = r.withBodyInterceptor(workerCtx, p, member)
				}
				return invoke(workerCtx)
			}, r.cacheOpts...)
			return cache.WrapNeedFailure(err, cache.NeedMember{Target: name, Ref: res.Ref})
		})
	}
}

// inlineClaimer is the interceptor a cacheable body in p runs its ctx.needs
// members under. Each runs inline and uncached, claiming for itself while
// its composer's claim is lent. It records no output: a failure names the
// member without a ref.
func (r *composedRunner) inlineClaimer(p *types.Project) targetInterceptorFunc {
	return func(ctx context.Context, name string, invoke func(context.Context) error) error {
		member := r.m.inlineStep(p, name, r.sizeClaims)
		member.Under, _ = ctx.Value(composerKey{}).(string)
		ref := types.TargetRef{Project: p.Path, Target: name}
		// A member this run already reached, as a step or inline, is waited on.
		// The wait holds nothing: the composer lent its claim and slots.
		return runOnce(ctx, r.runs, ref, func() error {
			err := r.m.cache.RunInline(ctx, member, func(ctx context.Context) error {
				return recordInline(underComposer(ctx, member), p, name, invoke)
			}, r.cacheOpts...)
			return cache.WrapNeedFailure(err, cache.NeedMember{Target: memberName(member.Under, ref)})
		})
	}
}

// memberName is how the composer whose ref is composer names its member ref.
// A member in the composer's own project goes by its target alone.
func memberName(composer string, ref types.TargetRef) string {
	if project, _, ok := strings.Cut(composer, ":"); ok && project == ref.Project {
		return ref.Target
	}
	return ref.Ref()
}

// runOnce runs body unless another path of this run reached ref first.
// Then it waits on that run with ctx's claim and slots lent. A wait ctx
// ends names ref, since a bare context.Canceled names nothing.
func runOnce(ctx context.Context, runs *cache.TargetRuns, ref types.TargetRef, body func() error) (err error) {
	run, first := runs.TryRun(ref)
	if !first {
		return cache.LendMachineClaim(ctx, func(ctx context.Context) error {
			err := run.Wait(ctx)
			if err != nil && ctx.Err() != nil {
				return fmt.Errorf("waiting on %s, which another path of this run reached first: %w", ref.Ref(), err)
			}
			return err
		})
	}
	defer func() {
		if p := recover(); p != nil {
			run.Complete(fmt.Errorf("%s panicked: %v", ref.Ref(), p))
			panic(p)
		}
		run.Complete(err)
	}()
	return body()
}

// composerKey carries the ref of the body a ctx.needs member runs under.
type composerKey struct{}

func underComposer(ctx context.Context, s cache.Step) context.Context {
	ref := types.TargetRef{Project: s.ProjectPath, Target: s.Target}.Ref()
	return context.WithValue(ctx, composerKey{}, ref)
}

// withBodyInterceptor is ctx for step's body in p: an uncached body's members
// become steps of their own, a cached one's claim inline.
func (r *composedRunner) withBodyInterceptor(ctx context.Context, p *types.Project, step cache.Step) context.Context {
	ctx = underComposer(ctx, step)
	if step.NoCache {
		return buzz.WithTargetInterceptor(ctx, r.interceptor(p))
	}
	return buzz.WithTargetInterceptor(ctx, r.inlineClaimer(p))
}

// inlineStep is the step an inline member claims as: its own declaration or
// measured peak, never its composer's. A member that has neither says so.
func (m *Magus) inlineStep(p *types.Project, name string, size *claimSizer) cache.Step {
	step := m.buildStep(p, name)
	if size != nil {
		// A policy is pure compute over its measures, so it needs no caller's cancellation.
		m.sizeClaim(context.Background(), &step, p, name, size)
	}
	if step.MemoryMB <= 0 && step.MemorySizing.Fallback == "" {
		step.MemorySizing.Fallback = name + ": unmeasured inline member; claims no memory"
	}
	return step
}

// ComputeTargetKey computes target's live cache key and the pre-hash key inputs behind
// it for the project at projectPath, without executing anything. The step is keyed
// exactly as a run with these charms would key it (spell claims, tool versions and
// the env allowlist all included), so the returned key equals the one a real run
// mints, and PortableRef of it equals the ref that run would print. Args after `--` key
// it when ctx carries them (project.WithExtraArgs), as they key a run. It is the live
// half of the works-on-my-machine diff: `describe target --cache` compares these lines against
// the set stored behind a ref. Returns types.ErrNoCache on an Inspect workspace.
func (m *Magus) ComputeTargetKey(ctx context.Context, projectPath, target string, charms []string) (key string, lines []string, err error) {
	return m.computeTargetKey(ctx, projectPath, target, charms, nil)
}

// sweepReuse bundles the two sweep-scoped reuses computeTargetKey accepts: an
// optional cache.SourceOnce (passed to cache.StepKeyWithSources) and an optional
// pre-resolved tool-version map keyed by project path. IdentifyRef is the only
// caller that supplies one, and it always supplies both together, since its sweep
// keys every candidate target under every charm variant against the SAME
// workspace tree; see cache.SourceOnce's doc for why that is safe here and
// nowhere a target actually runs. Bundling them into one type makes "always both
// or neither" a fact of the signature instead of a doc-comment promise.
type sweepReuse struct {
	sources      *cache.SourceOnce
	toolVersions map[string][]string
}

// computeTargetKey is ComputeTargetKey with an optional sweepReuse threaded in.
// ComputeTargetKey passes nil, so its public behavior is unchanged.
//
// The tool-version map matters more than it looks: toolVersionsByProject keeps probes
// only WITHIN one call, and each probe SPAWNS A SUBPROCESS (`go version`, `pnpm
// --version`, ...). Resolving per target made the sweep re-probe every spell of
// every project once per target, which was the sweep's dominant cost: wall clock
// far exceeding CPU because the process was waiting on child processes, not
// computing.
func (m *Magus) computeTargetKey(ctx context.Context, projectPath, target string, charms []string, reuse *sweepReuse) (key string, lines []string, err error) {
	if m.cache == nil {
		return "", nil, types.ErrNoCache
	}
	p := m.Get(projectPath)
	if p == nil {
		return "", nil, fmt.Errorf("magus: compute target key: unknown project %q", projectPath)
	}
	step, err := m.targetStep(ctx, p, target, charms, reuse)
	if err != nil {
		return "", nil, err
	}
	var sources *cache.SourceOnce
	if reuse != nil {
		sources = reuse.sources
	}
	return m.cache.StepKeyWithSources(ctx, &step, sources)
}

// targetStep is the step a run of target on p with charms mints, keyed as the
// run scheduler keys it. reuse, when set, supplies the tool versions.
func (m *Magus) targetStep(ctx context.Context, p *types.Project, target string, charms []string, reuse *sweepReuse) (cache.Step, error) {
	var toolVersions map[string][]string
	if reuse != nil {
		toolVersions = reuse.toolVersions
	}
	if toolVersions == nil && keysTools(p, target) {
		var err error
		if toolVersions, err = m.toolVersionsByProject(ctx, []*types.Project{p}); err != nil {
			return cache.Step{}, err
		}
	}
	// Not part of sweepReuse: an observation probe runs only for a project whose
	// spells declare one, so the sweep's re-probe cost the version probes avoid does
	// not arise. Keyed the same as a run so `describe target --cache` mints the same key.
	observations := m.probeObservations(ctx, []*types.Project{p},
		map[string]map[string]bool{p.Path: targetDrivenBins(p, target)})
	step := m.buildStep(p, target)
	m.applyArgs(&step, p, target, project.ExtraArgs(ctx))
	var keyTools []string
	if keysTools(p, target) {
		keyTools = toolVersions[p.Path]
	}
	applyRunKeying(&step, p, m.cfg.Spells, keyTools, observationsForTarget(p, target, observations[p.Path]), charms)
	step.UnreadCharms = m.unreadCharms(p, target, step.Charms)
	return step, nil
}

// keysTools reports whether target's step on p keys on tool versions. A step that always
// runs never replays, so a toolchain in its key would describe nothing, and the probe can
// cost more than the step: `pnpm exec tsc --version` is ~400ms. A step that only runs
// installs keys on nothing, and each install keys on its own tools (installStep).
func keysTools(p *types.Project, target string) bool {
	return !alwaysRuns(p, target)
}

// alwaysRuns reports whether target's step on p is never replayed or snapshotted: an
// author's skip_cache, a service, or a step that only runs installs.
func alwaysRuns(p *types.Project, target string) bool {
	return p.TargetPolicies[target].SkipCache || servesTarget(p.ResolvedSpells, target) || len(findInstallOps(p, target)) > 0
}

// unreadCharms returns the charms no target in target's chain reads.
// Its key leaves them out, so generate and generate:gha share an entry.
// The walk is static: a charm read through a variable or another
// file's helper counts as unread.
func (m *Magus) unreadCharms(p *types.Project, target string, charms []string) []string {
	var unread []string
	for _, c := range charms {
		if !m.chainReadsCharm(p, target, c) {
			unread = append(unread, c)
		}
	}
	return unread
}

// chainReadsCharm reports whether target or any target its ctx.needs closure reaches
// readsCharm: whether charm can change the work the step does, and so its peak.
func (m *Magus) chainReadsCharm(p *types.Project, target, charm string) bool {
	found := errors.New("reads the charm")
	err := types.WalkChain(p, target, m.Get, func(v types.ChainVisit) error {
		if m.readsCharm(v.Project, v.Target, charm) {
			return found
		}
		return nil
	})
	return errors.Is(err, found)
}

// readsCharm reports whether target's own body or ops on p can behave differently under
// charm. docs/concepts/cache.md lists what counts.
func (m *Magus) readsCharm(p *types.Project, target, charm string) bool {
	if len(p.TargetUpdates[target]) > 0 {
		return true
	}
	if slices.Contains(m.charmReads[types.TargetRef{Project: p.Path, Target: target}], charm) {
		return true
	}
	opReads := func(op spells.Op) bool {
		if op.Bin == "" {
			return true
		}
		for name := range op.Charms {
			if types.NormalizeCharm(name) == charm {
				return true
			}
		}
		return false
	}
	for _, use := range p.TargetSpellOps[target] {
		i := slices.IndexFunc(p.ResolvedSpells, func(s *spells.Spell) bool { return s.Name() == use.Spell })
		if i < 0 {
			return true
		}
		for _, name := range use.Ops {
			if op, ok := p.ResolvedSpells[i].Op(name); !ok || opReads(op) {
				return true
			}
		}
	}
	for _, s := range p.ResolvedSpells {
		if op, ok := s.Op(target); ok && opReads(op) {
			return true
		}
	}
	return false
}

// applyRunKeying stamps the key-relevant fields the RUN SCHEDULER adds on top of
// buildStep: resolved tool versions and the active charm set (sorted and deduped, so
// charm order never forks a key). Both the scheduler and ComputeTargetKey go through
// it, so `describe target --cache` cannot silently drift from the key a real run
// mints when a new key-relevant field is added here.
//
// A symbol indexer op of p keys on no tool versions, whatever the caller passes: the
// indexer is its own binary, keyed through the observation its spell declares for it, and
// of the spell's other tools only those the indexer declares it uses (go for scip-go,
// never golangci-lint or tsc) key it, through observationsForTarget.
func applyRunKeying(step *cache.Step, p *types.Project, cfg config.SpellsConfig, toolVersions, observations, charms []string) {
	if indexesSymbols(p, step.Target, cfg) {
		toolVersions = nil
	}
	step.ToolVersions = toolVersions
	// Appended, not assigned: buildStep already put the target's ctx.observes lines
	// here, and a probed observation is the same input class from the other source.
	step.Observations = append(step.Observations, observations...)
	ck := slices.Clone(charms)
	slices.Sort(ck)
	step.Charms = slices.Compact(ck)
	// Under rw the gate writes its outputs rather than comparing them, so a hit restoring
	// them over stale ones is the answer that run would give.
	if slices.Contains(step.Charms, types.CharmReadWrite) {
		step.VerifyOutputs = false
	}
}

// outputWatchDirs are the base directories the race detector watches for one target: the
// same declared outputs outputGlobsByRoot resolves, widened to the directories containing
// them.
//
// A projection of that function rather than a second resolution. Both used to walk
// p.TargetOutputs themselves, including the same owner-root branch, which is exactly the
// duplication that lets two views disagree about which root a cross-project glob belongs to.
//
// Wide is right HERE and only here: the race detector asks "what got written", so it must see
// paths no glob claimed. The replay asks "did the declared outputs change", so it filters;
// see diff.HashContent.
func outputWatchDirs(ws *types.Workspace, p *types.Project, target string) []string {
	sets := outputGlobsByRoot(ws, p, target)
	dirs := make([]string, 0, len(sets))
	for _, set := range sets {
		patterns := make([]string, len(set.Globs))
		for i, g := range set.Globs {
			patterns[i] = g.Pattern
		}
		dirs = append(dirs, diff.GlobBaseDirs(set.Root, patterns)...)
	}
	slices.Sort(dirs)
	return slices.Compact(dirs)
}

// outputGlobsByRoot groups a target's declared outputs by the root each glob is relative to.
// Globs stay relative; see diff.OutputGlobs.
//
// It REPLACES rather than unions, mirroring buildStep: a target that named its own artifacts
// does not inherit the project or spell baseline, because an unrelated target can otherwise
// restore a stale tree merely because it shares the project. Unioning here made the replay
// compare a wider set than the cache snapshots, for exactly the targets that did the work of
// declaring ctx.writesFiles.
func outputGlobsByRoot(ws *types.Workspace, p *types.Project, target string) []diff.OutputGlobs {
	byRoot := map[string][]types.Glob{}
	if refs := p.TargetOutputs[target]; len(refs) > 0 {
		for _, ref := range refs {
			// A cross-project glob is relative to the tree it writes into.
			root := p.Dir
			if ref.Project != "" && ref.Project != p.Path {
				owner := ws.Get(ref.Project)
				if owner == nil {
					continue
				}
				root = owner.Dir
			}
			byRoot[root] = append(byRoot[root], types.Glob{Pattern: ref.Glob, Except: ref.Except})
		}
	} else if len(p.Outputs) > 0 {
		byRoot[p.Dir] = slices.Clone(p.Outputs)
	}
	sets := make([]diff.OutputGlobs, 0, len(byRoot))
	for root, globs := range byRoot {
		sets = append(sets, diff.OutputGlobs{Root: root, Globs: types.CompactGlobs(globs), Nested: ws.NestedDirs(root)})
	}
	slices.SortFunc(sets, func(a, b diff.OutputGlobs) int { return strings.Compare(a.Root, b.Root) })
	return sets
}

// formatOutputGlobs renders the declared globs for an error message. Root-qualified only
// when more than one root is involved, since the single-root case is the project the error
// already names.
func formatOutputGlobs(sets []diff.OutputGlobs) string {
	var parts []string
	for _, s := range sets {
		for _, g := range s.Globs {
			if len(sets) == 1 {
				parts = append(parts, g.String())
				continue
			}
			parts = append(parts, filepath.Join(s.Root, g.String()))
		}
	}
	return strings.Join(parts, ", ")
}

// servesTarget reports whether target is backed by a service op in any of the
// project's resolved spells.
func servesTarget(spells []*spells.Spell, target string) bool {
	for _, s := range spells {
		if s.IsServiceTarget(target) {
			return true
		}
	}
	return false
}

// anyRetryOnVolatile reports whether any of projects opted target into retries.
//
// An upper bound, and only ever used as one: it decides whether the run pays for the
// affected pass a retry decision needs, never whether a given target may retry. That
// question is answered per (project, target) at the invocation, because a run that
// selects one opted-in target and twenty others must retry exactly the one.
//
// It scans every project rather than stopping at the first that declares ANY policy
// for the target, which is what the helper it replaced did: a project declaring
// `test: {slots: 4}` shadowed a sibling's retry opt-in and switched the pass off.
func anyRetryOnVolatile(projects []*types.Project, target string) bool {
	for _, p := range projects {
		if p.TargetPolicies[target].RetryOnVolatile {
			return true
		}
	}
	return false
}

// toolVersionMode resolves the cache tool-version policy from v, the value of
// MAGUS_CACHE_TOOL_VERSION.
func toolVersionMode(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "off":
		return "off"
	case "workspace":
		return "workspace"
	default:
		return "project"
	}
}

// CurrentRevision resolves the workspace's active VCS revision (full hash) and dirty
// state, collapsing BOTH a resolution error and no VCS into ("", false).
//
// That differs from gateDrift, which treats a vcs.Resolve error as a hard failure, and it
// is correct here because this is provenance metadata rather than a drift gate: a target
// with nothing to gate never asked to have its VCS state checked, so a missing revision is
// "unknown", never a reason to fail the caller.
//
// executeStages resolves it ONCE per invocation and copies it onto every step, as
// toolVersionsByProject does: probing per target would spawn a VCS subprocess per step.
// The revision and dirty returns are types.VCSMeta's ID and IsDirty. ("Hash" is git's word
// alone: hg reports a node, jj a commit id, which is why the field is named ID.)
func (m *Magus) CurrentRevision(ctx context.Context) (name, revision string, dirty bool) {
	res, err := vcs.Resolve(ctx, m.ws.Root, "", m.ws.VCSOptions)
	if err != nil || res.VCS == nil {
		return "", "", false
	}
	meta, err := res.VCS.Metadata(ctx, m.ws.Root)
	if err != nil {
		return "", "", false
	}
	// The provider name rides along because a hash does not identify its own kind,
	// and resolving it a second time would spawn another VCS subprocess.
	return res.Name, meta.ID, meta.IsDirty
}

// resolveToolWindow is the version window p holds tool to: its own bound intersected with
// what spell s requires. Zero means nothing constrains the tool.
func resolveToolWindow(p *types.Project, s *spells.Spell, tool string) spells.VersionBounds {
	t, _ := s.Tool(tool)
	return t.Supported.Intersect(p.ToolBounds[tool])
}

// hasToolWindow reports whether p's spell named spell constrains tool to a window.
func hasToolWindow(p *types.Project, spell, tool string) bool {
	for _, s := range p.ResolvedSpells {
		if s.Name() == spell && !resolveToolWindow(p, s, tool).IsZero() {
			return true
		}
	}
	return false
}

// checkToolWindows fails the run when a probed tool falls outside the window its project
// declares, intersected with what the declaring spell requires.
//
// It reports EVERY violation rather than the first: a run stopped by a toolchain mismatch
// usually has more than one tool to fix, and finding them one rebuild at a time is the
// experience the version window exists to replace.
//
// A tool with no recorded version is skipped, never failed. That covers an absent binary,
// output carrying no version, and the case where tool-version probing is switched off
// entirely: magus cannot compare what it did not read, and "could not check" must never
// render as a violation.
func checkToolWindows(projects []*types.Project, versions map[string]string) error {
	var violations []string
	// One error carries one code, so a mixed batch has to choose: too-old always wins.
	// Recorded as violations are found, not recovered from the formatted message:
	// sniffing the sorted text for "older than" made the code turn on which PROJECT NAME
	// sorted first.
	sawOld, sawNew := false, false
	for _, p := range projects {
		for _, s := range p.ResolvedSpells {
			for _, tool := range s.ToolNames() {
				window := resolveToolWindow(p, s, tool)
				if window.IsZero() {
					continue
				}
				version, seen := versions[fmt.Sprintf("%s\x00%s\x00%s", p.Path, s.Name(), tool)]
				if !seen {
					continue
				}
				switch window.Check(version) {
				case spells.VerdictTooOld:
					sawOld = true
					violations = append(violations, fmt.Sprintf("%s: %s %s is older than the supported range (min %s)",
						types.ProjectLabel(p.Path, p.Dir), tool, version, window.Min))
				case spells.VerdictTooNew:
					sawNew = true
					violations = append(violations, fmt.Sprintf("%s: %s %s is newer than the supported range (below %s)",
						types.ProjectLabel(p.Path, p.Dir), tool, version, window.Below))
				case spells.VerdictInside, spells.VerdictUnknown:
					// Unknown belongs with Inside: an unparsable bound leaves nothing to
					// compare, and a comparison magus could not make must not fail a build.
				}
			}
		}
	}
	if len(violations) == 0 {
		return nil
	}
	slices.Sort(violations)
	code := types.ToolTooOld
	if sawNew && !sawOld {
		code = types.ToolTooNew
	}
	return types.DiagnosticErrorf(code, "toolchain outside the declared window:\n  %s",
		strings.Join(violations, "\n  "))
}

// toolVersionsByProject is each project's tool key lines. The error is MGS3035 for a
// tool that runs but cannot say which build it is; see probeOne.
func (m *Magus) toolVersionsByProject(ctx context.Context, projects []*types.Project) (map[string][]string, error) {
	return m.probeTools(ctx, projects, nil)
}

// toolVersionsEach is toolVersionsByProject for a reader that can do without some
// projects: a project with an unprobeable tool is left out of the lines and named in
// failed with its MGS3035, rather than failing every other project with it.
func (m *Magus) toolVersionsEach(ctx context.Context, projects []*types.Project) (lines map[string][]string, failed map[string]error) {
	prober := m.newToolProber()
	lines, err := prober.probeVersions(ctx, projects, nil, nil)
	if err == nil {
		return lines, nil
	}
	// Every reading is kept now, so asking per project spawns nothing more.
	lines, failed = map[string][]string{}, map[string]error{}
	for _, p := range projects {
		one, err := prober.probeVersions(ctx, []*types.Project{p}, nil, nil)
		if err != nil {
			failed[p.Path] = err
			continue
		}
		maps.Copy(lines, one)
	}
	return lines, failed
}

// probeTools is toolVersionsByProject with an optional second output: when extracted is
// non-nil it also records each tool's full parsed version, keyed "project\x00spell\x00tool".
//
// The window gate needs the WHOLE version and the cache key needs a narrowed token, and
// both come from one probe. Threading the extra map out is what keeps the gate from
// forking a second time per tool: the run path already pays for these probes, so the
// check rides along free.
//
// One-shot: it builds a fresh toolProber for exactly this call and keeps nothing after it.
// A caller that will ask about the same (spell, dir, tool) more than once in one logical
// operation should hold its own long-lived prober instead (newToolProber, held across
// calls the way the run path's `prober` variable is) so repeat asks replay rather than
// re-spawning the probe.
func (m *Magus) probeTools(ctx context.Context, projects []*types.Project, extracted map[string]string) (map[string][]string, error) {
	return m.newToolProber().probeVersions(ctx, projects, nil, extracted)
}

// toolProber keeps one invocation's version probes per (spell, dir, tool), so a tool is
// probed only once a step keys on it, and once however many steps share it.
type toolProber struct {
	m      *Magus
	mode   string
	mu     sync.Mutex
	probes map[string]*toolProbe
}

type toolProbe struct {
	once sync.Once
	r    toolReading
	err  error
}

func (m *Magus) newToolProber() *toolProber {
	return &toolProber{m: m, mode: toolVersionMode(m.env("MAGUS_CACHE_TOOL_VERSION")), probes: map[string]*toolProbe{}}
}

func (tp *toolProber) dir(p *types.Project) string {
	if tp.mode == "workspace" {
		return tp.m.ws.Root
	}
	return p.Dir
}

// probeVersions returns each project's "spell:tool:token" key lines, probing what is not
// yet probed. only narrows the tools to probe and key on; nil means every declared
// tool. It is safe for concurrent use; extracted is written only by the calling goroutine.
//
// A tool that runs but cannot be probed fails the whole call with MGS3035 and no lines:
// any key minted from them would leave that tool out.
func (tp *toolProber) probeVersions(ctx context.Context, projects []*types.Project, only func(spell, tool string) bool, extracted map[string]string) (map[string][]string, error) {
	if tp.mode == "off" {
		return nil, nil //nolint:nilnil // probing off keys no tool lines; a nil map is that value
	}
	wanted := func(s *spells.Spell, tool string) bool {
		t, _ := s.Tool(tool)
		return t.HasProbe() && (only == nil || only(s.Name(), tool))
	}
	readings, err := tp.m.probeReadings(ctx, tp, projects, wanted)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(projects))
	for _, p := range projects {
		dir := tp.dir(p)
		var vers []string
		for _, s := range p.ResolvedSpells {
			// One uniform loop over every declared tool. There is no privileged
			// "primary" binary any more: `go` had one for historical cache-key reasons
			// and nothing principled separated it from golangci-lint, so both key as
			// spell:tool:version.
			for _, tool := range s.ToolNames() {
				if !wanted(s, tool) {
					continue
				}
				r := readings[fmt.Sprintf("%s\x00%s\x00%s", s.Name(), dir, tool)]
				// A project sharing a dir with another still needs its own gate entry.
				if extracted != nil && r.full != "" {
					extracted[fmt.Sprintf("%s\x00%s\x00%s", p.Path, s.Name(), tool)] = r.full
				}
				vers = append(vers, fmt.Sprintf("%s:%s:%s", s.Name(), tool, r.narrowed))
			}
		}
		if len(vers) > 0 {
			out[p.Path] = vers
		}
	}
	return out, nil
}

// toolReading is one probe's two consumers: the cache key wants a narrowed version, the
// window gate wants the whole version, and both come from the same spawn.
type toolReading struct{ narrowed, full string }

// probeReadings resolves every distinct (spell, dir, tool) a run needs, CONCURRENTLY.
//
// Distinct is what makes it safe to share: the probe is keyed on the directory because a
// project may pin its own toolchain, and two projects under one dir provably resolve the
// same binary. Sharing on the resolved PATH instead would be wrong wherever a shim is one
// path serving many versions, which is what asdf and mise install.
//
// Concurrent is what makes it affordable. This used to be a serial loop inside
// probeTools, so a run paid one spawn per project per tool before any target started, and
// the pool's concurrency could not touch it because nothing had been submitted yet. At 50
// projects against the go spell that was 150 spawns and ~10s of a run that had already
// decided every target was a cache hit. "A version probe is cheap" holds for one project
// and stops holding at the workspace sizes magus is for.
//
// A key another caller is already probing is awaited rather than probed again. The
// error joins every MGS3035 among the readings, in key order.
func (m *Magus) probeReadings(ctx context.Context, tp *toolProber, projects []*types.Project, wanted func(*spells.Spell, string) bool) (map[string]toolReading, error) {
	type want struct {
		spell *spells.Spell
		dir   string
		tool  string
		probe *toolProbe
	}
	wants := make(map[string]want)
	tp.mu.Lock()
	for _, p := range projects {
		dir := tp.dir(p)
		for _, s := range p.ResolvedSpells {
			for _, tool := range s.ToolNames() {
				if !wanted(s, tool) {
					continue
				}
				key := fmt.Sprintf("%s\x00%s\x00%s", s.Name(), dir, tool)
				probe := tp.probes[key]
				if probe == nil {
					probe = &toolProbe{}
					tp.probes[key] = probe
				}
				wants[key] = want{spell: s, dir: dir, tool: tool, probe: probe}
			}
		}
	}
	tp.mu.Unlock()
	if len(wants) == 0 {
		return nil, nil //nolint:nilnil // nothing wanted reads as no readings; a nil map is that value
	}

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(m.probeConcurrency())
	for _, w := range wants {
		g.Go(func() error {
			w.probe.once.Do(func() { w.probe.r, w.probe.err = m.probeOne(gctx, w.spell, w.tool, w.dir) })
			// Kept on the probe rather than returned, so one unprobeable tool does not
			// cancel the probes beside it and every one of them is reported.
			return nil
		})
	}
	_ = g.Wait()
	readings := make(map[string]toolReading, len(wants))
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(wants)) {
		w := wants[key]
		readings[key] = w.probe.r
		if w.probe.err != nil {
			errs = append(errs, w.probe.err)
		}
	}
	return readings, errors.Join(errs...)
}

// probeConcurrency bounds the probe fan-out. It rides the run's own concurrency setting
// so one knob governs both, and never drops below 1, which a zero or negative setting
// would otherwise turn into a deadlocked errgroup.
//
// Raising it above that width was tried and reverted. A probe looks like it should be
// wait-bound, but the binaries are large Go programs whose startup is runtime init, so
// 150 of them cost real kernel CPU: measured on the 50-project go fixture, widening 8 to
// 32 moved a 2.33s cached replay to 2.16s while sys time stayed at 4.1s. The spawns are
// CPU-bound, and past the core count there is nothing left to overlap.
func (m *Magus) probeConcurrency() int {
	if n := m.cfg.Concurrency; n > 0 {
		return n
	}
	return runtime.NumCPU()
}

// absentMessage is the one line an absent tool is reported with.
func absentMessage(tool, cause string) string {
	return fmt.Sprintf("magus: %s is not installed, so its cache key records %s: %s", tool, unprobedToken, cause)
}

// unprobedToken keys a tool that is absent. Nothing that drives an absent tool can pass,
// so no result is ever recorded under it that a later run could wrongly replay, and
// installing the tool moves the key.
const unprobedToken = "UNPROBED"

// probeOne reads one tool's version.
//
// A failed probe means one of two things, and they get opposite answers. An absent tool
// (see probeAbsence) keys as unprobedToken and is warned about once per change to the
// probe's inputs, since the absence is cached like a version. A tool that is there and
// still cannot say which build it is fails with MGS3035: its ops can pass, and a constant
// in their key would replay those passes across an upgrade.
func (m *Magus) probeOne(ctx context.Context, s *spells.Spell, tool, dir string) (toolReading, error) {
	t, _ := s.Tool(tool)
	// A declared constant needs no process. It stays out of `full`: an author typed it,
	// so there is nothing for the gate to compare.
	if t.Probe.Bin == "" {
		return toolReading{narrowed: t.Key.Const}, nil
	}
	// The absence is decided inside the fork, so probeCached records it as an absence
	// (no TTL) rather than as a failure.
	probed, err := m.probeCached(ctx, t.Probe, dir, func() (string, error) {
		out, err := s.ProbeVersion(ctx, tool, dir)
		if err != nil && ctx.Err() == nil {
			if cause, absent := m.probeAbsence(s, t.Probe, dir, err); absent {
				return "", &absentTool{cause: cause}
			}
		}
		return out, err
	})
	if err != nil {
		var absent *absentTool
		switch {
		case errors.As(err, &absent):
			if absent.recorded {
				slog.DebugContext(ctx, absentMessage(tool, absent.cause), slog.String("spell", s.Name()), slog.Bool("recorded", true))
			} else {
				slog.WarnContext(ctx, absentMessage(tool, absent.cause), slog.String("spell", s.Name()))
			}
			return toolReading{narrowed: unprobedToken}, nil
		case ctx.Err() != nil:
			// A cancelled run keys nothing, and its failure says nothing about the tool.
			return toolReading{narrowed: unprobedToken}, nil //nolint:nilerr // the cancellation is the caller's to report
		default:
			// The usual cause is a fresh checkout: a launcher such as pnpm runs, and the tool it
			// would exec was never installed beside it.
			return toolReading{}, types.DiagnosticErrorf(types.ToolUnprobeable,
				"%s:%s reports no version in %s: %v; if its dependencies were never installed here, run `%s`",
				s.Name(), tool, dir, err, hint.Run.With("install", "/")).
				WithWhy("No cache key could tell the tool's upgrades apart.")
		}
	}
	narrowed, note := spells.VersionToken(probed, t.Key)
	if note != "" {
		slog.With(attr.Component("magus")).WarnContext(ctx, "tool-version key degraded; cache key is coarser than declared",
			slog.String("spell", s.Name()), slog.String("tool", tool),
			slog.String("dir", dir), slog.String("note", note))
	}
	slog.With(attr.Component("magus")).DebugContext(ctx, "tool-version probe",
		slog.String("spell", s.Name()), slog.String("tool", tool),
		slog.String("output", probed), slog.String("narrowed", narrowed))
	r := toolReading{narrowed: narrowed}
	if full, ok := spells.ExtractVersion(probed); ok {
		r.full = full
	}
	return r, nil
}

// probeObservations runs each resolved spell's declared observation probes and returns
// the key lines they yield, keyed by project path and then by "spell:tool". A line is
// "spell:tool:<raw output>": opaque to magus, which only ever compares it.
//
// Unlike probeTools this does NOT run per project unconditionally. A version probe is
// cheap and its answer moves when someone upgrades a toolchain; an observation moves
// every few hours by design, so folding one into every target's key would cost the whole
// project's cache on a clock. observationsForTarget is what scopes it back down to the
// targets that drive the binary.
//
// A probe that fails records UNPROBED, like a version probe: a scanner that cannot say
// which database it holds is a worse reason to key on nothing than to key on a constant,
// since the constant at least keeps the miss deterministic.
func (m *Magus) probeObservations(ctx context.Context, projects []*types.Project, driven map[string]map[string]bool) map[string]map[string]string {
	out := map[string]map[string]string{}
	observed := map[string]string{}
	for _, p := range projects {
		drivenHere := driven[p.Path]
		for _, s := range p.ResolvedSpells {
			for _, tool := range s.ToolNames() {
				t, _ := s.Tool(tool)
				probe, fork := t.Observe, func() (string, error) { return s.ProbeObservation(ctx, tool, p.Dir) }
				drivenAs := fmt.Sprintf("%s:%s", s.Name(), tool)
				if !t.HasObservationProbe() {
					// A tool the symbol indexer uses is observed through its version argv,
					// for the scip op alone: only a caller scoped to that op names it.
					if driven == nil || !slices.Contains(indexerUses(s, s.SymbolIndexOp()), tool) {
						continue
					}
					probe, fork = t.Probe, func() (string, error) { return s.ProbeVersion(ctx, tool, p.Dir) }
					drivenAs = fmt.Sprintf("%s:%s@%s", s.Name(), tool, s.SymbolIndexOp())
				}
				// The spawn the doc above promises a target does not pay for unless it
				// drives the binary. observationsForTarget already dropped an undriven
				// tool from the KEY, so skipping it here changes no key; it only stops
				// `magus run build` paying govulncheck's spawn on every project.
				if driven != nil && !drivenHere[drivenAs] {
					continue
				}
				tk := fmt.Sprintf("%s\x00%s\x00%s", s.Name(), p.Dir, tool)
				value, hit := observed[tk]
				if !hit {
					probed, err := m.probeCached(ctx, probe, p.Dir, fork)
					if err != nil {
						// A tool that is not installed is said where it matters: the target that
						// runs it fails with MGS3003, and a missing indexer is an index gap.
						level := slog.LevelWarn
						if errors.Is(err, types.ToolNotOnPath) {
							level = slog.LevelDebug
						}
						slog.Log(ctx, level, "magus: observation probe failed; cache key records UNPROBED",
							slog.String("spell", s.Name()), slog.String("tool", tool),
							slog.String("dir", p.Dir), attr.Error(err))
						probed = "UNPROBED"
					}
					value = probed
					observed[tk] = value
				}
				if out[p.Path] == nil {
					out[p.Path] = map[string]string{}
				}
				out[p.Path][fmt.Sprintf("%s:%s", s.Name(), tool)] = value
			}
		}
	}
	return out
}

// targetDrivenBins is the "spell:bin" set target's body statically reaches, plus the bin
// of a spell op named target itself, which runs with no body to walk (the scip op, `magus
// run go-vet`): the same walk observationsForTarget narrows the key with. Returning it separately is what lets
// the SPAWN be skipped rather than only the key line: a nil result means the target
// drives nothing, and probeObservations reads nil as "probe everything" for callers that
// have no target to scope by, so the two are not interchangeable.
func targetDrivenBins(p *types.Project, target string) map[string]bool {
	driven := map[string]bool{}
	for _, use := range p.TargetSpellOps[target] {
		i := slices.IndexFunc(p.ResolvedSpells, func(s *spells.Spell) bool { return s.Name() == use.Spell })
		if i < 0 {
			continue
		}
		for _, opName := range use.Ops {
			if op, ok := p.ResolvedSpells[i].Op(opName); ok && op.Bin != "" {
				driven[fmt.Sprintf("%s:%s", use.Spell, op.Bin)] = true
			}
		}
	}
	for _, s := range p.ResolvedSpells {
		if op, ok := s.Op(target); ok && op.Bin != "" {
			driven[fmt.Sprintf("%s:%s", s.Name(), op.Bin)] = true
		}
		for _, tool := range indexerUses(s, target) {
			driven[fmt.Sprintf("%s:%s@%s", s.Name(), tool, s.SymbolIndexOp())] = true
		}
	}
	return driven
}

// targetDrivenEnvKeys is the deduped union of EnvKeys over every op target reaches,
// the same TargetSpellOps walk targetDrivenBins uses for a magusfile body that
// composes the op under some other target name (lint calling go["go-vet"]).
//
// It also matches target directly against every resolved spell's own op names, because a
// bare op runs with no magusfile body at all to extract from. `magus run go-vet` and the
// `go::go-vet` spell filter both dispatch straight to the op, magusfile export or not.
// An export shadows the RUN, per magusfileOverride, but the filter bypasses that shadow.
// The direct match is therefore kept unconditional rather than mirroring the shadow rule
// here too: the cost of matching it is at most one unneeded env line.
//
// Same under-reporting caveat as observationsForTarget: an op reached only through a
// helper the walk cannot follow is invisible, leaving the target keyed as it was
// before.
func targetDrivenEnvKeys(p *types.Project, target string) []string {
	var keys []string
	add := func(op spells.Op) {
		for _, k := range op.EnvKeys {
			if !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
	}
	for _, use := range p.TargetSpellOps[target] {
		i := slices.IndexFunc(p.ResolvedSpells, func(s *spells.Spell) bool { return s.Name() == use.Spell })
		if i < 0 {
			continue
		}
		for _, opName := range use.Ops {
			if op, ok := p.ResolvedSpells[i].Op(opName); ok {
				add(op)
			}
		}
	}
	for _, s := range p.ResolvedSpells {
		if op, ok := s.Op(target); ok {
			add(op)
		}
	}
	return keys
}

// observationsForTarget narrows probed observations to the ones whose binary an op in
// target's body drives. An op the walk cannot read leaves the target keyed as before;
// DynamicSpellTargets lists it. A spell op named target counts too, as in targetDrivenBins.
func observationsForTarget(p *types.Project, target string, probed map[string]string) []string {
	if len(probed) == 0 {
		return nil
	}
	var out []string
	add := func(spell, tool string) {
		key := fmt.Sprintf("%s:%s", spell, tool)
		value, ok := probed[key]
		if !ok {
			return
		}
		if line := fmt.Sprintf("%s:%s", key, value); !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	// A declared tool with no observe probe never counts through an op's binary. probed
	// can still hold one the indexer uses, read through its version argv when scip runs
	// beside a build, and that line keys the scip op alone.
	addBin := func(handle string, s *spells.Spell, bin string) {
		if t, ok := s.Tool(bin); ok && !t.HasObservationProbe() {
			return
		}
		add(handle, bin)
	}
	for _, use := range p.TargetSpellOps[target] {
		i := slices.IndexFunc(p.ResolvedSpells, func(s *spells.Spell) bool { return s.Name() == use.Spell })
		if i < 0 {
			continue
		}
		for _, opName := range use.Ops {
			if op, ok := p.ResolvedSpells[i].Op(opName); ok {
				addBin(use.Spell, p.ResolvedSpells[i], op.Bin)
			}
		}
	}
	for _, s := range p.ResolvedSpells {
		if op, ok := s.Op(target); ok {
			addBin(s.Name(), s, op.Bin)
		}
		for _, tool := range indexerUses(s, target) {
			add(s.Name(), tool)
		}
	}
	return out
}

// executeStages schedules every (project,target) pair via dependency-ordered RunAll.
//
// The named return is for the stall watchdog: once armed it can abort from any of the
// paths below, and a deferred swap is the only way to make every one of them report the
// abort rather than the cancellation it surfaced as.
func (m *Magus) executeStages(ctx context.Context, stages []stage, scopeLabel string, opts run) (err error) {
	// One set of probes per run. A ci under rw is three runs (verify, repair,
	// verify), so the verify after a repair compiles its imported spells again. A
	// nested in-process run attaches its own, which shadows this one for its loads.
	ctx, sealProbes := interp.WithImportProbes(ctx)
	defer sealProbes()
	out := opts.out(m)
	// `--` args reach only the named stages' handlers, never this ctx: the skip_cache
	// gates run ahead of a replay and the derived-order settle both dispatch other
	// targets from it, and an op there with no explicit args would
	// append the forwarded ones (`go mod edit -json -run X`).
	namedCtx := func(ctx context.Context) context.Context {
		return project.WithExtraArgs(ctx, opts.ExtraArgs)
	}
	if opts.narrowing != nil {
		ctx = project.WithOpNarrowing(ctx, *opts.narrowing)
	}

	// Every dispatch funnels through here, which is why the return sink is installed
	// here and not at the CLI: the cache snapshots a target's return value off this
	// sink, so an entry point without one persists Value: nil into a durable entry.
	// A caller that wants to READ the values back (the run and affected commands)
	// installs its own first, and this leaves it alone.
	ctx = types.EnsureReturnCapture(ctx)

	// Watch host memory for the life of the invocation. Every dispatch passes
	// through here and the machine is what is at risk, so this belongs per-run;
	// the peak-RSS collector in invokeSpell answers which target was expensive.
	// Silent unless headroom collapses.
	//
	// Not started for a dry run, which executes nothing and so cannot exhaust
	// anything. Joined rather than merely cancelled: an in-flight report would
	// otherwise land after the summary footer, or be cut off by process exit.
	if m.cache != nil && !opts.DryRun {
		// Rebase the heap peak and attribution: the server serves many invocations
		// from one process against a heap that never shrinks, and without this the
		// first run's peak is reported against every later one.
		vm.ResetHeapStats()
		watchCtx, stopWatch := context.WithCancel(ctx)
		// Captured, not closed over: this function reassigns ctx a dozen times below, and
		// the callback fires from the sampler goroutine for the whole run. Reading the
		// variable there would race every one of those writes, and multi-second sampling
		// makes it a race the detector is unlikely ever to catch.
		logCtx := ctx
		var watchDone sync.WaitGroup
		watchDone.Add(1)
		go func() {
			defer watchDone.Done()
			mem.Watch(watchCtx, func(r mem.Reading) {
				heap := vm.ReadHeapStats()
				var hot string
				if sites, _ := vm.HeapHotSites(1); len(sites) > 0 {
					hot = sites[0].Site
				}
				m.cache.LogMemoryPressure(logCtx, cache.MemoryPressure{
					AvailableBytes:  r.AvailableBytes,
					TotalBytes:      r.TotalBytes,
					SwapUsedBytes:   r.SwapUsedBytes,
					SwapGrowthBytes: r.SwapGrowthBytes,
					SwapTriggered:   r.SwapTriggered,
					BuzzObjects:     heap.Objects,
					BuzzPeak:        heap.Peak,
					BuzzHotSite:     hot,
				})
			})
		}()
		defer func() {
			stopWatch()
			watchDone.Wait()
		}()
	}

	if opts.DryRun {
		// Deep dry run: evaluate each target body under a tracing context, so
		// effectful host ops (exec, fs writes, network, env) record their intent and
		// skip instead of running. Sequential, so each project's commands stay grouped
		// under its [dry] line. Reads still work, so the plan reflects real conditionals.
		stageCtx := namedCtx(types.WithTrace(m.withRecordedOutput(types.WithCharms(ctx, opts.Charms))))
		dryStart := time.Now()
		out.emit(ctx, report.RunDry{})
		planned := 0
		for _, st := range stages {
			for _, p := range st.projects {
				label := types.ProjectDisplayName(p.Path, p.Name, p.Dir)
				planned++
				// Charms folded in, matching the executed line: a dry run whose repro
				// command omits them prints a command that reproduces something else,
				// and it is printed precisely when the reader is asking what will run.
				out.emit(ctx, report.RunStep{
					Label: label, Project: p.Path, Target: charmedTarget(st.target, opts.Charms), Status: "dry",
				})
				// Fresh TargetRuns per target so a shared dependency (e.g. format -> generate)
				// records once, matching the real run's pool dedup.
				stepCtx := buzz.WithTargetRuns(stageCtx, buzz.NewTargetRuns())
				if err := st.handler(stepCtx, p); err != nil {
					slog.With(attr.Component("dry-run")).WarnContext(ctx, "target evaluation stopped early",
						slog.String("project", label), slog.String("target", st.target), attr.Error(err))
				}
			}
		}
		// A dry run ends with a footer like every other run. Without it the output
		// simply stopped after the last plan line, so the one shape a reader looks
		// for at the bottom was missing precisely when they were reviewing a plan.
		out.emit(ctx, report.RunSummary{
			Dry: true, Planned: planned, DurationMs: time.Since(dryStart).Milliseconds(),
		})
		return nil
	}

	start := time.Now()
	// Run-scoped remote-cache counters. Installed here rather than held on Cache
	// because the server reuses one Cache per workspace across runs and can serve two
	// adopted runs at once; RemoteSummary below reads them back off ctx.
	ctx = cache.ContextWithRemoteStats(ctx)

	var uniqueProjects []*types.Project
	seenProj := make(map[string]struct{})
	addProj := func(p *types.Project) {
		if _, ok := seenProj[p.Path]; !ok {
			seenProj[p.Path] = struct{}{}
			uniqueProjects = append(uniqueProjects, p)
		}
	}
	for _, st := range stages {
		for _, p := range st.projects {
			addProj(p)
			// A target declaring ctx.writesFiles(<alias>.file(...)) mutates ANOTHER
			// project's tree, so that project belongs in the lock set too. Without it the
			// advisory lock's guarantee (no two magus invocations mutating one project at
			// once) is false by construction here: a concurrent `magus clean` locks the
			// owner, this run locks only the writer, and the two delete and write the same
			// file unserialized. It also serializes two writers into one tree, which
			// otherwise interleave with no contention and no ordering.
			for _, refs := range p.TargetOutputs {
				for _, ref := range refs {
					if ref.Project == "" || ref.Project == p.Path {
						continue
					}
					if owner := m.ws.Get(ref.Project); owner != nil {
						addProj(owner)
					}
				}
			}
		}
	}
	history := m.loadHistory(ctx)
	// Resolved ONCE for the whole invocation, not per target; see CurrentRevision. Only
	// output records read it, so it runs beside the locks, probes and step planning and
	// is joined by stampRevision; `git status` alone is ~20ms.
	var vcsName, revision string
	var dirty bool
	revisionDone := make(chan struct{})
	// ctx is passed, not closed over: this function reassigns it below.
	go func(ctx context.Context) {
		defer close(revisionDone)
		vcsName, revision, dirty = m.CurrentRevision(ctx)
	}(ctx)
	stampRevision := func(s *cache.Step) {
		<-revisionDone
		s.Revision, s.Dirty, s.VCSName = revision, dirty, vcsName
	}
	// Per-project workspace lock: this is a mutating invocation (it writes outputs
	// and the cache), so take every reachable project's EXCLUSIVE advisory lock up
	// front, in sorted order, and hold it for the whole invocation. It excludes every
	// other invocation; this invocation's own scheduler fans out beneath it untouched. Acquired here (after the dry-run early return) so a
	// dry run, which mutates nothing, takes no lock.
	// Ahead of the locks: a probe reads the toolchain, never the tree, so it needs
	// no lock and starts before one is taken.
	prober := m.newToolProber()
	m.prewarmInstallProbes(ctx, prober, stages)
	var stdio *pipe.Stdio
	if s, ok := pipe.StdioFromContext(ctx); ok {
		stdio = &s
	}
	// The streams are this invocation's own: a run a target starts in this process reads
	// none of them, so it neither waits on this pipe's upstream nor publishes to its reader.
	ctx = pipe.WithStdio(ctx, pipe.Stdio{})
	hold, err := m.acquireProjectLocks(ctx, uniqueProjects, opts.lockReport, stdio, opts.lockRole()...)
	if err != nil {
		return err
	}
	defer hold.release()

	// Armed once the locks are held, which is the condition that makes a stall costly:
	// from here a wedged invocation blocks every other magus on these projects. Every
	// accounting edge below beats the heartbeat, so the watchdog sees batch steps, the
	// composed gates and the settle tail alike. See watchdog.go for the window and why
	// it is not a target ceiling.
	prog := cache.NewProgress()
	ctx = cache.ContextWithProgress(ctx, prog)
	ctx, stall := m.watchForStall(ctx, prog, hold.release)
	defer stall.close()

	// Armed alongside it, for a later run waiting on the locks held above.
	// Inert unless this is the gate or background work. See watchForSupersede.
	ctx, superseded := m.watchForSupersede(ctx, hold)
	defer superseded.close()
	// The supersede verdict is applied last: a superseded gate that goes quiet during a
	// slow unwind trips the stall watch too, and the answer that says why it stopped is
	// the one to keep.
	defer func() { err = superseded.verdict(stall.verdict(err)) }()
	defer func() {
		<-revisionDone
		m.recordCoverage(context.WithoutCancel(ctx), revision, dirty)
	}()

	// The probe pass doubles as the toolchain gate. Enforcement follows the
	// DECLARATION, stated per project, not the dispatch mechanism: hanging it off
	// spell-op dispatch missed every project whose targets shell out directly.
	//
	// Runs before any target, so a violation stops the invocation rather than
	// surfacing partway through, on probes this pass already paid for.
	//
	// KNOWN GAP: scope is uniqueProjects, so a project reached only through a target
	// dependency joins later in the dispatcher and is not gated.
	//
	// A project whose every stage always runs keys on no tool, so only the tools its
	// declared windows name are probed for it. A spell install also probes and gates its
	// own tools when it runs; see installRunner.
	var keyed, unkeyed []*types.Project
	for _, p := range uniqueProjects {
		if slices.ContainsFunc(stages, func(st stage) bool {
			return keysTools(p, st.target) && slices.Contains(st.projects, p)
		}) {
			keyed = append(keyed, p)
		} else {
			unkeyed = append(unkeyed, p)
		}
	}
	toolWindows := map[string]string{}
	if _, err := prober.probeVersions(ctx, keyed, nil, toolWindows); err != nil {
		return err
	}
	for _, p := range unkeyed {
		if _, err := prober.probeVersions(ctx, []*types.Project{p}, func(spell, tool string) bool {
			return hasToolWindow(p, spell, tool)
		}, toolWindows); err != nil {
			return err
		}
	}
	if err := checkToolWindows(uniqueProjects, toolWindows); err != nil {
		return err
	}

	// Active charms participate in the cache key: a charm can change a target's
	// behavior (pass/fail or output), so charm-variant runs must not collide.
	// A charm-less run hashes identically to before, keeping existing entries valid.
	// Normalized by applyRunKeying below, shared with ComputeTargetKey.
	charmKey := opts.Charms

	// The keying every step of this invocation shares. composedRunner mints
	// steps outside the stage loop, so the two would otherwise key differently.
	// Scoped per project to the union of the targets this invocation will key, since
	// newStep mints steps for every stage off this one probe.
	drivenByProject := make(map[string]map[string]bool, len(uniqueProjects))
	for _, st := range stages {
		for _, p := range st.projects {
			if drivenByProject[p.Path] == nil {
				drivenByProject[p.Path] = map[string]bool{}
			}
			for bin := range targetDrivenBins(p, st.target) {
				drivenByProject[p.Path][bin] = true
			}
		}
	}
	obs := m.probeObservations(ctx, uniqueProjects, drivenByProject)
	// Joined here rather than beside the volatility runtime below: every step's claim is
	// sized from it, and the probes above already overlapped most of the decode.
	sizeClaims := newClaimSizer(m.measuredRuns(history), forecast.NewShape(charmKey, opts.ExtraArgs), m.chainReadsCharm)
	// keyedStep is newStep without the revision, for the planning below that must not
	// wait on it.
	keyedStep := func(p *types.Project, target string) (cache.Step, error) {
		step := m.buildStep(p, target)
		if sizeClaims != nil {
			if sizing := m.sizeClaim(ctx, &step, p, target, sizeClaims); step.ClaimErr == nil && (sizing.Measured() || sizing.Slots.Measured()) {
				slog.With(attr.Component("magus")).DebugContext(ctx, "claim sized from measured runs",
					slog.String("project", p.Path), slog.String("target", target),
					slog.Int("memory_mb", step.MemoryMB), slog.String("sizing", sizing.String()),
					slog.Int("slots", step.Slots), slog.String("slot_sizing", sizing.Slots.String()))
			}
		}
		var toolVersions []string
		if keysTools(p, target) {
			// A project the pass above probed replays its probes; one a composed target
			// reaches only now is probed here, and refused the same way.
			byProject, err := prober.probeVersions(ctx, []*types.Project{p}, nil, nil)
			if err != nil {
				return cache.Step{}, err
			}
			toolVersions = byProject[p.Path]
		}
		applyRunKeying(&step, p, m.cfg.Spells, toolVersions, observationsForTarget(p, target, obs[p.Path]), charmKey)
		step.UnreadCharms = m.unreadCharms(p, target, step.Charms)
		return step, nil
	}
	newStep := func(p *types.Project, target string) (cache.Step, error) {
		step, err := keyedStep(p, target)
		stampRevision(&step)
		return step, err
	}
	// stepOrUncached is newStep for the settle pass, which takes no error. Every step it
	// re-runs was keyed above, so an error here is one already returned;
	// should one slip past, the step runs uncached rather than keyed without the tool.
	stepOrUncached := func(p *types.Project, target string) cache.Step {
		step, err := newStep(p, target)
		if err != nil {
			step.NoCache = true
		}
		return step
	}

	var steps []cache.Step
	byPath := make(map[string]*types.Project)
	handlerOf := make(map[string]TargetHandler, len(stages))
	active := make(map[string]struct{})
	declaredCharms := map[string]struct{}{}
	trackVolatile := false
	for _, st := range stages {
		handlerOf[st.target] = st.handler
		if anyRetryOnVolatile(st.projects, st.target) {
			trackVolatile = true
		}
		for _, p := range st.projects {
			step, err := keyedStep(p, st.target)
			if err != nil {
				return err
			}
			// Args after `--` change what the target does, so they key the cache
			// exactly as charms do; without this a run with different args
			// replays the previous run's result.
			m.applyArgs(&step, p, st.target, opts.ExtraArgs)
			filterStep(&step, p, st.target, opts.Spell)
			if forcesNoCache(opts) {
				step.NoCache = true
			}
			if !opts.Cache {
				step.SkipReplay = true
			}
			steps = append(steps, step)
			byPath[p.Path] = p
			active[p.Path] = struct{}{}
			for _, s := range p.ResolvedSpells {
				for _, c := range s.Charms(st.target) {
					declaredCharms[types.Normalize(c)] = struct{}{}
				}
			}
		}
	}
	if len(steps) == 0 {
		return nil
	}

	// Target-granular scheduling: order steps writer-before-reader from declared
	// footprints, and remember pre-run bytes for the edges no step order can honor
	// (settled after the batch).
	order, err := m.deriveBatchOrder(ctx, steps)
	if err != nil {
		return err
	}
	settle := m.prepareOrderSettle(order)

	if err := checkUndeclaredCharms(ctx, charmKey, declaredCharms); err != nil {
		return err
	}

	// MGS5001: warn when this run brings up services that look like near-duplicate
	// copies of one shared service (same image and container port, subtly different).
	// Scoped to the run's reachable projects so it fires at the moment of cost.
	m.warnNearDuplicateServices(ctx, uniqueProjects, charmKey)

	if opts.report != nil {
		ctx = report.WithWriter(ctx, opts.report)
	}
	ctx, recordRun := m.captureRunRecords(ctx, opts.report)
	defer recordRun()
	if m.tel != nil {
		ctx = observability.WithProvider(ctx, m.tel)
		// Let cache.Run open phase spans (hash/replay/snapshot) without the cache
		// package importing observability; CacheTracer is nil (no-op) when disabled.
		ctx = cache.ContextWithTracer(ctx, observability.CacheTracer(m.tel))
	}
	ctx, sandboxErr := m.ApplySandbox(ctx)
	if sandboxErr != nil {
		return sandboxErr
	}
	ctx = m.installWorkspaceRegistry(ctx)
	ctx = m.ContextWithSecrets(ctx)
	// So a magusfile binding can record a governance event (a credential granted, an
	// endpoint opened) without the trail path being threaded through the VM.
	ctx = recorder.ContextWithBase(ctx, m.CacheDir())
	ctx = types.WithWorkspace(ctx, m.internals())
	// Seeded with the projects this run SELECTED, then marked further by the dispatcher
	// as cross-project dependencies run. Selection alone was not enough: `magus run
	// build .` selects only the root, so a nested project reached through a dependency
	// was still treated as foreign and its own writes blamed on the root.
	activeDispatch := &types.ActiveDispatch{}
	for path := range active {
		activeDispatch.Mark(path)
	}
	for path := range active {
		if pr := byPath[path]; pr != nil {
			activeDispatch.Mark(pr.Dir)
		}
	}
	ctx = types.WithActiveDispatch(ctx, activeDispatch)
	ctx = types.WithCharms(ctx, opts.Charms)
	if o, ok := origin.FromContext(ctx); ok {
		slog.InfoContext(
			ctx, "build triggered",
			slog.String("agent", o.Name),
			slog.String("scope", scopeLabel),
		)
	}

	// Installed whenever history is enabled, NOT only when a target opted into
	// retries. The history this writes is the same store the shard forecaster
	// reads, so gating installation on RetryOnVolatile meant a workspace where no
	// target opts in (which is this one) recorded nothing at all, and the
	// forecaster predicted DefaultDurationMs for every project forever.
	//
	// trackVolatile is the run-wide switch, and it buys one thing: a run where
	// nothing opted in skips the affected pass buildVolatilityRuntime would
	// otherwise make. It does NOT decide which target retries (invokeSpell reads
	// that pair's own policy), so a run that selects one opted-in target alongside
	// twenty others still retries exactly the one.
	var volatilityRT *volatility.Runtime
	if history != nil {
		retry := trackVolatile && opts.VolatilityRetry
		volatilityRT = m.buildVolatilityRuntime(ctx, retry, history)
		if volatilityRT != nil {
			ctx = volatility.WithRuntime(ctx, volatilityRT)
		}
	}

	checkOutputOverlap(ctx, dedupeByProject(steps), out)

	var raceRT *race.Runtime
	if opts.Race {
		raceRT = m.buildRaceRuntime()
		if err := raceRT.Start(ctx); err != nil {
			slog.With(attr.Component("magus")).WarnContext(ctx, "race detector unavailable", "err", err)
			raceRT = nil
		} else {
			ctx = race.WithRuntime(ctx, raceRT)
		}
	}

	ctx = buzz.WithPoolRegistry(ctx, m.buzzPoolRegistry())
	// Feed Buzz session-pool lifecycle (reuse, warm, eviction, idle) to the spine.
	// nil when telemetry is disabled, so the pool runs unobserved on one-shot runs.
	if po := interp.NewPoolObserver(ctx); po != nil {
		ctx = buzz.WithPoolObserver(ctx, po)
	}
	// One TargetRuns per run: every target a step composes, in its own project or another,
	// runs at most once however many composers or passes reach it.
	runs := cache.NewTargetRuns()
	ctx = cache.WithTargetRuns(ctx, runs)
	cross := interp.NewCrossDispatch(runs)
	ctx = interp.WithCrossDispatch(ctx, cross)
	ctx = context.WithValue(ctx, typedRunKey{}, opts.typed())
	lim := m.limiter()
	if opts.Step {
		slog.With(attr.Component("magus")).InfoContext(ctx, "--step forces Concurrency=1")
		lim = cache.NewLimiter(1)
	}
	cacheOpts := []cache.RunOption{cache.WithLimiter(lim), cache.WithMaxFailures(m.cfg.MaxFailures)}
	cacheOpts = append(cacheOpts, observability.CacheRunOptions(ctx, m.tel)...)
	spellsOf := func(projectPath string) []string {
		p, ok := byPath[projectPath]
		if !ok {
			return nil
		}
		names := make([]string, len(p.ResolvedSpells))
		for i, s := range p.ResolvedSpells {
			names[i] = s.Name()
		}
		return names
	}
	cacheOpts = append(cacheOpts, observability.TargetRunOptions(ctx, m.tel, spellsOf)...)
	if opts.report != nil || opts.results != nil {
		cacheOpts = append(cacheOpts, report.RunOptions(opts.report, report.ServedIn(ctx, m.jobPlace()), serialized(opts.results))...)
	}
	cacheOpts = append(cacheOpts, diagnosticCaptureOption(ctx))
	// runTarget opens the descendant audit around a step's body, which a hit never runs.
	cacheOpts = append(cacheOpts, cache.AuditReplay(func(ctx context.Context, s cache.Step, written []string) error {
		return audit.Replayed(ctx, m.Get(s.ProjectPath), s.Target, written, types.HasCharm(ctx, types.CharmReadWrite))
	}))
	if m.cache == nil {
		return fmt.Errorf("magus: workspace was constructed with Inspect, use Open to enable Run")
	}
	counted := m.cache.Stats()
	// One service supervisor per run: a service op reached as a dependency is started
	// and readiness-gated, deduped by fingerprint so N dependents share one instance,
	// and released when the run ends (warm on the broker, or stopped in-process).
	svcSession := m.newServiceSession(ctx)
	// context.WithoutCancel: a cancelled run (Ctrl-C) still has to release the
	// services it acquired, or an in-process one leaks running and a broker-hosted
	// one leaks its ref-count: passing the already-cancelled ctx through would make
	// Shutdown's bounded wait for e.ready return immediately and skip stopping
	// anything still starting. Bounded so a wedged service cannot hang teardown.
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), service.DefaultShutdownTimeout)
		defer cancel()
		svcSession.ReleaseAll(shutdownCtx)
	}()
	ctx = service.WithSession(ctx, svcSession)
	for i := range steps {
		stampRevision(&steps[i])
	}
	ctx = types.WithInstallRunner(ctx, m.installRunner(installKeying{
		prober: prober, revision: revision, dirty: dirty, vcsName: vcsName,
		skipReplay: !opts.Cache, opts: cacheOpts,
	}))
	composed := &composedRunner{m: m, runs: runs, newStep: newStep, sizeClaims: sizeClaims,
		skipReplay: !opts.Cache, forceNoCache: forcesNoCache(opts), cacheOpts: cacheOpts}
	// A body that reads a symbol index freshens it through this run (see
	// freshenSymbolIndexes): a nested `magus run` of the index op is refused MGS3007.
	cross.InlineWith(func(dep *types.Project) buzz.TargetInterceptor { return composed.inlineClaimer(dep) })
	cross.RunStepsWith(func(ctx context.Context, p *types.Project, step cache.Step) error {
		stampRevision(&step)
		return composed.runKeyedStep(ctx, p, step)
	})
	runStep := func(handlers map[string]TargetHandler, projects map[string]*types.Project) func(context.Context, cache.Step) error {
		return func(ctx context.Context, s cache.Step) error {
			// Each step's body gets its own TargetRuns, seeded from the run's, so a target
			// a composer's key already ran starts out done.
			ctx = buzz.WithTargetRuns(ctx, buzz.NewTargetRuns(runs.Passed(s.ProjectPath)...))
			// The step's own args: only a named target's step carries the forwarded ones,
			// and they key it too.
			ctx = project.WithExtraArgs(ctx, s.ExtraArgs)

			p := projects[s.ProjectPath]
			handler := handlers[s.Target]
			spanCtx, endSpan := m.tel.StartSpan(
				ctx,
				"magus.target.run",
				observability.Attr{Key: "magus.project", Value: s.ProjectPath},
				observability.Attr{Key: "magus.target", Value: s.Target},
			)
			// In collapse mode the project's subprocess output is withheld, so attach a
			// stage observer: it prints a progress line as each magus.needs sub-target
			// completes, giving the reader a checklist of what ran in place of the wall.
			if m.cache.Collapsing() {
				spanCtx = buzz.WithObserver(spanCtx, stageObserver{out: out, label: s.Label, policies: targetPolicies(p)})
			}
			// The boundary where a ctx.needs member becomes a step of its
			// own or an inline claimant.
			spanCtx = composed.withBodyInterceptor(spanCtx, p, s)
			body := func() error { return handler(spanCtx, p) }
			if raceRT != nil {
				outDirs := outputWatchDirs(m.ws, p, s.Target)
				body = func() error {
					return raceRT.TrackProject(s.ProjectPath, s.Target, outDirs, func() error {
						return handler(spanCtx, p)
					})
				}
			}
			err := runOnce(spanCtx, runs, types.TargetRef{Project: s.ProjectPath, Target: s.Target}, body)
			endSpan(err)
			return err
		}
	}
	results, runErr := m.cache.RunAll(ctx, steps, runStep(handlerOf, byPath), append(slices.Clone(cacheOpts), cache.WithTargetRunner(composed.runSkipCache))...)
	if opts.failures != nil {
		opts.failures(m.withoutAdvisory(runs.Failed(), steps))
	}

	if volatilityRT != nil {
		if err := volatilityRT.Save(ctx); err != nil {
			slog.With(attr.Component("magus")).WarnContext(ctx, "failed to save volatility history", "err", err)
		}
	}

	if runErr == nil {
		// After the batch so it holds every step's finished bytes, before the race
		// replay so what that verifies is the settled tree.
		runErr = m.settleDerivedOrder(ctx, settle, steps, results, stepOrUncached, cacheOpts)
	}

	if opts.RaceReplay && runErr == nil {
		// Every stage replays; a caller who asked for the check wants the whole list.
		for _, st := range stages {
			if err := runReplay(namedCtx(ctx), m.ws, st.projects, st.target, byPath, st.handler, out); err != nil && runErr == nil {
				runErr = err
			}
		}
	}

	if raceRT != nil {
		writtenByProject := raceRT.WrittenPaths()
		if err := raceRT.Flush(ctx, opts.report); err != nil {
			slog.With(attr.Component("magus")).WarnContext(ctx, "race detector flush failed", "err", err)
		}
		checkMissingDependencies(ctx, m.ws.All(), byPath, writtenByProject, scopeLabel, out)
	}

	// Footer summary for a fan-out: a single line tallying the per-project results.
	// Skipped for a single project, where the per-project status line already says it all.
	now := m.cache.Stats()
	s := cache.Stats{
		Hit: now.Hit - counted.Hit, Miss: now.Miss - counted.Miss, Error: now.Error - counted.Error,
		Permitted: now.Permitted - counted.Permitted, SavedMs: now.SavedMs - counted.SavedMs,
		Files: now.Files - counted.Files, Slots: now.Slots - counted.Slots,
	}
	if s.Hit+s.Miss+s.Permitted+s.Error > 1 {
		out.emit(ctx, report.RunSummary{
			Hits: s.Hit, Misses: s.Miss, Permitted: s.Permitted, Errors: s.Error, Files: s.Files, Slots: s.Slots,
			DurationMs: time.Since(start).Milliseconds(),
		})
	}
	// Beside the footer, not deferred by the caller: every path that runs targets
	// reaches here, including `magus x` and the MCP run tool, and a deferred summary
	// landed after the terminal band was released.
	if rs, ok := m.cache.RemoteSummary(ctx); ok {
		out.emit(ctx, rs)
	}

	return runErr
}

// withoutAdvisory leaves out each failure a composer carried on past: an
// advisory target's, unless the run scheduled it as a step.
func (m *Magus) withoutAdvisory(failed []cache.TargetFailure, steps []cache.Step) []cache.TargetFailure {
	return slices.DeleteFunc(failed, func(f cache.TargetFailure) bool {
		p := m.Get(f.Ref.Project)
		if p == nil || !p.TargetPolicies[types.Normalize(f.Ref.Target)].Advisory {
			return false
		}
		return !slices.ContainsFunc(steps, func(s cache.Step) bool {
			return s.ProjectPath == f.Ref.Project && s.Target == f.Ref.Target
		})
	})
}

// stageObserver bridges the Buzz pool's per-target notifications to the run's sink:
// as each magus.needs sub-target finishes, it emits a run.step for the owning project.
// Attached only in collapse mode (see executeStages), where the project's own
// subprocess output is withheld. It implements buzz.TargetObserver.
type stageObserver struct {
	out   *Sink
	label string // normalized project display name (never "" or "."); see types.ProjectLabel
	// policies is the owning project's per-target policy, read for the one thing the
	// row cannot show without it: which failures the composite carries on past.
	policies map[string]types.Target
}

// targetPolicies is p's per-target policy map, nil-safe for a step whose project did not
// resolve: a missing policy reads as the default one, which is what a target with no
// magusfile entry has.
func targetPolicies(p *types.Project) map[string]types.Target {
	if p == nil {
		return nil
	}
	return p.TargetPolicies
}

// TargetEnd passes ctx, not _: the step carries err's message, and a magusfile can throw
// an interpolated credential. Without the context the record redacts against nothing.
func (o stageObserver) TargetEnd(ctx context.Context, name string, elapsed time.Duration, err error) {
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	status := "pass"
	switch {
	case err == nil:
	case o.policies[name].Advisory:
		status = "advisory"
	default:
		status = "fail"
	}
	o.out.emit(ctx, report.RunStep{
		Label: o.label, Target: name, Status: status,
		DurationMs: elapsed.Milliseconds(), Error: errMsg,
	})
}

// dedupeByProject returns one step per ProjectPath (first seen).
func dedupeByProject(steps []cache.Step) []cache.Step {
	seen := make(map[string]struct{}, len(steps))
	out := make([]cache.Step, 0, len(steps))
	for _, s := range steps {
		if _, ok := seen[s.ProjectPath]; ok {
			continue
		}
		seen[s.ProjectPath] = struct{}{}
		out = append(out, s)
	}
	return out
}

func (m *Magus) buildRaceRuntime() *race.Runtime {
	return race.NewRuntime(m.ws.Root)
}

// runReplay re-executes projects and compares output content hashes to detect
// non-determinism (MGS4003). Bypasses cache so spells actually re-execute.
//
// It fails rather than warns: drift gating, cache replay, and regenerate-to-resolve
// merges are each unsound without byte-stability, so there is no useful "warned about it"
// state. Every offender is reported before it returns.
func runReplay(ctx context.Context, ws *types.Workspace, projects []*types.Project, target string,
	byPath map[string]*types.Project, handler TargetHandler,
	out *Sink,
) error {
	// One resolution per project, reused for admission and both snapshots, so the selection
	// loop and the comparison loops cannot disagree about what the outputs are.
	sets := make(map[string][]diff.OutputGlobs, len(projects))
	var replayable []*types.Project
	for _, p := range projects {
		s := outputGlobsByRoot(ws, p, target)
		if len(s) == 0 {
			continue
		}
		sets[p.Path] = s
		replayable = append(replayable, p)
	}
	if len(replayable) == 0 {
		return nil
	}

	var offenders []string
	snapsA := make(map[string]diff.ContentSnap, len(replayable))
	for _, p := range replayable {
		snap, err := diff.HashContent(ctx, sets[p.Path])
		if err != nil {
			// Report and keep going: returning here would skip byte-stability for every
			// remaining project, which is the "gate that checked nothing" this exists to stop.
			out.emit(ctx, report.DeterminismUnchecked{Project: p.Path, Target: target, Error: err.Error()})
			offenders = append(offenders, p.Path)
			continue
		}
		// A target that named its own outputs and produced none broke its promise, so an empty
		// snapshot means the comparison verified nothing. Gated on TargetOutputs for the reason
		// cache.OutputsDeclared documents: an inherited project or spell glob (the typescript
		// spell contributes dist/** to every target) routinely matches nothing, and a
		// check-only target like test would fail for a glob it never claimed.
		if len(snap) == 0 && len(p.TargetOutputs[target]) > 0 {
			out.emit(ctx, report.DeterminismUnchecked{Project: p.Path, Target: target, Globs: formatOutputGlobs(sets[p.Path])})
			offenders = append(offenders, p.Path)
			continue
		}
		snapsA[p.Path] = snap
	}

	for _, p := range replayable {
		// The one executor deliberately left outside cache.RunAside's accounting: this
		// pass exists to bypass the cache so spells re-execute, and routing it through
		// Run would mint a second output ref for a run whose product is a comparison,
		// not a result. Marking the heartbeat is what it can honestly do, so a long
		// replay reads as slow rather than stalled (MGS3012).
		cache.ProgressFromContext(ctx).Record(cache.Mark{Project: p.Path, Target: target, What: "race replay"})
		if err := handler(ctx, byPath[p.Path]); err != nil {
			slog.With(attr.Component("magus")).WarnContext(ctx, "race-replay handler failed", "project", p.Path, "err", err)
		}
	}

	for _, p := range replayable {
		if _, ok := snapsA[p.Path]; !ok {
			continue // already reported above; its pre-snapshot is not comparable
		}
		postSnap, err := diff.HashContent(ctx, sets[p.Path])
		if err != nil {
			out.emit(ctx, report.DeterminismUnchecked{Project: p.Path, Target: target, Error: err.Error()})
			offenders = append(offenders, p.Path)
			continue
		}
		changed := diff.DiffContent(snapsA[p.Path], postSnap)
		if len(changed) == 0 {
			continue
		}
		out.emit(ctx, report.DeterminismMismatch{Project: p.Path, Target: target, DifferingPaths: changed})
		offenders = append(offenders, p.Path)
	}
	if len(offenders) == 0 {
		return nil
	}
	// The per-project diagnostics above already carry the differing paths.
	return types.DiagnosticErrorf(types.NondeterministicOutput,
		"non-deterministic output from %s in %s", target, strings.Join(offenders, ", "))
}

// checkMissingDependencies audits for undeclared dependencies (MGS4004).
// For each written path, finds workspace projects that consume it but weren't dispatched.
//
// scope is the invocation's display label (see TargetLabel), not a target name; the
// parameter is named scope rather than target because there genuinely is no single
// target to attribute a write to here: written comes from race.Runtime.WrittenPaths,
// which is keyed by project only (no per-target breakdown), and one invocation of
// executeStages can cover several target stages at once. report.MissingDependency's
// Target field still carries this label (the best identifier available for which
// run flagged it), so callers reading it should treat it as a run scope, not a target.
func checkMissingDependencies(ctx context.Context, allProjects []*types.Project, dispatched map[string]*types.Project,
	written map[string][]string, scope string, out *Sink,
) {
	if len(written) == 0 {
		return
	}
	for _, consumer := range allProjects {
		if _, isDispatched := dispatched[consumer.Path]; isDispatched {
			continue
		}
		if len(consumer.Sources) == 0 {
			continue
		}
		// Rooted at the absolute dir, the frame written paths are in.
		consumerGlobs := make([]types.Glob, len(consumer.Sources))
		for i, g := range consumer.Sources {
			consumerGlobs[i] = g.Root(filepath.ToSlash(consumer.Dir))
		}
		for producer, paths := range written {
			if producer == consumer.Path {
				continue
			}
			for _, path := range paths {
				if types.MatchGlobs(consumerGlobs, filepath.ToSlash(path)) {
					out.emit(ctx, report.MissingDependency{
						Consumer: consumer.Path,
						Producer: producer,
						Path:     path,
						Target:   scope,
					})
				}
			}
		}
	}
}

// checkOutputOverlap detects projects in the same dispatch that declare the same
// output glob (MGS4002). Runs at graph construction time.
//
// Each cache.Step already carries its own Target, so the overlap is reported against
// the two steps' real targets rather than the whole invocation's scope label. A
// single executeStages call can cover several target stages at once (runResolved
// groups multi-target requests into one call), so a blanket label would misattribute
// the overlap to a target that may not even be one of the two involved.
func checkOutputOverlap(ctx context.Context, steps []cache.Step, out *Sink) {
	for i := 0; i < len(steps); i++ {
		if len(steps[i].Outputs) == 0 {
			continue
		}
		outSet := make(map[string]struct{}, len(steps[i].Outputs))
		for _, o := range steps[i].Outputs {
			outSet[o.Pattern] = struct{}{}
		}
		for j := i + 1; j < len(steps); j++ {
			if len(steps[j].Outputs) == 0 {
				continue
			}
			var overlap []string
			for _, o := range steps[j].Outputs {
				if _, ok := outSet[o.Pattern]; ok {
					overlap = append(overlap, o.Pattern)
				}
			}
			if len(overlap) == 0 {
				continue
			}
			pA, pB := steps[i].ProjectPath, steps[j].ProjectPath
			tA, tB := steps[i].Target, steps[j].Target
			if pA > pB {
				pA, pB = pB, pA
				tA, tB = tB, tA
			}
			target := tA
			if tA != tB {
				target = fmt.Sprintf("%s,%s", tA, tB)
			}
			out.emit(ctx, report.OutputOverlapDetected{
				ProjectA:    pA,
				ProjectB:    pB,
				Target:      target,
				Overlapping: overlap,
			})
		}
	}
}

// loadHistory starts reading the run history in the background and returns the wait for
// it, or nil when volatility is disabled. The file is shared by every workspace on the
// host and runs to megabytes, so decoding it costs as much as the lock, probe and VCS
// work it overlaps.
//
// A history that cannot be read is said once, as an error, by the first wait: the run
// goes on, but it sizes every claim from declarations alone and records nothing, and a
// store an older magus left beside it would otherwise stay unread with no word of why.
// It does not fail the run, because an older magus on the same host recreates that file
// as fast as it is moved aside.
func (m *Magus) loadHistory(ctx context.Context) func() (*forecast.History, error) {
	if !m.cfg.Volatility.Enabled {
		return nil
	}
	var h forecast.History
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		err = h.Load(ctx, m.cfg.HistoryPath)
	}()
	return sync.OnceValues(func() (*forecast.History, error) {
		<-done
		if err != nil {
			m.historySaid.Do(func() {
				slog.With(attr.Component("magus")).ErrorContext(ctx,
					"run history is unreadable, so this run sizes claims from declarations and records no history",
					attr.Error(err))
			})
		}
		return &h, err
	})
}

// measuredRuns waits for the history and snapshots its measured runs. nil, when history
// is disabled or unreadable, leaves every claim at its declaration.
func (m *Magus) measuredRuns(history func() (*forecast.History, error)) *forecast.MeasuredRuns {
	if history == nil {
		return nil
	}
	h, err := history()
	if err != nil {
		return nil
	}
	x := h.MeasuredRuns()
	return &x
}

// buildVolatilityRuntime returns a volatility.Runtime for the current run, or nil when
// history cannot be loaded, which the history's wait has already said.
func (m *Magus) buildVolatilityRuntime(ctx context.Context, retry bool, history func() (*forecast.History, error)) *volatility.Runtime {
	h, err := history()
	if err != nil {
		return nil
	}
	// Only when retrying. affected feeds shouldRetry and nothing else, so computing
	// it for a run that will never retry buys nothing and costs a full affected
	// pass, which every invocation now reaches, since recording is unconditional.
	var affected []string
	if retry {
		if res, err := m.Affected(ctx, ""); err == nil {
			affected = res.Affected
		}
	}
	return volatility.NewRuntime(h, m.cfg.HistoryPath, m.volatilityConfig(), affected, retry)
}

// runTarget executes name on every spell in p and rejects writes into descendant projects.
func (m *Magus) runTarget(ctx context.Context, p *types.Project, name string) error {
	// A spell op's child gets the grants of the spells p binds, so a project without
	// the go spell never reaches the Go caches; see sandbox.WithStep for why the
	// target's own processes keep every spell's.
	scope := make([]string, len(p.ResolvedSpells))
	for i, s := range p.ResolvedSpells {
		scope[i] = s.Name()
	}
	ctx = withEnvSupplier(sandbox.WithStep(ctx, scope, p.TargetPolicies[name].Sandbox), p)
	if err := m.checkEditedSourcesExist(p, name); err != nil {
		return err
	}
	if err := p.CheckNeedsReady(ctx, name, project.DefaultSpellRegistry().All()); err != nil {
		return err
	}
	a := audit.Begin(ctx, p, types.HasCharm(ctx, types.CharmReadWrite))
	// A magusfile target whose body is provably only these calls runs them directly:
	// evaluating the file and its imports to make them costs more than a warm install
	// (docs/magusfile.buzz: ~35ms idle, ~230ms beside three installs starting).
	if slices.Contains(p.DispatchOnlyTargets, name) {
		if ops := findInstallOps(p, name); len(ops) > 0 {
			for _, so := range ops {
				if err := invokeSpell(ctx, p, so.name, so.spell); err != nil {
					return errors.Join(spellError(p, name, types.SpellFailure{Spell: so.spell.Name(), Err: err}), a.Finish(ctx, name))
				}
			}
			return a.Finish(ctx, name)
		}
	}
	err := forEachSpell(ctx, p, name, func(ctx context.Context, s *spells.Spell) error {
		// Load already evaluated this magusfile and knows it does not export name.
		// Invoking it anyway re-evaluates the whole file, and its imports, to learn that.
		if s.Name() == types.MagusfileSpellName {
			if exports, evaluated := m.magusfileExports[p.Path]; evaluated && !slices.Contains(exports, types.Normalize(name)) {
				return nil
			}
		}
		return invokeSpell(ctx, p, name, s)
	})
	return errors.Join(err, a.Finish(ctx, name))
}

// checkEditedSourcesExist refuses a target whose editsExistingSource path or glob matches
// no file. Checked as the target is about to run rather than at load, so a target earlier
// in the same run can still create the file.
func (m *Magus) checkEditedSourcesExist(p *types.Project, target string) error {
	for _, ref := range p.TargetUpdates[target] {
		dir := p.Dir
		if ref.Project != p.Path {
			owner := m.Get(ref.Project)
			if owner == nil {
				continue
			}
			dir = owner.Dir
		}
		if globMatchesAFile(dir, types.Glob{Pattern: ref.Glob, Except: ref.Except}) {
			continue
		}
		return fmt.Errorf("ctx.writesFiles in target %s lists %q with editsExistingSource: true, but no file matches it in project %s: an edited source must already exist: create it, or drop editsExistingSource so the target produces it",
			target, ref.Glob, ref.Project)
	}
	return nil
}

// globMatchesAFile reports whether g, relative to dir, matches at least one file on
// disk; it stops at the first.
func globMatchesAFile(dir string, g types.Glob) bool {
	if !types.IsGlobMeta(g.Pattern) {
		_, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(g.Pattern)))
		return err == nil
	}
	found := errors.New("found")
	err := doublestar.GlobWalk(os.DirFS(dir), g.Pattern, func(path string, d fs.DirEntry) error {
		if d.IsDir() || g.Excludes(path) {
			return nil
		}
		return found
	})
	return errors.Is(err, found)
}

// invokeEvaluation runs one attempt under a fresh evaluation and ends it when the
// attempt returns.
func invokeEvaluation(ctx context.Context, s *spells.Spell, req spells.InvokeRequest) (spells.InvokeResponse, error) {
	eval := types.WithEvalOnce(ctx)
	defer types.EvalOnceFromContext(eval).End()
	return s.Invoke(eval, req)
}

// invokeSpell executes one spell; when a volatility.Runtime is present, failures are eligible for auto-retry.
// Each attempt is one evaluation with its own types.EvalOnce, so every body it runs reads
// one knowledge graph snapshot however many graph members it calls. The evaluation ends
// with the attempt, and a retry builds a new one.
func invokeSpell(ctx context.Context, p *types.Project, name string, s *spells.Spell) error {
	req := spells.InvokeRequest{Target: name, Dir: p.Dir}
	rt := volatility.RuntimeFromContext(ctx)
	if rt == nil {
		resp, err := invokeEvaluation(ctx, s, req)
		if err == nil {
			types.RecordReturn(ctx, p.Path, name, resp.Data)
		}
		return err
	}

	volatileTarget := fmt.Sprintf("%s/%s", s.Name(), name)
	// This pair's own opt-in. Read here because here is the only place that holds
	// both halves of the (project, target) the decision is about; the Runtime holds
	// one answer for the whole run, which is not the same question.
	eligible := p.TargetPolicies[name].RetryOnVolatile
	affected := rt.IsAffected(p.Path)
	start := time.Now()
	// Collect the peak resident memory and CPU time of every process this target
	// runs, so the outcome recorded below carries them alongside its duration. The
	// collector is installed here rather than higher up because the unit that
	// has to fit on one runner is the target, not the invocation.
	step := ctx
	ctx = types.WithExecCost(ctx)
	resp, err := invokeEvaluation(ctx, s, req)
	// Only a SUCCESSFUL invocation's value is recorded. A failed attempt is not
	// snapshotted, so its value has no consumer, and recording it would survive
	// the retry below: a first attempt that failed after returning a value would
	// leave that value behind for a second attempt that succeeded returning none.
	if err == nil {
		types.RecordReturn(ctx, p.Path, name, resp.Data)
	}
	result := forecast.OutcomePass
	attempts := 1
	decision := volatility.Decision{}

	if err != nil {
		decision = rt.Decide(p.Path, volatileTarget, affected, eligible, err)
		if decision.Retry {
			resp2, err2 := invokeEvaluation(ctx, s, req)
			if err2 == nil {
				types.RecordReturn(ctx, p.Path, name, resp2.Data)
			}
			attempts = 2
			if err2 == nil {
				result = forecast.OutcomeVolatile
				err = nil
			} else {
				result = forecast.OutcomeFail
				err = err2
			}
		} else {
			result = forecast.OutcomeFail
		}
	}

	// Reported only when a process actually reported one: an unmeasured target
	// must stay zero in the record so a reader can tell it apart from a
	// measured-and-tiny one.
	outcome := measuredOutcome(ctx, start, result)
	outcome.AffectedByDiff, outcome.Attempts = affected, attempts
	// The cache step's own collector, which its session record reads, sees these
	// processes only through this hand-over: the collector above hides them from it.
	types.RecordPeakRSS(step, outcome.MaxRSSBytes)
	types.RecordCPUMs(step, outcome.CPUMs)
	rt.Record(p.Path, volatileTarget, outcome)

	if decision.Retry {
		status := "retry_failed"
		if result == forecast.OutcomeVolatile {
			status = "retried_volatile"
		} else if rt.IsRegression(p.Path, volatileTarget) {
			status = "suspected_regression"
		}
		// Said out loud on every host, because the two outputs below reach almost
		// nobody: the annotation needs a live CI annotator (Nop everywhere else) and
		// the report record needs --report. Without this a target failed, silently
		// reran, passed, and the run came back green with the first attempt's output
		// collapsed, which is precisely the unnoticed volatile target annotateVolatility
		// exists to prevent, going unnoticed anyway.
		slog.With(attr.Component("magus")).WarnContext(ctx, "volatile target retried",
			slog.String("project", p.Path),
			slog.String("target", volatileTarget),
			slog.String("status", status),
			slog.String("reason", string(decision.Reason)),
			slog.Float64("score", rt.Score(p.Path, volatileTarget)))

		annotateVolatility(p.Path, volatileTarget, status, rt)

		if rw := report.WriterFromContext(ctx); rw != nil {
			_ = report.Record(rw, report.VolatilityCall{
				Project:         p.Path,
				Target:          volatileTarget,
				Status:          status,
				Attempts:        attempts,
				RetryReason:     string(decision.Reason),
				VolatilityScore: rt.Score(p.Path, volatileTarget),
			})
		}
	} else if decision.Reason == volatility.ReasonNonRetryable {
		// retry_on_volatile was on and stood down, which the report says rather than leave
		// a failure that reads as one nobody tried again.
		if rw := report.WriterFromContext(ctx); rw != nil {
			_ = report.Record(rw, report.VolatilityCall{
				Project:         p.Path,
				Target:          volatileTarget,
				Status:          "not_retried",
				Attempts:        attempts,
				RetryReason:     string(decision.Reason),
				VolatilityScore: rt.Score(p.Path, volatileTarget),
			})
		}
	}

	return err
}

// measuredOutcome is one run's outcome, read from the collector under ctx and
// the run options executeStages sizes claims by. A target no process measured
// stays zero, so a reader tells it apart from a measured and tiny one.
func measuredOutcome(ctx context.Context, start time.Time, result forecast.OutcomeResult) forecast.Outcome {
	shape := forecast.NewShape(types.CharmsFromContext(ctx), project.ExtraArgs(ctx))
	return forecast.Outcome{
		Result:      result,
		DurationMs:  time.Since(start).Milliseconds(),
		At:          time.Now(),
		MaxRSSBytes: types.PeakRSS(ctx),
		CPUMs:       types.CPUMs(ctx),
		Slots:       budget.SlotsHeld(ctx),
		Curve:       types.Curve(ctx),
		Charms:      shape.Charms,
		ArgsHash:    shape.ArgsHash,
	}
}

// recordInline runs invoke, an inline member's body under the collector
// RunInline gave it, and records its outcome as a step run of it would.
// ctx.needs reaches only magusfile targets, so the key names that spell.
func recordInline(ctx context.Context, p *types.Project, name string, invoke func(context.Context) error) error {
	rt := volatility.RuntimeFromContext(ctx)
	if rt == nil {
		return invoke(ctx)
	}
	start := time.Now()
	err := invoke(ctx)
	result := forecast.OutcomePass
	if err != nil {
		result = forecast.OutcomeFail
	}
	outcome := measuredOutcome(ctx, start, result)
	outcome.AffectedByDiff, outcome.Attempts = rt.IsAffected(p.Path), 1
	rt.Record(p.Path, fmt.Sprintf("%s/%s", types.MagusfileSpellName, name), outcome)
	return err
}

// annotateVolatility surfaces a retried target as a GitHub Actions warning
// annotation, so it appears on the pull request rather than only in a log
// nobody opens when the job comes back green.
//
// A retry that succeeded is the case worth annotating: the job passes, so
// nothing else tells the reviewer that a target needed two attempts, and
// an unnoticed volatile target is how a suite decays into one nobody
// trusts. Gated on the user's opt-in and on actually running under
// Actions, so no other host ever sees a workflow command.
func annotateVolatility(project, target, status string, rt *volatility.Runtime) {
	if !rt.Config().Annotate {
		return
	}
	_ = annotate.Detect().Annotate(annotate.Annotation{
		Level:   annotate.LevelWarning,
		Title:   "magus: volatile target",
		File:    project,
		Message: fmt.Sprintf("%s %s: %s (volatility %.2f)", project, target, status, rt.Score(project, target)),
	})
}

// gateDrift runs fn, then answers for any declared output it moved.
//
// It asks whether THIS CHANGE moved them, not merely whether they moved. A generated file
// can be stale because the author edited its source and did not regenerate (their problem,
// and the gate's reason to exist) or because it arrived stale on the base, from a merge
// whose own CI never finished. Failing the second case bills whoever opens the next pull
// request for a decision they were not party to, and they cannot fix it without committing
// bytes they did not produce.
//
// That distinction is not a policy: there is no setting that restores blaming the wrong
// person. policy decides only what happens to drift that IS this change's; see
// types.DriftPolicy.
//
// Skipped when dir has no VCS, so the guard never blocks a non-repo checkout.
func (m *Magus) gateDrift(ctx context.Context, p *types.Project, target string, policy types.DriftPolicy, fn func() error) error {
	dir := p.Dir
	// Hash the declared outputs on both sides rather than asking the VCS what is dirty
	// afterwards. "Is the tree dirty now" answers a different question: an output you
	// already had uncommitted reads as this run's doing, and the gate blames the target for
	// your own work in progress. Bytes that did not move are not drift, however dirty the
	// tree around them is.
	//
	// diff.HashContent expands the globs exactly as the cache snapshot does, so the gate and
	// the cache cannot disagree about what a declared output IS.
	globs := []diff.OutputGlobs{{Root: dir, Globs: p.AllOutputs(), Nested: m.ws.NestedDirs(dir)}}
	before, err := diff.HashContent(ctx, globs)
	if err != nil {
		return fmt.Errorf("%s: %s is drift-gated but its declared outputs could not be read: %w", dir, target, err)
	}
	if err := fn(); err != nil {
		return err
	}
	after, err := diff.HashContent(ctx, globs)
	if err != nil {
		return fmt.Errorf("%s: %s is drift-gated but its declared outputs could not be re-read: %w", dir, target, err)
	}
	moved := diff.DiffContent(before, after)
	if len(moved) == 0 {
		return nil
	}
	// Resolve the active VCS (git/hg/sl/jj) rather than shelling out to git, so the
	// cleanliness gate works under any backend.
	//
	// Resolved from the WORKSPACE ROOT with the workspace's own options, matching every
	// other vcs.Resolve call site in the tree. Resolving from the project dir instead detects
	// a backend only when the marker sits in that exact directory, because claimsExist stats
	// the path it is given and does not walk up. A project nested below an .hg/.sl/.jj root
	// then matches nothing, falls through to the default git driver, and the gate fails with
	// "git could not report working-tree status" on a perfectly healthy Mercurial workspace.
	// Passing empty options compounds it by ignoring a configured vcs.name / vcs.enabled.
	//
	// The outcomes below are deliberately not collapsed, following the rule this file
	// already applies to a missing ci target: "definitely absent" and "could not tell" are
	// different answers, and only the first is safe to read as a pass. A target reaches
	// here because it declares output, so it has already claimed those bytes are a function
	// of its inputs; reporting "clean" when the check never ran would silently retract that.
	res, err := vcs.Resolve(ctx, m.ws.Root, "", m.ws.VCSOptions)
	if err != nil {
		// Resolve fails only for an explicitly requested VCS that does not exist
		// (MAGUS_VCS_NAME naming an unknown backend). That is misconfiguration, not
		// an absent VCS, and silently skipping it would hide the typo forever.
		return fmt.Errorf("%s: %s is drift-gated but the VCS could not be resolved: %w", dir, target, err)
	}
	// VCS disabled, or NO backend claimed the root. The second half is what actually keeps
	// magus usable outside a repository (a container build, an extracted tarball): Resolve
	// never hands back a nil driver for that case (it falls back to git and reports
	// VCSSourceDefault), so testing res.VCS alone promised a no-op that could not happen,
	// and an unversioned tree hard-failed here instead. An explicitly requested backend is
	// deliberately not covered: asking for one and not having it is worth failing over.
	if res.VCS == nil || res.Source == types.VCSSourceDefault {
		return nil
	}
	// Only TRACKED outputs can be stale. An ignored one (a build artifact, a bundle, a
	// dist/ tree) is rewritten by every run by design, and "drift" is not a thing it can
	// have: there is no committed form for it to disagree with. Gating those was this
	// check's first false positive, on a `ci` target whose build legitimately rewrites its
	// own gen/ tree.
	tracked, terr := res.VCS.TrackedFiles(ctx, dir, moved)
	if terr != nil {
		return fmt.Errorf("%s: %s is drift-gated but %s could not say which outputs are tracked, so drift was not verified: %w",
			dir, target, res.VCS.Name(), terr)
	}
	moved = tracked
	if len(moved) == 0 {
		return nil
	}

	// moved is already scoped to declared outputs by the globs it was hashed from. It is
	// classified anyway, because SplitExplainedOutputs needs each path's owning project to
	// ask whether that project's sources moved in this change.
	classified, err := m.ClassifyFiles(ctx, moved)
	if err != nil {
		return fmt.Errorf("%s: %s is drift-gated but its changed paths could not be classified, so drift was not verified: %w",
			dir, target, err)
	}
	mine, theirs := types.SplitExplainedOutputs(classified, types.SourcesChangedSinceBase(ctx, m, res, m.ws.Root))
	if len(mine) == 0 && len(theirs) == 0 {
		return nil
	}

	// theirs is drift no source change in this branch accounts for. Report it and carry on:
	// naming it keeps it visible without making it this author's gate to satisfy.
	if len(theirs) > 0 {
		code, msg := types.ClassifyDrift(false, types.MagusVersionFromContext(ctx))
		_ = annotate.Detect().Annotate(annotate.Annotation{
			Level:   annotate.LevelWarning,
			Title:   "magus: pre-existing drift",
			File:    dir,
			Code:    string(code),
			Message: fmt.Sprintf("%s: %s did not cause this - %s:\n%s", target, msg, code, strings.Join(theirs, "\n")),
		})
	}
	if len(mine) == 0 {
		return nil
	}
	stale := fmt.Sprintf("%s: %s left declared output stale; re-run with the rw charm (%s:rw) and commit:\n%s%s",
		dir, target, target, strings.Join(mine, "\n"), driftDetail(ctx, res, dir, mine))
	if !policy.Fails() {
		_ = annotate.Detect().Annotate(annotate.Annotation{
			Level:   annotate.LevelWarning,
			Title:   "magus: drift",
			File:    dir,
			Message: stale,
		})
		return nil
	}
	return &types.OutputDriftError{Project: p.Path, Target: target, Message: stale}
}

// driftDetail is the diff of what moved, appended to the gate's message.
//
// Names alone were not enough twice running: one of them turned out to be a server auth
// token captured into a docs example, which no filename could have shown. This gate fires
// where its reader has a CI log and no tree, so the bytes have to travel with the verdict.
//
// Bounded, because a generated JSON file is one enormous line and would bury a small,
// readable drift somewhere else in the list. Best effort: a backend that cannot produce a
// diff still gets the names.
func driftDetail(ctx context.Context, res types.VCSResolution, dir string, paths []string) string {
	body, err := res.VCS.DirtyDiff(ctx, dir, paths)
	if err != nil || body == "" {
		return ""
	}
	const cap = 4000
	if len(body) > cap {
		body = body[:cap] + "\n... truncated; the full diff is in this run's captured log"
	}
	return "\n\nwhat changed on this runner:\n" + body
}

// targetHandler returns the handler for a target, wrapped in the drift gate when its
// policy asks for one.
//
// Every target, not the two names this used to hard-code: whether output can go stale is a
// property of declaring output, and `preflight`/`generate` were never more than the two
// places it had been noticed. A workspace whose `build` writes a committed artifact had no
// way to gate it.
func (m *Magus) targetHandler(name string) TargetHandler {
	return func(ctx context.Context, p *types.Project) error {
		pol := p.TargetPolicies[name]
		ctx, cancel := m.withTargetDeadline(ctx, pol)
		defer cancel()
		// The cancellation every target composed beneath this one inherits, fixed here so
		// it carries THIS unit's ceiling and nothing a composed member declares later; see
		// cache.SharedStepContext.
		ctx = cache.WithSharedStepBase(ctx)
		started := time.Now()
		// The ceiling is annotated here as well as one layer down, because the layer
		// down only sees a MAGUSFILE body: a spell-backed target reaches neither that
		// closure nor its message. CeilingExceededError leaves an already-coded error
		// alone, so a target covered by both is still reported once.
		run := func() error {
			return types.CeilingExceededError(ctx, m.runTarget(ctx, p, name), name,
				pol.TimeoutDuration(), time.Since(started))
		}
		// rw is the charm that says "keep what you wrote", so there is nothing to gate:
		// the write was the point.
		if types.HasCharm(ctx, types.CharmReadWrite) {
			return run()
		}
		if !pol.Drift.Gates(declaresOutput(p, name)) {
			return run()
		}
		return m.gateDrift(ctx, p, name, pol.Drift, run)
	}
}

// declaresOutput reports whether running target writes committed bytes in p: the
// project-wide globs, or the ctx.writesFiles refs of target or any same-project target
// its chain composes.
//
// The chain is the part that matters. A composed member runs inside its composer's body
// and never reaches targetHandler itself, so its outputs are gated here or nowhere.
// Measured 2026-09-23: every libs/* generate composes an index-generate that writes
// MAGUS.md, declares nothing of its own, and so rewrote a stale committed index in CI and
// passed; five of them stayed stale on main.
func declaresOutput(p *types.Project, target string) bool {
	if len(p.Outputs) > 0 {
		return true
	}
	found := false
	_ = types.WalkChain(p, target, nil, func(v types.ChainVisit) error {
		if len(v.Project.TargetOutputs[v.Target]) > 0 {
			found = true
		}
		return nil
	})
	return found
}

// withTargetDeadline bounds one target's execution by the tighter of the target's own
// declared timeout and config.TargetTimeout, and is a pass-through when neither is set.
//
// The runaway guard: a magusfile is code, so a non-terminating loop is writable by
// accident and nothing else reclaims a CI runner that hit one. The Buzz VM samples
// cancellation on loop back edges (vm.checkCancel), so a spinning target notices
// without a check per instruction.
//
// The deadline covers the whole target, subprocesses included, which is why the
// workspace-wide setting is off by default: a value near a legitimate target's
// runtime fails builds that were fine. A per-target ceiling is opted into one target
// at a time, so it may be tight where the workspace-wide one cannot.
//
// A magusfile target is also bounded one layer down, where a ctx.needs-composed body
// can carry its own ceiling (internal/interp.declaredTimeout). This site is what
// covers a SPELL-backed target, which never reaches that closure; both are the same
// context deadline, so a target covered twice is bounded twice.
func (m *Magus) withTargetDeadline(ctx context.Context, pol types.Target) (context.Context, context.CancelFunc) {
	d := m.cfg.TargetTimeout
	if own := pol.TimeoutDuration(); own > 0 && (d <= 0 || own < d) {
		d = own
	}
	if d <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

// makeSpellFilteredHandler returns a handler that runs name on a single named spell.
func (*Magus) makeSpellFilteredHandler(name, spellName string) TargetHandler {
	return func(ctx context.Context, p *types.Project) error {
		return forSpellNamed(ctx, p, name, spellName, func(ctx context.Context, s *spells.Spell) error {
			return invokeSpell(ctx, p, name, s)
		})
	}
}

// captureRunRecords installs the run's diagnostic sink and degraded run on ctx. The sink
// forwards each diagnostic to the report stream. record, at run end, persists them to the
// knowledge graph's @runtime shard and writes the degraded record.
func (m *Magus) captureRunRecords(ctx context.Context, w *report.Writer) (_ context.Context, record func()) {
	diag := &diagCollector{report: w}
	ctx = types.WithDiagnosticSink(ctx, diag)
	ctx, _ = types.WithDegradedRun(ctx)
	cacheDir := resolveCacheDir(m.Root(), m.cfg)
	return ctx, func() {
		// The degraded record is the run's report to CI, not cache state, so it is
		// written with cache writes off too.
		recordDegradedRun(ctx, cacheDir)
		if cacheImmutable(m.cfg) {
			return
		}
		if evs := diag.snapshot(); len(evs) > 0 {
			if err := knowledge.RecordRuntimeEvents(cacheDir, evs); err != nil {
				slog.With(attr.Component("magus")).DebugContext(ctx, "could not persist runtime diagnostics", attr.Error(err))
			}
		}
	}
}

// recordDegradedRun writes the run's line and each degraded cause it met under
// cacheDir. The line is written with nothing met too, so a reader tells a clean
// run from one that never recorded.
func recordDegradedRun(ctx context.Context, cacheDir string) {
	run := recorder.InvocationIDFromContext(ctx)
	if run == "" {
		run = recorder.NewInvocationID()
	}
	met := types.DegradedMet(ctx)
	if err := cache.RecordDegraded(ctx, cacheDir, run, time.Now(), met); err != nil {
		slog.With(attr.Component("magus")).WarnContext(ctx, "this run's degraded record was not written, so no later step sees what it went without",
			slog.Int("causes", len(met)), attr.Error(err))
	}
}

// diagCollector is the run-scoped diagnostic sink: it forwards each captured
// diagnostic to the report stream and retains the set for the run to persist to the
// knowledge graph's @runtime shard. One capture, two consumers. Concurrency-safe.
type diagCollector struct {
	mu     sync.Mutex
	events []types.DiagnosticEvent
	report *report.Writer // forward target; nil when no report is configured (Record is a no-op)
}

func (d *diagCollector) Record(ev types.DiagnosticEvent) {
	d.mu.Lock()
	d.events = append(d.events, ev)
	d.mu.Unlock()
	_ = report.Record(d.report, report.DiagnosticEmitted{Unit: ev.Unit, Code: string(ev.Code), Message: ev.Message})
}

// snapshot returns a copy of the collected events for persistence at run end.
func (d *diagCollector) snapshot() []types.DiagnosticEvent {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]types.DiagnosticEvent(nil), d.events...)
}

// diagnosticCaptureOption records a failed target's DiagnosticError to the run's
// sink, tagged with the target's identity, via the same EmitDiagnostic path a deep
// emission site uses. This is the primary capture point: a diagnostic that fails a
// target surfaces here as the run error, with s.ProjectPath/s.Target in hand.
func diagnosticCaptureOption(ctx context.Context) cache.RunOption {
	return cache.OnResult(func(s *cache.Step, _ *cache.Result, err error) {
		if ev, ok := diagEventFromError(s.ProjectPath, s.Target, err); ok {
			types.EmitDiagnostic(ctx, ev)
		}
	})
}

// diagEventFromError extracts a DiagnosticEvent from a target's run error when it
// is a coded DiagnosticError, tagging it with the target's identity. Returns
// ok=false for a nil or uncoded error (a plain build failure is not a diagnostic
// event). The event keeps the docs page the raise captured.
func diagEventFromError(projectPath, target string, err error) (types.DiagnosticEvent, bool) {
	unit := projectPath
	if target != "" {
		unit += ":" + target
	}
	return types.ErrorDiagnosticEvent(err, unit)
}

// charmedTarget renders "target:charm,..." the way cache.reproTarget does for an
// executed step, so a dry run and a real run print the same repro command.
func charmedTarget(target string, charms []string) string {
	if len(charms) == 0 {
		return target
	}
	return fmt.Sprintf("%s:%s", target, strings.Join(charms, ","))
}

// attributeRun gives a run an invocation identity when nothing upstream gave it one, so
// the work it dispatches can recognize the resources this run already holds.
//
// The CLI's run and affected paths call BeginInvocation, which does this and opens the
// event journal besides. Every other entry point reaches runResolved without either
// (`magus x`, the MCP run and run_affected tools, and any embedder calling Run or
// RunAffected directly), and an anonymous run is not merely unlogged. Ancestry is how a
// descendant recognizes an ancestor's machine claim and its locks: with an empty
// ancestors list, a cross-project dispatch takes a SECOND claim against memory the parent
// already reserved, then queues behind the parent that is blocked waiting for it. That is
// the deadlock measured on 2026-09-08, reachable from every entry point but the two the
// CLI covers.
//
// Deliberately NOT a journal. The journal is the CLI's to own: it fans out live handlers
// and session facts this has no way to reproduce, and it has a second half this shape
// cannot carry at all, since a journal needs its finish, flush and close and all this
// returns is a ctx. Identity is the half that is a correctness property rather than an
// observability one.
//
// The consequence, and it is accepted: every non-CLI run carries an invocation id that
// resolves to no journal file, while lock owner records and machine claims record that id. A
// reader who follows one there finds nothing, and the id is still doing its job, which is
// to let a descendant recognize this run's claims.
func attributeRun(ctx context.Context) context.Context {
	if recorder.InvocationIDFromContext(ctx) != "" {
		return ctx
	}
	// Adopt the ancestry a parent magus passed down BEFORE appending self, the way
	// cmd/magus/main.go does at its entry point. Appending self to an empty list leaves a
	// one-element list that ancestorInvocations strips straight back to empty, and the
	// fallbacks that read the environment fire only when ctx carries none
	// (internal/cache/machine_gate.go, lock.go): stamping first silences them and leaves
	// the run blind to the very ancestor this identity exists to recognize.
	if len(types.InvocationAncestorsFromContext(ctx)) == 0 {
		ctx = types.WithInvocationAncestors(ctx, spawn.AncestorsFromEnv())
	}
	id := recorder.NewInvocationID()
	return types.AppendInvocationAncestor(recorder.WithInvocationID(ctx, id), os.Getpid(), id)
}
