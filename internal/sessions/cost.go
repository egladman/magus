package sessions

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/internal/agent/model"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/types"
)

// followWithin is how many main-thread calls after an advisory a spawn still counts as
// the agent acting on it.
const followWithin = 10

// costAdviceRules are the cost rules whose advice a spawn answers. spawn-names-model is
// absent: it asks for a model to be named, not for work to move.
var costAdviceRules = []string{
	"root-context-budget",
	"root-heavy-command",
	"root-result-cap",
	"root-repeat",
	"spawn-above-model-tier",
}

// costSection names one cost section. A section nobody could measure is listed under
// Cost.NotMeasured by its name instead of being left out or zeroed.
type costSection string

const (
	costRootContext costSection = "root_context"
	costDelegable   costSection = "delegable"
	costSpawns      costSection = "spawns"
	costAdvisories  costSection = "advisories"
	costShadow      costSection = "shadow"
	costDollars     costSection = "dollars"
	costRepeats     costSection = "repeats"
)

// costSections are the sections in the order they print.
var costSections = []costSection{costRootContext, costDelegable, costSpawns, costAdvisories, costShadow, costDollars, costRepeats}

// label is how the text view names s.
func (s costSection) label() string { return strings.ReplaceAll(string(s), "_", " ") }

// tokens counts model tokens and chars counts tool-result characters. They print alike,
// and the two types keep one from being summed into or printed as the other.
type (
	tokens int64
	chars  int64
)

func (n tokens) String() string { return abbreviate(int64(n)) }

func (n chars) String() string { return abbreviate(int64(n)) }

// costSpawn is one subagent the session started.
type costSpawn struct {
	At    time.Time
	Model string
}

// Cost is the cost half of `magus session show`. Every section is a pointer or a
// slice that is absent when it could not be measured, and NotMeasured says why, so an
// unmeasured section never reads as a measured zero.
type Cost struct {
	Usage       *UsageReport           `json:"usage,omitempty"`
	RootContext *rootContext           `json:"root_context,omitempty"`
	Delegable   *delegableShare        `json:"delegable,omitempty"`
	Spawns      *spawnTally            `json:"spawns,omitempty"`
	Advisories  *advisoryOutcome       `json:"advisories,omitempty"`
	Shadow      []shadowTally          `json:"shadow,omitempty"`
	Dollars     *dollarEstimate        `json:"dollars,omitempty"`
	Repeats     []RepeatRun            `json:"repeats,omitempty"`
	NotMeasured map[costSection]string `json:"not_measured,omitempty"`
}

// UsageReport sums disjoint responses. Children partition the same observations
// as their parent. Estimates use the current model table, independent of billing.
type UsageReport struct {
	PriceSource  string                  `json:"price_source,omitempty"`
	Observations int                     `json:"observations"`
	Input        int64                   `json:"input"`
	CacheRead    int64                   `json:"cache_read"`
	CacheWrite5m int64                   `json:"cache_write_5m"`
	CacheWrite1h int64                   `json:"cache_write_1h"`
	Output       int64                   `json:"output"`
	EstimatedUSD float64                 `json:"estimated_usd"`
	Unpriced     int                     `json:"unpriced"`
	Gaps         int                     `json:"gaps"`
	Children     map[string]*UsageReport `json:"children,omitempty"`
}

func (r *UsageReport) add(u session.Usage, usd float64, priced bool) {
	r.Observations++
	r.Input += u.Input
	r.CacheRead += u.CacheRead
	r.CacheWrite5m += u.CacheWrite5m
	r.CacheWrite1h += u.CacheWrite1h
	r.Output += u.Output
	r.EstimatedUSD += usd
	if !priced {
		r.Unpriced++
	}
	if u.Gap {
		r.Gaps++
	}
}

func priceUsage(t model.Table, id string, u session.Usage) (float64, bool) {
	p, ok := t.Price(id)
	if !ok || id == "" || u.Input+u.Output+u.CacheRead+u.CacheWrite5m+u.CacheWrite1h == 0 ||
		u.Input > 0 && p.Input <= 0 || u.CacheRead > 0 && p.CacheRead <= 0 ||
		u.CacheWrite5m > 0 && p.CacheWrite5m <= 0 || u.CacheWrite1h > 0 && p.CacheWrite1h <= 0 ||
		u.Output > 0 && p.Output <= 0 {
		return 0, false
	}
	total := float64(u.Input)*float64(p.Input) + float64(u.CacheRead)*float64(p.CacheRead) +
		float64(u.CacheWrite5m)*float64(p.CacheWrite5m) + float64(u.CacheWrite1h)*float64(p.CacheWrite1h) +
		float64(u.Output)*float64(p.Output)
	return total * p.Multiplier(u.Input+u.CacheRead+u.CacheWrite5m+u.CacheWrite1h) / 1e6, true
}

