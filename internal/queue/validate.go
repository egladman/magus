package queue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/internal/queue/types"
	"github.com/egladman/magus/internal/sys/mem"
	magustypes "github.com/egladman/magus/types"
)

// Validator is the read-only step of a queue run. It executes the changes' code (the
// gate and the regeneration run on candidates) and so must never hold a credential that
// can write. It calls no [types.Provider] at all, and nothing it produces is trusted further:
// an [Applier] rebuilds each candidate itself before merging it.
type Validator struct {
	// Only, when set, validates that one change: the changes beneath it in its
	// partition are merged under it and gated with it, so a green gate covers them too.
	// This is how a CI system spreads one plan's candidates over separate jobs.
	Only string
	// Parallel caps the candidates being built or gated at once across every partition,
	// so many disjoint partitions do not each start Depth builds. Zero means
	// runtime.NumCPU().
	Parallel int
	// Regenerate rewrites the generated files a change touches or conflicts in on each
	// candidate. Nil leaves them as merged, which is only right when nothing generates
	// them.
	Regenerate types.RegenerateFunc
	Events     *Events

	vcs     types.BuildVCS
	clone   Clone
	gate    types.Gate
	out     *VerdictStream
	facts   types.BuildFacts
	scratch string
}

// NewValidator builds candidates in cl with v under scratch, gates them with gate, and
// records each verdict in out the moment it is decided, so an Applier can start on it
// once the stream ends. scratch must be absolute and outside cl.Root, where a checkout
// would be discovered as a second copy of the repository.
func NewValidator(v types.BuildVCS, cl Clone, gate types.Gate, out *VerdictStream, f types.BuildFacts, scratch string) (*Validator, error) {
	switch {
	case v == nil || gate == nil || out == nil || f == nil:
		return nil, errors.New("validator needs a VCS, a gate, a verdict stream and build facts")
	case cl.check() != nil:
		return nil, cl.check()
	case !filepath.IsAbs(scratch):
		return nil, fmt.Errorf("scratch directory %q is not absolute", scratch)
	}
	return &Validator{vcs: v, clone: cl, gate: gate, out: out, facts: f, scratch: scratch}, nil
}

// nativeQueueError refuses a plan whose provider builds candidates in a merge queue of
// its own. magus builds none there; plain `magus run ci` checks the provider's
// candidate.
type nativeQueueError struct{ Provider string }

func (e *nativeQueueError) Error() string {
	return fmt.Sprintf("provider %q builds candidates in its own merge queue, so magus builds none: run the check on its candidate with plain `magus run ci`", e.Provider)
}

// Run validates plan's admitted changes, or only v.Only, and ends the stream once every
// verdict is recorded. Partitions run side by side. An error stops its partition alone,
// except an [unjudgedError], which stops every one. Either way the stream gets no end
// record, so apply reads none of it and every change waits for the next run.
func (v *Validator) Run(ctx context.Context, plan types.Plan) error {
	return v.runPlan(ctx, plan, slog.Default(), mem.Watch)
}

func (v *Validator) runPlan(ctx context.Context, plan types.Plan, log *slog.Logger, watch func(context.Context, func(mem.Reading))) error {
	if v.Parallel < 0 {
		return fmt.Errorf("parallel %d must not be negative", v.Parallel)
	}
	if err := plan.Check(); err != nil {
		return err
	}
	if plan.NativeQueue != "" {
		return &nativeQueueError{Provider: plan.NativeQueue}
	}
	if log.Enabled(ctx, slog.LevelDebug) {
		defer watchMemoryPressure(ctx, log, watch)()
	}
	if err := v.run(ctx, plan); err != nil {
		return err
	}
	return v.out.End(plan.BaseCommit)
}

// watchMemoryPressure reports host readings from the parent while gates run. Its
// caller joins the watcher before releasing the validation's log and verdict streams.
func watchMemoryPressure(ctx context.Context, log *slog.Logger, watch func(context.Context, func(mem.Reading))) func() {
	watchCtx, cancel := context.WithCancel(ctx)
	var group sync.WaitGroup
	group.Go(func() {
		watch(watchCtx, func(r mem.Reading) {
			log.WarnContext(watchCtx, "host memory pressure during queue validation",
				slog.Int64("available_bytes", r.AvailableBytes), slog.Int64("total_bytes", r.TotalBytes),
				slog.Int64("swap_used_bytes", r.SwapUsedBytes), slog.Int64("swap_growth_bytes", r.SwapGrowthBytes))
		})
	})
	return func() {
		cancel()
		group.Wait()
	}
}

func (v *Validator) run(ctx context.Context, plan types.Plan) error {
	ctx, abort := context.WithCancelCause(ctx)
	defer abort(nil)
	n := v.Parallel
	if n == 0 {
		n = runtime.NumCPU()
	}
	r := &validation{Validator: v, plan: plan, slots: make(chan struct{}, n), bases: map[string]*baseGate{},
		allUnits: sync.OnceValues(func() ([]string, error) { return v.facts.AllUnits(ctx) })}
	defer func() {
		if err := removeCheckoutsUnder(context.WithoutCancel(ctx), v.vcs, v.clone.Root, v.scratch); err != nil {
			v.Events.Emit(Event{Kind: EventNotice, Reason: fmt.Sprintf("remove checkouts under %s: %s", v.scratch, err.Error())})
		}
	}()
	if v.Only != "" {
		if gi, pos, ok := find(plan, v.Only); ok {
			r.fetch(ctx, plan.Partitions[gi][:pos+1])
		}
		return r.only(ctx)
	}
	r.fetch(ctx, slices.Concat(plan.Partitions...))
	var wg sync.WaitGroup
	errs := make([]error, len(plan.Partitions))
	for gi, g := range plan.Partitions {
		wg.Go(func() {
			errs[gi] = r.pipeline(ctx, gi, g)
			if unjudged := (*unjudgedError)(nil); errors.As(errs[gi], &unjudged) {
				abort(unjudged)
			}
		})
	}
	wg.Wait()
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		// The other partitions stopped on the abort; their errors only echo it.
		return cause
	}
	return errors.Join(errs...)
}

type validation struct {
	*Validator
	plan     types.Plan
	slots    chan struct{} // one per candidate being built or gated
	allUnits func() ([]string, error)

	mu    sync.Mutex
	bases map[string]*baseGate // by onto and units

	fetched map[string]error // each change's head fetch, by change id; read-only once filled
}

// fetch makes every head of cs present before any hook runs: git fetches no object the
// store already holds, so a fetch after a hook wrote the store would take the hook's
// object for the head. Each change's failure waits for its candidate to report it.
func (r *validation) fetch(ctx context.Context, cs []types.Change) {
	r.fetched = make(map[string]error, len(cs))
	for _, c := range cs {
		r.fetched[c.ID] = fetchHead(ctx, r.vcs, r.clone, c)
	}
}

// baseGate is the gate on the commit red candidates were built onto, run once for every
// change it answers.
type baseGate struct {
	once  sync.Once
	red   bool
	fault types.Fault
	err   error
}

// units is what the hooks run on c's candidate take: its affected set when that is a
// proof, else every unit. all reports the second, named by the build tool.
func (r *validation) units(c types.Change) (units []string, all bool, err error) {
	if proven(c) {
		return c.Affected, false, nil
	}
	units, err = r.allUnits()
	if err != nil {
		return nil, false, fmt.Errorf("every unit: %w", err)
	}
	return units, true, nil
}

type flight struct {
	change types.Change
	cand   types.Candidate // zero when building it was refused
	onto   string
	after  string // change beneath it, "" at the bottom
	depth  int
	cancel context.CancelFunc
	done   chan outcome
	// resolved names the source files auto-resolution settled in cand, "" for none.
	resolved string
	// merged is cand's merge before its regeneration, which cand is when the
	// regeneration committed nothing.
	merged string
	// covers are the flights beneath this one, lowest first, that its gate gates with it.
	covers []*flight
}