// usagePath keeps a transcript's claim out of the observed job totals. A
// missing field in an old marker cannot be filled in from a transcript.
func usagePath(ev session.AgentEvent) []string {
	u, a := ev.Usage, ev.Assignment
	if a != nil && (u.Job != "" && u.Job != a.Job ||
		u.Generation > 0 && u.Generation != a.Generation ||
		u.Attempt > 0 && u.Attempt != a.Attempt ||
		u.Submission > 0 && u.Submission != a.Submission) {
		return []string{"assignment conflict"}
	}
	if a == nil || a.Job == "" || a.ExecutionID == "" || a.Generation <= 0 || a.Attempt <= 0 || a.Submission <= 0 {
		return []string{"unattributed"}
	}
	return []string{
		"spawn job " + a.Job,
		fmt.Sprintf("generation %d", a.Generation),
		fmt.Sprintf("attempt %d", a.Attempt),
		fmt.Sprintf("submission %d", a.Submission),
		"execution " + a.ExecutionID,
	}
}

// SummarizeUsage joins loaded child sessions by explicit parent IDs. Only
// exclusive response counts belong here, never inclusive parent counters.
func SummarizeUsage(fold session.Fold, id string, table model.Table) *UsageReport {
	type stream struct{ host, id string }
	children := map[stream][]stream{}
	events := map[stream][]session.AgentEvent{}
	parents := map[stream]stream{}
	var queue []stream
	for sid, ev := range session.EachAgentEvent(fold) {
		if ev.Kind != session.EventUsage || ev.Usage == nil {
			continue
		}
		k := stream{ev.Host, sid}
		if sid == id && events[k] == nil {
			queue = append(queue, k)
		}
		if parent := ev.Usage.Parent; parent != "" {
			p := stream{ev.Host, parent}
			if prior, ok := parents[k]; ok && prior != p {
				parents[k] = stream{} // conflicting parents cannot own this stream
			} else {
				parents[k] = p
			}
		}
		events[k] = append(events[k], ev)
	}
	for child, parent := range parents {
		if parent.id == "" {
			continue
		}
		children[parent] = append(children[parent], child)
		if parent.id == id && events[parent] == nil {
			queue = append(queue, parent)
		}
	}
	root := UsageReport{PriceSource: "current model table"}
	seen := map[stream]bool{}
	for len(queue) > 0 {
		k := queue[0]
		queue = queue[1:]
		if seen[k] {
			continue
		}
		seen[k] = true
		queue = append(queue, children[k]...)
		for _, ev := range events[k] {
			u := *ev.Usage
			usd, priced := priceUsage(table, ev.Agent.Model, u)
			path := make([]string, 0, 10)
			path = append(path, "host "+k.host)
			path = append(path, usagePath(ev)...)
			path = append(path, "session "+k.id, "phase "+cmp.Or(u.Phase, "unknown"), "model "+cmp.Or(ev.Agent.Model, "unknown"), "response "+ev.Ref)
			r := &root
			r.add(u, usd, priced)
			for _, key := range path {
				if r.Children == nil {
					r.Children = map[string]*UsageReport{}
				}
				if r.Children[key] == nil {
					r.Children[key] = &UsageReport{}
				}
				r = r.Children[key]
				r.add(u, usd, priced)
			}
		}
	}
	if root.Observations == 0 {
		return nil
	}
	return &root
}

// rootContext is the prompt size the main thread sent across its calls.
type rootContext struct {
	Peak    tokens   `json:"peak"`
	P50     tokens   `json:"p50"`
	Samples int      `json:"samples"`
	Models  []string `json:"models,omitempty"`
}

// delegableShare is the part of the main thread's tool-result characters that came from
// work a subagent could have done in its place. ByClass counts characters.
type delegableShare struct {
	Chars   chars         `json:"chars"`
	Total   chars         `json:"total"`
	ByClass []CountedName `json:"by_class,omitempty"`
}