type outcome struct {
	green   bool
	summary string
	fault   types.Fault
	refused *types.RefusedError // building the candidate refused the change rather than a red gate
	err     error
	took    time.Duration
	argv    []string
	code    *int
}

// stackHold is the wait of a change stacked on one that is not green this run.
type stackHold struct {
	code   types.Code
	reason string
}

func waitingBelow(id string) stackHold {
	return stackHold{code: types.CodeWaitBelow, reason: fmt.Sprintf("stacked on #%s, which did not validate this run", id)}
}

// pipeline runs one partition's speculative candidates. Up to Depth are in flight, each
// built onto the one below; their gates run concurrently and are consumed in order.
// When the lowest is green its change is decided and the window slides up; when it is
// red its change is kicked back (everything beneath it validated), or waits when what
// it was built onto is red as well, and every candidate above, all built onto it, is
// rebuilt onto what did validate. A refused candidate is red the same way, and is
// attributed only once it is lowest. A
// change stacked on one that is not green this run, or whose candidate did not build,
// waits, and is never built onto what lacks the change beneath it.
func (r *validation) pipeline(ctx context.Context, group int, pending []types.Change) error {
	onto, ontoID := r.plan.BaseCommit, ""
	held := map[string]stackHold{} // changes not green this run: what their stacks wait with
	var inflight []*flight
	defer func() {
		for _, f := range inflight {
			r.ground(ctx, f)
		}
	}()
	for {
		for len(inflight) < r.plan.Depth && len(pending) > 0 {
			c := pending[0]
			pending = pending[1:]
			if h, ok := r.stackedHold(c, held, inflight); ok {
				held[c.ID] = h
				if h.code != types.CodeWaitBelowKicked {
					held[c.ID] = waitingBelow(c.ID)
				}
				if err := r.decide(types.Verdict{Change: c, Decision: types.DecisionWait, Code: h.code, Reason: h.reason}); err != nil {
					return err
				}
				continue
			}
			f := &flight{change: c, onto: onto, after: ontoID, depth: len(inflight) + 1, done: make(chan outcome, 1)}
			for _, below := range slices.Backward(inflight) {
				if below.cand.Commit != "" { // a refused candidate is nothing to build onto
					f.onto, f.after = below.cand.Commit, below.change.ID
					break
				}
			}
			queued, err := r.launch(ctx, group, f)
			if err != nil {
				return err
			}
			if queued {
				inflight = append(inflight, f)
			} else {
				held[c.ID] = waitingBelow(c.ID)
			}
		}
		if len(inflight) == 0 {
			return nil
		}
		head := inflight[0]
		inflight = inflight[1:]
		out := <-head.done
		head.cancel()
		r.discard(ctx, head.cand)
		if out.err != nil {
			return fmt.Errorf("gate %s: %w", head.change.Label(), out.err)
		}
		decision, err := r.verdict(ctx, head, out, true)
		if err != nil {
			return err
		}
		green := decision == types.DecisionMerge
		switch decision {
		case types.DecisionKick:
			held[head.change.ID] = stackHold{code: types.CodeWaitBelowKicked, reason: kickedBelow(head.change.ID)}
		case types.DecisionWait:
			held[head.change.ID] = waitingBelow(head.change.ID)
		case types.DecisionMerge, types.DecisionMerged:
		}
		if !green && head.cand.Commit == "" {
			continue // nothing above was built onto a refused candidate
		}
		if !green {
			requeue := make([]types.Change, 0, len(inflight)+len(pending))
			for _, f := range inflight {
				r.ground(ctx, f)
				requeue = append(requeue, f.change)
			}
			inflight = nil
			pending = append(requeue, pending...)
			continue
		}
		onto, ontoID = head.cand.Commit, head.change.ID
	}
}

// stackedHold is the wait of c when the change it is stacked on is held this run, or is in
// flight with no candidate to build c onto.
func (r *validation) stackedHold(c types.Change, held map[string]stackHold, inflight []*flight) (stackHold, bool) {
	if c.Below == "" {
		return stackHold{}, false
	}
	if h, ok := held[c.Below]; ok {
		if h.code == types.CodeWaitBelowKicked {
			return h, true
		}
		return waitingBelow(c.Below), true
	}
	for _, f := range inflight {
		if f.change.ID == c.Below && f.cand.Commit == "" {
			return waitingBelow(c.Below), true
		}
	}
	return stackHold{}, false
}

// launch builds f's candidate and starts its gate, reporting whether f joined the
// flights. A conflict or a wait is decided on the spot and leaves the window; a refused
// candidate joins with its red outcome already in hand.
func (r *validation) launch(ctx context.Context, group int, f *flight) (bool, error) {
	if err := r.acquire(ctx); err != nil {
		return false, err
	}
	cand, err := r.candidate(ctx, f)
	if err == nil {
		f.cand = cand
		r.start(ctx, group, f)
		return true, nil
	}
	r.release()
	var refused *types.RefusedError
	if errors.As(err, &refused) {
		f.cancel = func() {}
		f.done <- outcome{refused: refused, summary: refused.Reason}
		return true, nil
	}
	return false, r.hold(f, err)
}

// hold decides a wait for a build error that says nothing against the change, and
// returns the error as it stands when it is the machine's.
func (r *validation) hold(f *flight, err error) error {
	var wait *waitError
	switch conf, ok := asConflict(err); {
	case ok:
		// Planning proved it merges onto the base alone, so it conflicts with a change
		// ahead of it. The next run sees that change merged.
		return r.decide(types.Verdict{Change: f.change, Decision: types.DecisionWait, Code: types.CodeWaitConflictAhead,
			Reason: conflictAhead(f.after, conf), Paths: conf.paths})
	case errors.As(err, &wait):
		return r.decide(types.Verdict{Change: f.change, Decision: types.DecisionWait, Code: wait.code, Reason: wait.reason})
	}
	return fmt.Errorf("build the candidate of %s onto %s: %w", f.change.Label(), short(f.onto), err)
}

// only builds v.Only's chain one candidate at a time and gates the top on every unit the
// chain reaches. Green covers each change beneath it. Red on top of changes gated only
// together cannot be pinned on the top change, so it waits rather than kicking its author.
func (r *validation) only(ctx context.Context) error {
	gi, pos, ok := find(r.plan, r.Only)
	if !ok {
		return fmt.Errorf("%s is not an admitted change of the plan", r.Only)
	}
	onto, after := r.plan.BaseCommit, ""
	var built []types.Candidate
	defer func() {
		for _, cand := range built {
			r.discard(ctx, cand)
		}
	}()
	skipped := map[string]bool{}
	var chain []*flight
	for i, c := range r.plan.Partitions[gi][:pos+1] {
		f := &flight{change: c, onto: onto, after: after, depth: len(built) + 1, done: make(chan outcome, 1)}
		if skipped[c.Below] {
			if i < pos {
				skipped[c.ID] = true
				continue
			}
			h := waitingBelow(c.Below)
			return r.decide(types.Verdict{Change: c, Decision: types.DecisionWait, Code: h.code, Reason: h.reason})
		}
		cand, err := r.candidate(ctx, f)
		if err != nil {
			if i < pos {
				skipped[c.ID] = true
				continue // its own run decides it; the chain skips it, as the pipeline does
			}
			var refused *types.RefusedError
			if errors.As(err, &refused) {
				_, err := r.verdict(ctx, f, outcome{refused: refused, summary: refused.Reason}, len(built) == 0)
				return err
			}
			return r.hold(f, err)
		}
		built = append(built, cand)
		f.cand = cand
		if i < pos {
			chain = append(chain, f)
			onto, after = cand.Commit, c.ID
			continue
		}
		f.covers = chain
		if err := r.acquire(ctx); err != nil {
			return err
		}
		r.start(ctx, gi, f)
		out := <-f.done
		f.cancel()
		if out.err != nil {
			return fmt.Errorf("gate %s: %w", c.Label(), out.err)
		}
		decision, err := r.verdict(ctx, f, out, f.depth == 1)
		if err != nil || decision != types.DecisionMerge {
			return err
		}
		return r.cover(ctx, f)
	}
	return nil
}