// Share is Chars as a fraction of Total, 0 when every observed result was empty.
func (d delegableShare) Share() float64 {
	if d.Total == 0 {
		return 0
	}
	return float64(d.Chars) / float64(d.Total)
}

// spawnTally counts the session's spawns by the model each declared, "" for none.
type spawnTally struct {
	Total   int           `json:"total"`
	ByModel []CountedName `json:"by_model,omitempty"`
}

// advisoryOutcome counts the cost advisories the main thread was given and how many it
// answered with a spawn within Within calls.
type advisoryOutcome struct {
	Given    int `json:"given"`
	Followed int `json:"followed"`
	Within   int `json:"within"`
}

// Ignored is how many advisories no spawn answered.
func (a advisoryOutcome) Ignored() int { return a.Given - a.Followed }

// shadowTally is what one profile would have decided across the main thread's calls,
// whatever profile was in force, counted by decision.
type shadowTally struct {
	Profile   types.GuardProfile       `json:"profile"`
	Decisions map[verdict.Decision]int `json:"decisions"`
}

// String renders t as its profile and a count of every decision: defer, advise, ask and deny
// always, then any other decision recorded.
func (t shadowTally) String() string {
	declared := verdict.Decision("").Values()
	counts := make([]string, 0, len(declared)+len(t.Decisions))
	for _, d := range declared {
		counts = append(counts, fmt.Sprintf("%d %s", t.Decisions[verdict.Decision(d)], d))
	}
	for _, d := range slices.Sorted(maps.Keys(t.Decisions)) {
		if !slices.Contains(declared, string(d)) {
			counts = append(counts, fmt.Sprintf("%d %s", t.Decisions[d], d))
		}
	}
	return fmt.Sprintf("%s %s", t.Profile, strings.Join(counts, "/"))
}

// dollarEstimate is the cache-read price of the main thread's context alone: a floor,
// since it leaves out cache writes, uncached input, output and every subagent.
type dollarEstimate struct {
	Billing  types.AgentBilling `json:"billing"`
	Calls    int                `json:"calls"`
	FloorUSD float64            `json:"floor_usd"`
}

const noCallFacts = "the activity log holds no per-call facts for this session"

// SummarizeCost folds one session's trail into the cost sections. tr is nil when this
// checkout's trail holds nothing for the session, in which case no section is measured.
// tr is not modified.
func SummarizeCost(tr *Activity, table model.Table) *Cost {
	c := &Cost{NotMeasured: map[costSection]string{}}
	if tr == nil {
		for _, s := range costSections {
			c.NotMeasured[s] = "this checkout's activity log holds nothing for the session"
		}
		return c
	}
	spawns := sessionSpawns(tr)
	c.Spawns = spawnsByModel(spawns)

	// The root is the main thread; a call of unknown thread is never counted as the root's.
	calls := slices.Clone(tr.Calls)
	slices.SortStableFunc(calls, func(a, b activityCall) int { return a.At.Compare(b.At) })
	var main []activityCall
	unknown := 0
	for _, call := range calls {
		switch call.Thread {
		case types.AgentThreadMain:
			main = append(main, call)
		case types.AgentThreadUnknown:
			unknown++
		case types.AgentThreadSub:
		}
	}
	noMain := noCallFacts
	if len(calls) > 0 && len(main) == 0 {
		noMain = fmt.Sprintf("no call is known to be on the main thread (%d of unknown thread)", unknown)
	}

	c.RootContext = buildRootContext(main)
	switch {
	case c.RootContext != nil:
	case len(main) == 0:
		c.NotMeasured[costRootContext] = noMain
	default:
		c.NotMeasured[costRootContext] = "no main-thread call reported a context size"
	}

	c.Delegable = sumDelegable(main)
	switch {
	case c.Delegable != nil:
	case len(main) == 0:
		c.NotMeasured[costDelegable] = noMain
	default:
		c.NotMeasured[costDelegable] = "no main-thread call carries a result size"
	}

	if len(main) > 0 {
		c.Advisories = tallyAdvisories(main, spawns)
	} else {
		c.NotMeasured[costAdvisories] = noMain
	}

	c.Shadow = tallyShadow(main)
	if c.Shadow == nil {
		c.NotMeasured[costShadow] = "no call recorded what each profile would have decided"
	}

	est, why := estimateDollars(main, table)
	c.Dollars = est
	if est == nil {
		c.NotMeasured[costDollars] = why
	}
	c.Repeats = tr.Repeats
	if !slices.ContainsFunc(calls, func(call activityCall) bool { return call.ToolMs > 0 && call.ResultDigest != "" }) {
		c.NotMeasured[costRepeats] = "no tool-time row carried a result digest, so a repeated answer cannot be told from a changed one"
	}
	if len(c.NotMeasured) == 0 {
		c.NotMeasured = nil
	}
	return c
}