// cover records a merge on each change top's green gate covers, as top's chain built it.
func (r *validation) cover(ctx context.Context, top *flight) error {
	for _, f := range top.covers {
		v := types.Verdict{Change: f.change, After: f.after, Onto: f.onto, CandidateCommit: f.cand.Commit, Method: f.change.Method,
			Depth: f.depth, Decision: types.DecisionMerge, Reason: f.resolved, Result: types.ResultPassed, CoveredBy: top.change.ID}
		if err := r.decideGreen(ctx, v, f); err != nil {
			return err
		}
	}
	return nil
}

// candidate builds f's change's candidate onto f.onto, regenerated with v.Regenerate,
// and the gate runs on what the regeneration committed, whatever code it ran. An
// Applier reproduces those bytes with the base's own regeneration where it can prove
// that runs none of the change's code, and otherwise checks the bundle of them its
// verdict carries.
//
// What auto-resolution settled is recorded on f, for its verdict to name.
func (r *validation) candidate(ctx context.Context, f *flight) (types.Candidate, error) {
	c := f.change
	if err, ok := r.fetched[c.ID]; !ok || err != nil {
		if !ok {
			err = errors.New("its head was not fetched before the hooks ran")
		}
		return types.Candidate{}, fmt.Errorf("fetch %s: %w", c.Label(), err)
	}
	s := candidateSpec{clone: r.clone, facts: r.facts, onto: f.onto, change: c, scratch: r.scratch, date: r.plan.CommitDate}
	b, err := buildMerge(ctx, r.vcs, s)
	if err == nil && len(b.resolved) > 0 {
		f.resolved = resolvedNote(b.resolved)
		r.Events.Emit(Event{Kind: EventResolved, Change: c.ID, Commit: b.Commit, Reason: f.resolved})
	}
	f.merged = b.Commit
	if err != nil || r.Regenerate == nil {
		return b.Candidate, err
	}
	if b.Commit, err = r.regenerate(ctx, s, b); err != nil {
		r.discard(ctx, b.Candidate)
		return types.Candidate{}, err
	}
	return b.Candidate, nil
}

func (r *validation) regenerate(ctx context.Context, s candidateSpec, b built) (string, error) {
	units, all, err := r.units(s.change)
	if err != nil {
		return "", err
	}
	regenerate := func(ctx context.Context, g types.Regeneration) error {
		g.AllUnits = all
		return r.Regenerate(ctx, g)
	}
	return regenerateIn(ctx, r.vcs, s, b, regenerate, units)
}

func (r *validation) acquire(ctx context.Context) error {
	select {
	case r.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *validation) release() { <-r.slots }

// start runs f's gate in the background; the slot acquired for f is released when the
// gate returns.
func (r *validation) start(ctx context.Context, group int, f *flight) {
	fctx, cancel := context.WithCancel(ctx)
	f.cancel = cancel
	r.Events.Emit(Event{Kind: EventGate, Change: f.change.ID, Partition: new(group), Commit: f.cand.Commit, Depth: f.depth})
	go func() {
		defer r.release()
		start := time.Now()
		res, err := r.validate(fctx, f)
		f.done <- outcome{green: res.Green, summary: res.Summary, fault: res.Fault, err: err, took: time.Since(start), argv: res.Argv, code: res.ExitCode}
	}()
}

// validate gates f's candidate. A candidate that reaches no unit has nothing to gate.
func (r *validation) validate(ctx context.Context, f *flight) (types.GateResult, error) {
	units, all, err := r.gateUnits(f)
	if err != nil || len(units) == 0 {
		return types.GateResult{Green: err == nil}, err
	}
	cand := f.cand
	cand.AllUnits = all
	return r.gate.Validate(ctx, cand, units)
}

// gateUnits is what f's gate takes: the units of its change and of every change it
// covers, or every unit when any of their sets is no proof.
func (r *validation) gateUnits(f *flight) ([]string, bool, error) {
	if len(f.covers) == 0 {
		return r.units(f.change)
	}
	var union []string
	for _, c := range slices.Concat(f.covers, []*flight{f}) {
		if !proven(c.change) {
			return r.units(c.change)
		}
		union = append(union, c.change.Affected...)
	}
	slices.Sort(union)
	return slices.Compact(union), false, nil
}

// baseRed reports whether the gate is red on onto itself for c: a red there is not c's to
// fix. Each onto and set of units is gated once a run, however many changes ask.
func (r *validation) baseRed(ctx context.Context, onto string, c types.Change) (red bool, fault types.Fault, err error) {
	units, all, err := r.units(c)
	if err != nil {
		return false, types.FaultNone, err
	}
	key := fmt.Sprintf("%s\x00%t\x00%s", onto, all, strings.Join(units, "\x00"))
	r.mu.Lock()
	b, ok := r.bases[key]
	if !ok {
		b = &baseGate{}
		r.bases[key] = b
	}
	r.mu.Unlock()
	b.once.Do(func() {
		if b.err = r.acquire(ctx); b.err != nil {
			return
		}
		defer r.release()
		r.Events.Emit(Event{Kind: EventNotice, Change: c.ID, Commit: onto,
			Reason: fmt.Sprintf("gating %s without #%s to tell whether its red is its own", short(onto), c.ID)})
		cand, err := checkout(ctx, r.vcs, r.clone.Root, r.scratch, "base", onto)
		if err != nil {
			b.err = fmt.Errorf("check out %s: %w", short(onto), err)
			return
		}
		defer r.discard(ctx, cand)
		cand.AllUnits = all
		res, err := r.gate.Validate(ctx, cand, units)
		b.red, b.fault, b.err = !res.Green, res.Fault, err
	})
	return b.red, b.fault, b.err
}

// baseHold is a wait the gate on the base earns, and the machine fault behind
// it when the wait is for one.
type baseHold struct {
	stackHold
	fault types.Fault
}

// baseWait is the wait the base earns a red change, false when the red is its
// own. A machine fault on either gate is not the change's red or the base's.
func (r *validation) baseWait(ctx context.Context, f *flight, out outcome) (baseHold, bool, error) {
	red, baseFault, err := r.baseRed(ctx, f.onto, f.change)
	if err != nil {
		return baseHold{}, false, fmt.Errorf("gate %s without %s: %w", short(f.onto), f.change.Label(), err)
	}
	onto := ontoName(r.plan.Base, f.onto, f.after)
	switch fault := cmp.Or(out.fault, baseFault); {
	case fault != types.FaultNone:
		cause, err := fault.Cause()
		if err != nil {
			return baseHold{}, false, fmt.Errorf("gate %s: %w", f.change.Label(), err)
		}
		reason := fmt.Sprintf("the gate failed on it, and the machine was at fault (%s), though %s is green without it; run it again", cause, onto)
		if red {
			reason = fmt.Sprintf("the gate failed on it and on %s without it, and the machine was at fault (%s); run it again", onto, cause)
		}
		return baseHold{stackHold{types.CodeWaitMachineFault, reason}, fault}, true, nil
	case red:
		return baseHold{stackHold: stackHold{types.CodeWaitBaseRed, fmt.Sprintf("the gate failed on it and on %s without it; retried once that is green", onto)}}, true, nil
	}
	return baseHold{}, false, nil
}

// verdict decides a gated or refused change. attributable says everything beneath the
// candidate is validated, so a red is the change's own unless the gate is red on what the
// candidate was built onto as well.
func (r *validation) verdict(ctx context.Context, f *flight, out outcome, attributable bool) (types.Decision, error) {
	v := types.Verdict{Change: f.change, After: f.after, Onto: f.onto, CandidateCommit: f.cand.Commit, Method: f.change.Method,
		Depth: f.depth, DurationMS: out.took.Milliseconds(), Argv: out.argv, ExitCode: out.code, Result: types.ResultPassed}
	if out.refused == nil {
		for _, below := range f.covers {
			v.Covers = append(v.Covers, below.change.ID)
		}
	}
	if !out.green {
		v.Result = types.ResultFailed
		what := "the gate failed"
		v.Code = types.CodeKickRed
		if out.refused != nil {
			what, v.Code, v.Paths = "building its candidate failed", types.CodeKickRefused, out.refused.Paths
		}
		if !attributable {
			v.Decision, v.Code, v.Paths = types.DecisionWait, types.CodeWaitBehind, nil
			v.Reason = fmt.Sprintf("%s on top of #%s, which no gate validated alone; retried once one does", what, f.after)
			return v.Decision, r.decide(v)
		}
		if out.refused == nil {
			hold, waits, err := r.redOnBase(ctx, f, &out)
			if err != nil {
				return 0, err
			}
			if waits {
				v.Decision, v.Code, v.Reason = types.DecisionWait, hold.code, hold.reason
				return v.Decision, r.decide(v)
			}
		}
		v.Decision = types.DecisionKick
		v.Reason = fmt.Sprintf("%s: %s", what, out.summary)
		remedy := ""
		if out.refused != nil {
			remedy = out.refused.Remedy
		} else if out.summary != "" {
			v.Reason = out.summary
		}
		v.Report = failureReport(r.plan.Base, f.change.Head, f.onto, f.after, v.Reason, remedy)
		if f.resolved != "" {
			v.Report += fmt.Sprintf(`
Building the candidate %s; the gate ran on that merge.
`, f.resolved)
		}
		return v.Decision, r.decide(v)
	}
	v.Decision, v.Reason = types.DecisionMerge, f.resolved
	return v.Decision, r.decideGreen(ctx, v, f)
}

// decideGreen records v, a merge on f, with f's regenerated candidate beside it when
// the regeneration committed anything.
func (r *validation) decideGreen(ctx context.Context, v types.Verdict, f *flight) error {
	if f.merged == "" || f.merged == f.cand.Commit {
		return r.decide(v)
	}
	bundle, cleanup, err := r.bundle(ctx, f)
	if err != nil {
		return fmt.Errorf("bundle the candidate of %s: %w", f.change.Label(), err)
	}
	defer cleanup()
	return r.decideWithBundle(v, bundle)
}

// redOnBase is the wait a red candidate earns from the base, false when the
// red is its own. A machine fault that cost [maxFaultWaits] waits in a row is
// its own: out.summary then names the fault.
func (r *validation) redOnBase(ctx context.Context, f *flight, out *outcome) (stackHold, bool, error) {
	hold, waits, err := r.baseWait(ctx, f, *out)
	if err != nil || !waits {
		return stackHold{}, false, err
	}
	if hold.fault == types.FaultNone {
		return hold.stackHold, true, nil
	}
	n, err := r.out.FaultWaits(f.change)
	if err != nil {
		return stackHold{}, false, fmt.Errorf("count the machine-fault waits of %s: %w", f.change.Label(), err)
	}
	if n < maxFaultWaits {
		return hold.stackHold, true, nil
	}
	cause, err := hold.fault.Cause()
	if err != nil {
		return stackHold{}, false, err
	}
	out.summary = fmt.Sprintf("the gate failed on it with the machine at fault (%s) on %d runs in a row, so it is sent back rather than waited on again", cause, maxFaultWaits+1)
	return stackHold{}, false, nil
}

// bundle writes f's regenerated candidate, on the merge beneath it, to a file under
// the scratch directory, which the returned func removes.
func (r *validation) bundle(ctx context.Context, f *flight) (string, func(), error) {
	dir, err := os.MkdirTemp(r.scratch, "bundle-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	file := filepath.Join(dir, f.change.ID+bundleSuffix)
	if err := r.vcs.Bundle(ctx, r.clone.Root, file, magustypes.BundleRange{Base: f.merged, Head: f.cand.Commit}); err != nil {
		cleanup()
		return "", nil, err
	}
	return file, cleanup, nil
}

// ground stops a flight's gate, waits for it, and removes its checkout.
func (r *validation) ground(ctx context.Context, f *flight) {
	f.cancel()
	<-f.done
	r.discard(ctx, f.cand)
}

func (r *validation) discard(ctx context.Context, cand types.Candidate) {
	if err := discard(ctx, r.vcs, r.clone.Root, cand); err != nil {
		r.Events.Emit(Event{Kind: EventNotice, Reason: fmt.Sprintf("remove checkout %s: %s", cand.Dir, err.Error())})
	}
}

// decide records v. A verdict the Applier would refuse to read is refused here, where
// the step that wrote it can say so.
func (r *validation) decide(v types.Verdict) error { return r.decideWithBundle(v, "") }

// decideWithBundle is decide, recording bundle beside the verdict; "" records none.
func (r *validation) decideWithBundle(v types.Verdict, bundle string) error {
	v.BaseCommit = r.plan.BaseCommit
	if v.Result == "" {
		v.Result = types.ResultUntested
	}
	if err := v.Check(); err != nil {
		return err
	}
	r.Events.Emit(Event{Kind: EventDecided, Change: v.Change.ID, Decision: v.Decision, Code: v.Code, Reason: v.Reason,
		Commit: v.CandidateCommit, Depth: v.Depth, DurationMS: v.DurationMS})
	if err := r.out.Record(v, bundle); err != nil {
		return fmt.Errorf("record the verdict on %s: %w", v.Change.Label(), err)
	}
	if err := r.out.NoteFaultWait(context.Background(), v.Change, v.Code == types.CodeWaitMachineFault); err != nil {
		return fmt.Errorf("count the machine-fault waits of %s: %w", v.Change.Label(), err)
	}
	return nil
}

func conflictAhead(after string, conf sourceConflict) string {
	with := "the commit it was merged onto"
	if after != "" {
		with = fmt.Sprintf("#%s ahead of it", after)
	}
	reason := fmt.Sprintf("conflicts with %s in %s; retried once it merges", with, joinPaths(conf.paths))
	if note := declinedNote(conf.declined); note != "" {
		reason += "; " + note
	}
	return reason
}

// failureReport says what failed on which commits. How to run it again, the files at
// issue and how to queue the change again are the provider's to render from the kick.
func failureReport(base, head, onto, after, failed, remedy string) string {
	report := fmt.Sprintf("The merge queue built this change at `%s` onto %s, and %s.\n", short(head), ontoName(base, onto, after), failed)
	if remedy != "" {
		report += fmt.Sprintf("\n%s\n", remedy)
	}
	return report
}

// ontoName names the commit a candidate was built onto: the base's, or the candidate of
// the change validated beneath it.
func ontoName(base, onto, after string) string {
	if after != "" {
		return fmt.Sprintf("the candidate of #%s (`%s`)", after, short(onto))
	}
	return fmt.Sprintf("`%s` at `%s`", base, short(onto))
}

// joinPaths names paths in a report, each a [types.CodeSpan]: a file name is the
// author's to choose, and a report is Markdown.
func joinPaths(paths []string) string {
	shown := make([]string, 0, min(len(paths), 5))
	for _, p := range paths[:min(len(paths), 5)] {
		shown = append(shown, types.CodeSpan(p))
	}
	if len(paths) > 5 {
		return fmt.Sprintf("%s and %d more", strings.Join(shown, ", "), len(paths)-5)
	}
	return strings.Join(shown, ", ")
}