func sessionSpawns(tr *Activity) []costSpawn {
	out := make([]costSpawn, 0, len(tr.Spawns))
	for _, sp := range tr.Spawns {
		out = append(out, costSpawn{At: sp.At, Model: sp.DeclaredModel})
	}
	return out
}

func spawnsByModel(spawns []costSpawn) *spawnTally {
	tally := map[string]int{}
	for _, sp := range spawns {
		tally[sp.Model]++
	}
	return &spawnTally{Total: len(spawns), ByModel: Counted(tally)}
}

func buildRootContext(main []activityCall) *rootContext {
	var sizes []tokens
	models := map[string]bool{}
	for _, call := range main {
		if call.ContextTokens > 0 {
			sizes = append(sizes, tokens(call.ContextTokens))
			if call.ContextModel != "" {
				models[call.ContextModel] = true
			}
		}
	}
	if len(sizes) == 0 {
		return nil
	}
	slices.Sort(sizes)
	rc := &rootContext{Peak: sizes[len(sizes)-1], P50: sizes[(len(sizes)-1)/2], Samples: len(sizes)}
	for m := range models {
		rc.Models = append(rc.Models, m)
	}
	slices.Sort(rc.Models)
	return rc
}

// sumDelegable sums the result sizes the main thread's calls observed, nil when none
// observed one.
func sumDelegable(main []activityCall) *delegableShare {
	var total, delegable chars
	observed := false
	byClass := map[string]int{}
	for _, call := range main {
		if call.ResultChars == nil {
			continue
		}
		observed = true
		total += chars(*call.ResultChars)
		if call.DelegableClass != "" {
			delegable += chars(*call.ResultChars)
			byClass[string(call.DelegableClass)] += *call.ResultChars
		}
	}
	if !observed {
		return nil
	}
	return &delegableShare{Chars: delegable, Total: total, ByClass: Counted(byClass)}
}

func tallyAdvisories(main []activityCall, spawns []costSpawn) *advisoryOutcome {
	out := &advisoryOutcome{Within: followWithin}
	for i, call := range main {
		if call.Decision != verdict.Advise || !slices.Contains(costAdviceRules, call.Rule) {
			continue
		}
		out.Given++
		var deadline time.Time
		if j := i + followWithin; j < len(main) {
			deadline = main[j].At
		}
		if slices.ContainsFunc(spawns, func(sp costSpawn) bool {
			return !sp.At.Before(call.At) && (deadline.IsZero() || !sp.At.After(deadline))
		}) {
			out.Followed++
		}
	}
	return out
}

// tallyShadow tallies each profile's decisions across the main thread's calls. An unset
// decision is an allow, as a rule's zero verdict is.
func tallyShadow(main []activityCall) []shadowTally {
	byProfile := map[types.GuardProfile]map[verdict.Decision]int{}
	for _, call := range main {
		for p, d := range call.Shadow {
			if byProfile[p] == nil {
				byProfile[p] = map[verdict.Decision]int{}
			}
			byProfile[p][cmp.Or(d, verdict.Defer)]++
		}
	}
	if len(byProfile) == 0 {
		return nil
	}
	out := make([]shadowTally, 0, len(byProfile))
	for p, decisions := range byProfile {
		out = append(out, shadowTally{Profile: p, Decisions: decisions})
	}
	slices.SortFunc(out, func(a, b shadowTally) int { return cmp.Compare(a.Profile.Rank(), b.Profile.Rank()) })
	return out
}

// estimateDollars prices the main thread's context through [model.Table.PriceContext], the
// arithmetic a job's recorded outcome is priced by too, and returns its reason instead when
// the price would be a guess.
func estimateDollars(main []activityCall, table model.Table) (*dollarEstimate, string) {
	facts := make([]types.AgentFacts, len(main))
	for i, call := range main {
		facts[i] = call.AgentFacts
	}
	if !slices.ContainsFunc(facts, func(f types.AgentFacts) bool { return f.ContextTokens > 0 }) {
		return nil, "no main-thread call reported a context size"
	}
	floor, why := model.PriceContext(table, facts)
	if why != "" {
		return nil, why
	}
	return &dollarEstimate{Billing: types.AgentBillingMetered, Calls: floor.Calls, FloorUSD: floor.USD}, ""
}

func RenderCost(w io.Writer, c *Cost) {
	fmt.Fprintln(w, "\nCost, with the root as the main thread:")
	if u := c.Usage; u != nil {
		estimate := "cost unknown"
		if u.Unpriced < u.Observations {
			estimate = fmt.Sprintf("$%.8f for priced responses", u.EstimatedUSD)
		}
		fmt.Fprintf(w, "  Loaded usage: %d observations, %d input, %d cache reads, %d 5m cache writes, %d 1h cache writes, %d output, %s (%s, %d unpriced, %d gaps)\n",
			u.Observations, u.Input, u.CacheRead, u.CacheWrite5m, u.CacheWrite1h, u.Output, estimate, u.PriceSource, u.Unpriced, u.Gaps)
	}
	line := func(s costSection, text string) {
		if why, no := c.NotMeasured[s]; no {
			fmt.Fprintf(w, "  %-16s not measured: %s\n", s.label(), why)
			return
		}
		fmt.Fprintf(w, "  %-16s %s\n", s.label(), text)
	}
	if rc := c.RootContext; rc != nil {
		line(costRootContext, fmt.Sprintf("peak %s, p50 %s over %d call(s)%s", rc.Peak, rc.P50, rc.Samples, modelSuffix(rc.Models)))
	} else {
		line(costRootContext, "")
	}
	if d := c.Delegable; d != nil {
		text := fmt.Sprintf("%.0f%% of %s result chars", d.Share()*100, d.Total)
		if len(d.ByClass) > 0 {
			parts := make([]string, 0, len(d.ByClass))
			for _, k := range d.ByClass {
				parts = append(parts, fmt.Sprintf("%s %s", k.Name, chars(k.Count)))
			}
			text += fmt.Sprintf(" (%s)", strings.Join(parts, ", "))
		}
		line(costDelegable, text)
	} else {
		line(costDelegable, "")
	}
	if sp := c.Spawns; sp != nil {
		text := "none"
		if sp.Total > 0 {
			parts := make([]string, 0, len(sp.ByModel))
			for _, m := range sp.ByModel {
				parts = append(parts, fmt.Sprintf("%s %d", cmp.Or(m.Name, "none declared"), m.Count))
			}
			text = fmt.Sprintf("%d: %s", sp.Total, strings.Join(parts, ", "))
		}
		line(costSpawns, text)
	} else {
		line(costSpawns, "")
	}
	if a := c.Advisories; a != nil {
		line(costAdvisories, fmt.Sprintf("%d given, %d followed by a spawn within %d calls, %d ignored", a.Given, a.Followed, a.Within, a.Ignored()))
	} else {
		line(costAdvisories, "")
	}
	if len(c.Shadow) > 0 {
		parts := make([]string, 0, len(c.Shadow))
		for _, t := range c.Shadow {
			parts = append(parts, t.String())
		}
		line(costShadow, strings.Join(parts, "; "))
	} else {
		line(costShadow, "")
	}
	if d := c.Dollars; d != nil {
		line(costDollars, fmt.Sprintf("$%.2f floor: cache reads of the root's %d model call(s), metered", d.FloorUSD, d.Calls))
	} else {
		line(costDollars, "")
	}
	line(costRepeats, repeatsText(c.Repeats))
}

// repeatsText states the runs as facts. No threshold applies: that is policy's.
func repeatsText(runs []RepeatRun) string {
	if len(runs) == 0 {
		return "none"
	}
	most, turns := 0, 0
	var ms int64
	for _, run := range runs {
		most = max(most, run.Count)
		turns += run.Count - 1
		ms += run.ToolMs
	}
	return fmt.Sprintf("%d run(s) of one call with one answer, longest %d, %d repeat turn(s), %dms tool time", len(runs), most, turns, ms)
}

func modelSuffix(models []string) string {
	if len(models) == 0 {
		return ""
	}
	return ", " + strings.Join(models, ", ")
}

// abbreviate renders n as 1.2M or 612k, exact below a thousand.
func abbreviate(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%dk", n/1_000)
	}
	return fmt.Sprint(n)
}
