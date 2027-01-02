package guard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/agent/model"
	"github.com/egladman/magus/internal/contract"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/guard/steps"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/internal/sys/pid"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/codec/json"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/types"
)

// Host-specific flags, tool names and verdict presentation belong in the caller so the CLI
// hook, MCP and tests can share the same decision rules.

// Dependencies supplies workspace facts from the caller's config or a test
// fixture. Rules skip checks that need a nil dependency.
type Dependencies struct {
	// Inspect opens the workspace at root. An empty root means the caller's own: the one
	// the hook process runs in, or the one a verb loaded with --root, which the caller may
	// answer from a load that ran once.
	Inspect func(ctx context.Context, root string) (types.WorkspaceRepository, error)
	// CacheDir resolves a workspace's cache directory. An empty root means the caller's
	// own workspace, whose config the caller has already loaded; a named root reads its
	// own magus.yaml, because a cache dir configured in the orchestrator's tree says
	// nothing about where a worker's cache lives.
	CacheDir func(root string) (string, error)
	// StoreDir resolves the store every checkout of root's repository shares, where runs
	// record what they read. An empty root means the caller's own workspace.
	StoreDir func(root string) (string, error)
	// SessionRoot is the workspace the session opened in, whose job store holds its lease
	// wherever the host's directory has moved. "" is PolicyRoot's.
	SessionRoot string
	// Workspace is the root of the workspace the caller opened.
	// With one, the process cwd names no workspace.
	Workspace string
	// NotesShared is the workspace's declared shared notes store, empty when it declares none.
	NotesShared string
	// ShellRules are workspace-declared additive shell rules from
	// magus\guard.shell. Empty means only the compiled built-ins apply. They
	// strengthen only: a built-in deny always wins; a workspace deny may
	// escalate a built-in advise or a pass; a workspace advise fills silence
	// only.
	ShellRules []WorkspaceShellRule
	// ShellDialect is the outer-parse dialect for Evaluate when a workspace
	// declared one on its shell rules. Empty means bash.
	ShellDialect Dialect
	// SpawnRule is the working tree's magus\guard.spawn rule, nil when none is
	// registered. It is called on every spawn and continuation and can only add to
	// the built-in verdict.
	SpawnRule workspace.SpawnRule
	// ApprovedSpawnRule resolves the same rule as the approved sources register it: nil
	// with no error when those sources are the working tree's or register none, and an
	// error when they could not be evaluated. Resolved lazily, once per judgment, because it
	// can load the magusfile a second time; the approved rules share that one load. Nil when
	// the workspace has no approval authority wired.
	ApprovedSpawnRule func(ctx context.Context) (workspace.SpawnRule, error)
	// SessionRule is the working tree's magus\guard.session rule, nil when none is
	// registered. It is asked before CommandRule and WriteRule, and about every call of
	// the session, those changing another repository included.
	SessionRule workspace.SessionRule
	// ApprovedSessionRule is ApprovedSpawnRule for the session rule, resolved per judgment.
	ApprovedSessionRule func(ctx context.Context) (workspace.SessionRule, error)
	// CommandRule is the working tree's magus\guard.command rule, nil when none is
	// registered. It is called on every shell command the built-in rules let through and
	// can only add to their verdict.
	CommandRule workspace.CommandRule
	// ApprovedCommandRule is ApprovedSpawnRule for the command rule, resolved per judgment.
	ApprovedCommandRule func(ctx context.Context) (workspace.CommandRule, error)
	// WriteRule is the working tree's magus\guard.write rule, nil when none is registered.
	// It is called on every file write the built-in rules let through.
	WriteRule workspace.WriteRule
	// ApprovedWriteRule is ApprovedSpawnRule for the write rule, resolved per judgment.
	ApprovedWriteRule func(ctx context.Context) (workspace.WriteRule, error)
	// StopRule is the working tree's magus\guard.stop rule, nil when none is registered.
	// It is called on every Stop and SubagentStop event the built-in stop check lets through.
	StopRule workspace.StopRule
	// ApprovedStopRule is ApprovedSpawnRule for the stop rule, resolved per judgment.
	ApprovedStopRule func(ctx context.Context) (workspace.StopRule, error)
	// StepRule is the working tree's magus\guard.step rule for kind,
	// nil when none is registered for it.
	StepRule func(kind string) steps.Rule
	// ApprovedStepRule is ApprovedSpawnRule for the step rule of kind.
	ApprovedStepRule func(ctx context.Context, kind string) (steps.Rule, error)
	// ModelRows yields the model rows the workspace's harnesses publish through
	// mgs_listModels, nil when none does. It can load the workspace and its harness
	// spells, so it must load them once however often it is called; the guard calls it
	// only for a judgment that needs a window or a price, never for one that needs only
	// the billing mode. Nil means no rows: a rule then finds no facts for a model, as for
	// one the table does not know. It is read per judgment and never kept past one.
	ModelRows func() []model.Row
	// ModelTiers yields the workspace's model-tier declaration, nil when it turned tiers
	// off or did not load. It opens the workspace whole, so the guard asks only once a job
	// row the call is bound to records a tier. Nil means no declaration: the tier rules then
	// have nothing to compare and stay silent.
	ModelTiers func() *tier.Set
	// TierRule is the workspace's magus.WithSpawnRule, which the spawn
	// ceiling asks. Nil leaves a ceiling it would judge reported unjudged.
	TierRule func(parent, child tier.Tier) error
	// TargetPolicies answers what the workspace at root declares as target policy from the
	// record the knowledge store keeps of it, without opening the workspace; "" is the
	// caller's own. false means it cannot prove the record current, and the rule opens
	// the workspace through Inspect instead. Nil means no record: every judgment opens it.
	TargetPolicies func(ctx context.Context, root string) (types.TargetPolicyIndex, bool)
	// RecordTargetPolicies records what ws, the workspace at root, declares, so
	// TargetPolicies answers the next judgment without an open. Nil records
	// nothing.
	RecordTargetPolicies func(ctx context.Context, root string, ws types.WorkspaceRepository) error
	// CheckoutState reads the checkout holding dir for a command rule judging a push or a
	// commit, nil when its version control cannot report it.
	CheckoutState func(ctx context.Context, dir string) *types.CheckoutState
	// PolicyRoot is the workspace the function rules were loaded from, "" for none.
	PolicyRoot string
	// MayRun is why no Buzz of another workspace's may run, nil when it may.
	MayRun func(root string) error
	// RulesOf loads the rules of another workspace, which judge the calls that change it.
	// errNoPolicy is a workspace with no magusfile, and an *ownerRefusal one whose policy
	// may not run. Nil when the caller can load none.
	RulesOf func(ctx context.Context, root string) (Dependencies, error)
	// sessionBuiltins are Builtins as the session's policy set them, kept for a nested
	// judgment once an owner's settings replaced some. Nil before that.
	sessionBuiltins map[string]builtin.Setting
	// LoadFailure is why the working tree's workspace did not load, nil when it loaded or
	// there is none. SpawnRule, CommandRule and WriteRule are then nil because nothing could
	// be read, not because no rule is registered, and the failure is reported beside the
	// verdict.
	LoadFailure error
	// RuleLoad is how loading the working tree's rules went against the hook's deadline,
	// as TimeRuleLoad reports it; zero when the caller did not time it. A lapsed load is
	// judged as a phase that ran out of time, not as a broken magusfile.
	RuleLoad journal.Phase
	// Policy describes the effective workspace rules for the lineage the trail keeps,
	// nil when the caller cannot say. See RecordPolicy.
	Policy func() PolicyState
	// GraphStaleAdvice is what to say to a graph read about to answer from an index older
	// than the tree, or "" when every built index is current.
	GraphStaleAdvice func(ctx context.Context) string
	// Spells is the spell catalog a rendered raw tool is matched against.
	//
	// Passed rather than read from the process registry, which a caller that never loads
	// a workspace leaves empty: a rule graded against an empty catalog refuses nothing
	// and says so to nobody. What is injected is the CATALOG, not a list of tools, so a
	// newly registered spell op still needs no guard edit.
	Spells func() []*spell.Spell
	// SymbolDefined reports whether ident is a symbol the workspace has indexed, and
	// whether that answer is DEFINITIVE. A stale index answers "unknown, not absent",
	// which is not proof of anything: the guard may only deny a search when it can
	// show the replacement returns the same sites.
	SymbolDefined func(ident string) (defined, definitive bool)
	// SymbolIDs lists the ids of the indexed symbols named ident. More than one makes the
	// name ambiguous: refs wants an id to pick a definition. Nil leaves every name unambiguous.
	SymbolIDs func(ident string) []string
	// SymbolSites lists each file defining or referencing ident, with its count and first
	// lines, from SymbolDefined's index and definitive on the same terms.
	SymbolSites func(ident string) (sites []types.KnowledgeRefSite, definitive bool)
	// Revision is the revision rev names in the checkout holding dir, abbreviated, or ""
	// when there is no VCS to ask or rev names nothing. Empty rev is the checkout's current
	// revision; empty dir is the process's working directory. The push gate matches it
	// against the commit each recorded gate run was built from; with no answer that rule
	// stands down rather than refusing on an absence.
	Revision func(ctx context.Context, dir, rev string) string
	// GraphIDs lists the ids of every knowledge-graph node of kind, from the graph
	// `magus query` would answer from. definitive is false when the graph could not be
	// loaded, which proves nothing. It can build the graph, so a rule calls it only for a
	// command it has already found a translation candidate.
	GraphIDs func(ctx context.Context, kind string) (ids []string, definitive bool)
	// IndexedIDs lists the ids of kind the last `magus graph build` recorded, current or
	// not, and reports false when no index exists. It is for a rule that proves its answer
	// against the disk itself, such as a listing walked entry for entry, where GraphIDs'
	// freshness check would only silence it on the first edit.
	IndexedIDs func(ctx context.Context, kind string) (ids []string, ok bool)
	// GraphMoved says why the graph at root describes another tree than the one on disk,
	// "" when it does not or cannot tell; underway is a history rewrite still in progress.
	// Nil answers "" for every root.
	GraphMoved func(ctx context.Context, root string) (reason string, underway bool)
	// SymbolIndexBuilt reports whether `magus graph build` wrote an index holding symbols
	// for root, current or not. Nil answers false.
	SymbolIndexBuilt func(root string) bool
	// TrackedFiles lists every file version control tracks in the checkout at root,
	// relative to root, and reports false when it cannot say before ctx ends. A listing of
	// tracked files is proved against it.
	TrackedFiles func(ctx context.Context, root string) (files []string, ok bool)
	// VCS is the workspace's version-control configuration. The worktree rule reads its
	// base branch, and refuses when it disables version control.
	VCS types.VCSOptions
	// DefaultCharms are the workspace's default_charms, which `magus run` applies unless
	// --no-default-charms is passed. The leased rw rule reads them, since rw added here
	// writes as surely as rw typed on the target.
	DefaultCharms []string
	// Builtins is the effective setting of every compiled rule, resolved from what the
	// workspace declared over builtin.Defaults. Nil means the defaults, with no
	// parameters set.
	Builtins map[string]builtin.Setting
	// Binary and BinaryVersion are the running magus's path and version. The trail records
	// them on every hook row, so a verdict can be tied to the build that reached it.
	Binary        string
	BinaryVersion string
	// JobReader is what the lease rules read job rows through, nil for the
	// job store of the checkout judged. An SDK caller passes its own.
	JobReader jobtypes.Reader
	// Steps is the step rows and Go step rules JudgeStep reads.
	// Zero denies every step as undeclared.
	Steps StepTable

	// scope is where the judged call runs. Judge fills it from the location it resolved,
	// so Evaluate can tell a path outside the workspace without reading anything itself.
	scope workspaceScope
	// callDir is the directory the judged call runs in, where its relative paths resolve.
	// Judge fills it from the envelope's cwd; empty means the hook process's own.
	callDir string
	// callDirUnread marks a script's lines behind a cd no hook can read.
	// Neither callDir nor the hook's own directory says where they run.
	callDirUnread bool
	// caller is who makes the judged call, which decides whether a lease acts as a worker.
	// Judge fills it; zero is an identity-less caller.
	caller jobs.Caller
	// callerType is the caller's subagent type as its own call named it, "" when it named
	// none. Judge fills it.
	callerType string
	// facts holds the caller's own session facts, its spawn records among them. Judge fills
	// it, so a remedy graded for this caller reads no other session's; zero reads none.
	facts hint.Gate
	// lease is the lease the judged call acts under, "" for the orchestrator or a person.
	// Judge fills it once it has resolved the lease, so the rules that word a remedy can
	// tell a worker, who never builds the binary, from the one who does.
	lease string
	// worker is whether lease acts as a worker's for the caller, which decides what a remedy
	// may serve: a worker waits for a seat only in the call that spends it. Judge fills it.
	worker bool
	// revisions keeps revision for one judgment; Judge fills it, nil reads every time.
	revisions *checkoutRevisions
	// opens keeps each root's open; Judge fills it, nil opens every time.
	opens *workspaceOpens
	// Opens keeps the workspaces a judgment opened for the judgments after it, for a
	// caller that judges many requests against a tree it holds still: one fork grading
	// every check it validates. Nil opens each root afresh in every judgment, which a hook
	// and a daemon need, since the tree moves between their calls.
	Opens *OpenedWorkspaces
}

// workingDir is where a relative path on the judged line resolves. The hook process's cwd
// is only the fallback: a host runs its hooks from wherever it likes.
func (d Dependencies) workingDir() (string, bool) {
	if d.callDirUnread {
		return "", false
	}
	if d.callDir != "" {
		return d.callDir, true
	}
	wd, err := os.Getwd()
	return wd, err == nil
}

// callShellDir is where the judged line starts, as a walk of it reads that.
func (d Dependencies) callShellDir() shellDir {
	cwd, _ := d.workingDir()
	return shellDir{dir: cwd, known: !d.callDirUnread}
}

// errNoDependency is what an unset Dependencies member answers with, so a rule takes the same silent
// path it takes for a workspace it could not open.
var errNoDependency = errors.New("guard: the caller supplied no resolver for this fact")

// inspect opens the workspace at root, "" for the one the hook runs in, as a boundedPhase:
// an open costs seconds on an idle machine and more on a loaded one. An open that does not
// answer in time answers its error, which every rule reads as a workspace it could not open.
// A root opens once in a judgment: rules ask per file.
func (d Dependencies) inspect(ctx context.Context, root string) (types.WorkspaceRepository, error) { //nolint:ireturn // the workspace backing is chosen at runtime
	if d.Inspect == nil {
		return nil, errNoDependency
	}
	if kept, ok := d.opens.kept(root); ok {
		return kept.ws, kept.err
	}
	if err := d.mayOpen(root); err != nil {
		d.opens.keep(root, workspaceOpen{err: err})
		return nil, err
	}
	ws, err := boundedPhase(ctx, phaseInspect, func(open context.Context) (types.WorkspaceRepository, error) {
		return d.Inspect(open, root)
	})
	d.opens.keep(root, workspaceOpen{ws, err})
	return ws, err
}

type workspaceOpen struct {
	ws  types.WorkspaceRepository
	err error
}

// workspaceOpens holds each root one judgment opened. A nil one keeps nothing.
type workspaceOpens struct {
	mu     sync.Mutex
	byRoot map[string]workspaceOpen
	// shared is the caller's kept workspaces across judgments, nil when it keeps none.
	shared *OpenedWorkspaces
}

func (o *workspaceOpens) kept(root string) (workspaceOpen, bool) {
	if o == nil {
		return workspaceOpen{}, false
	}
	o.mu.Lock()
	got, ok := o.byRoot[root]
	o.mu.Unlock()
	if ok {
		return got, true
	}
	if ws, ok := o.shared.kept(root); ok {
		return workspaceOpen{ws: ws}, true
	}
	return workspaceOpen{}, false
}

func (o *workspaceOpens) keep(root string, got workspaceOpen) {
	if o == nil {
		return
	}
	o.mu.Lock()
	o.byRoot[root] = got
	o.mu.Unlock()
	if got.err == nil && got.ws != nil {
		o.shared.Keep(root, got.ws)
	}
}

// OpenedWorkspaces is [Dependencies.Opens]: the workspace each root opened to, kept across
// judgments. It keeps only an open that succeeded. One that failed or ran out of time
// belongs to its judgment: the next one may open it in time, and a verdict must not turn
// on which judgment came first. Safe for concurrent use.
type OpenedWorkspaces struct {
	mu     sync.Mutex
	byRoot map[string]types.WorkspaceRepository
}

// NewOpenedWorkspaces is an empty OpenedWorkspaces.
func NewOpenedWorkspaces() *OpenedWorkspaces {
	return &OpenedWorkspaces{byRoot: map[string]types.WorkspaceRepository{}}
}

// Keep records ws as the workspace at root, for a caller that already holds it open.
func (m *OpenedWorkspaces) Keep(root string, ws types.WorkspaceRepository) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.byRoot[root] = ws
}

func (m *OpenedWorkspaces) kept(root string) (types.WorkspaceRepository, bool) { //nolint:ireturn // the workspace backing is chosen at runtime
	if m == nil {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ws, ok := m.byRoot[root]
	return ws, ok
}

// targetPolicies is TargetPolicies as a boundedPhase of its own: a read that does not
// answer in time answers false, as does every later one in the judgment, and the rule falls
// back to the open.
func (d Dependencies) targetPolicies(ctx context.Context, root string) (types.TargetPolicyIndex, bool) {
	if d.TargetPolicies == nil || d.mayOpen(root) != nil {
		return types.TargetPolicyIndex{}, false
	}
	type answer struct {
		ix types.TargetPolicyIndex
		ok bool
	}
	a, err := boundedPhase(ctx, phaseTargetPolicies, func(read context.Context) (answer, error) {
		ix, ok := d.TargetPolicies(read, root)
		return answer{ix, ok}, nil
	})
	return a.ix, err == nil && a.ok
}

func (d Dependencies) cacheDir(root string) (string, error) {
	if d.CacheDir == nil {
		return "", errNoDependency
	}
	return d.CacheDir(root)
}

func (d Dependencies) graphStaleAdvice(ctx context.Context) string {
	if d.GraphStaleAdvice == nil {
		return ""
	}
	return d.GraphStaleAdvice(ctx)
}

// revision is Revision, with a checkout's current revision read once per judgment: a
// diverged row's base is compared against it by more than one rule on one call.
func (d Dependencies) revision(ctx context.Context, dir, rev string) string {
	if d.Revision == nil {
		return ""
	}
	if rev != "" || d.revisions == nil {
		return d.Revision(ctx, dir, rev)
	}
	d.revisions.mu.Lock()
	defer d.revisions.mu.Unlock()
	if got, ok := d.revisions.current[dir]; ok {
		return got
	}
	got := d.Revision(ctx, dir, "")
	d.revisions.current[dir] = got
	return got
}

// checkoutRevisions holds the current revision of each checkout one judgment read.
type checkoutRevisions struct {
	mu      sync.Mutex
	current map[string]string
}

func (d Dependencies) spells() []*spell.Spell {
	if d.Spells == nil {
		return nil
	}
	return d.Spells()
}

// symbolDefined answers false for an unset resolver, so a caller that supplies none
// keeps the advisory it had rather than gaining a deny nothing can substantiate.
func (d Dependencies) symbolDefined(ident string) (defined, definitive bool) {
	if d.SymbolDefined == nil {
		return false, false
	}
	return d.SymbolDefined(ident)
}

// symbolIDs lists the ids of every symbol named ident, none for an unset resolver.
func (d Dependencies) symbolIDs(ident string) []string {
	if d.SymbolIDs == nil {
		return nil
	}
	return d.SymbolIDs(ident)
}

// symbolSites answers not-definitive for an unset resolver, like symbolDefined.
func (d Dependencies) symbolSites(ident string) ([]types.KnowledgeRefSite, bool) {
	if d.SymbolSites == nil {
		return nil, false
	}
	return d.SymbolSites(ident)
}

// graphIDs answers not-definitive for an unset resolver, so a caller that supplies none
// never gains a deny.
func (d Dependencies) graphIDs(ctx context.Context, kind string) ([]string, bool) {
	if d.GraphIDs == nil {
		return nil, false
	}
	return d.GraphIDs(ctx, kind)
}

var builtinDefaults = sync.OnceValue(builtin.Defaults)

// advisoryRule is the set of rules that only ever advise, the ones a workspace can raise
// to deny.
var advisoryRule = sync.OnceValue(func() map[string]bool {
	set := map[string]bool{}
	for _, n := range advisoryNames() {
		set[n] = true
	}
	return set
})

// setting is rule's effective setting, and false for a name the table does not carry,
// which keeps the decision it was compiled with.
func (d Dependencies) setting(rule string) (builtin.Setting, bool) {
	if s, ok := d.Builtins[rule]; ok {
		return s, true
	}
	dec, ok := builtinDefaults()[rule]
	return builtin.Setting{Decision: dec}, ok
}

// heldBy is the gate that holds rule's advisory to one firing per session, or a gate that
// holds nothing when the workspace raised rule to deny: the gate is for advice, and a
// raised advisory refuses on every firing.
func (d Dependencies) heldBy(markers hint.Gate, rule string) hint.Gate {
	if s, ok := d.setting(rule); ok && s.Decision == builtin.Deny && advisoryRule()[rule] {
		return hint.Gate{}
	}
	return markers
}

// grade applies the effective setting of the rule that reached v. A deny set to advise
// comes back demoted: an advisory keyed on the rule, spoken once per session, that
// outranks every plain advisory and yields to any deny. An advisory set to deny comes
// back refusing with its own text, and off drops either.
//
// Every compiled rule site passes its verdict through here, and grading a graded verdict
// returns it unchanged.
func (d Dependencies) grade(v ShellVerdict) ShellVerdict {
	switch {
	case v.Deny != "":
		s, ok := d.setting(string(v.Rule.Name))
		switch {
		case !ok || s.Decision == builtin.Deny:
			return v
		case s.Decision == builtin.Advise:
			return ShellVerdict{Context: v.Deny, Why: v.Why, Kind: hint.MarkerKind(v.Rule.Name), demoted: true}
		}
		return ShellVerdict{}
	case v.Context != "":
		s, ok := d.setting(v.advisoryName())
		switch {
		case !ok || s.Decision == builtin.Advise:
			return v
		case s.Decision == builtin.Deny && !advisoryRule()[v.advisoryName()]:
			// A deny rule's own advisory, such as chained-run's "not refused, because ||",
			// is the case that rule already judged safe; refusing it would deny what the
			// rule chose to let through.
			return v
		case s.Decision == builtin.Deny:
			return ShellVerdict{Deny: v.Context, Why: v.Why, Rule: denyRule{Name: denyRuleName(v.advisoryName())}}
		}
		return ShellVerdict{}
	}
	return v
}

// gradeAdvice grades a hook verdict that advises; any other passes through.
func (d Dependencies) gradeAdvice(v verdict.Judgment) verdict.Judgment {
	if v.Decision != verdict.Advise {
		return v
	}
	switch g := d.grade(ShellVerdict{Context: v.Context, Rule: denyRule{Name: denyRuleName(v.Rule)}}); {
	case g.Deny != "":
		v.Decision, v.Reason, v.Context = verdict.Deny, g.Deny, ""
	case g.Context == "":
		v.Decision, v.Context, v.Rule = verdict.Defer, "", ""
	}
	return v
}

// strength orders verdicts for ranking: a deny, then a demoted deny, then an advisory.
//
// The push gate's advisory ranks with a demoted deny, so one never hides it: Judge
// upgrades that advisory to an ask or a deny when no green gate covers the commit, and a
// push is not undone.
func (v ShellVerdict) strength() int {
	switch {
	case v.Deny != "":
		return 3
	case v.demoted, v.Context != "" && v.Rule.Name == advisoryPushGate:
		return 2
	case v.Context != "":
		return 1
	}
	return 0
}

// stronger is whichever of a and b ranks higher, a on a tie.
func stronger(a, b ShellVerdict) ShellVerdict {
	if b.strength() > a.strength() {
		return b
	}
	return a
}

// rankGraded grades rule's reason, a would-be deny, and ranks it against v: still a deny,
// rank orders it among the line's other denies; demoted, it outranks only advisories.
func (d Dependencies) rankGraded(v ShellVerdict, rule denyRuleName, reason string, rank func(ShellVerdict, string) ShellVerdict) ShellVerdict {
	if reason == "" {
		return v
	}
	if g := d.grade(ShellVerdict{Deny: reason, Rule: denyRule{Name: rule}}); g.Deny == "" {
		return stronger(v, g)
	}
	return rank(v, reason)
}

// heldAdvice is the first demoted deny a hook call met, kept until every rule has had
// its turn so a later deny still wins.
type heldAdvice struct{ v ShellVerdict }

// hold grades v and keeps it when it is the call's first demoted deny. It reports a deny
// that still refuses.
func (h *heldAdvice) hold(deps Dependencies, v ShellVerdict) (ShellVerdict, bool) {
	v = deps.grade(v)
	if v.demoted && !h.v.demoted {
		h.v = v
	}
	return v, v.Deny != ""
}

// matchWalk walks the matches one rule site finds on a line, in order. A match that still
// refuses once graded settles the site, and so does plain advice while no demoted match is
// held; a demoted or silenced match does not, since a later match may still deny. The
// verdicts stay ungraded: the site's caller grades whichever one it returns.
type matchWalk struct {
	held    ShellVerdict
	holding bool
}

// settles grades v and reports whether it is the site's answer.
func (w *matchWalk) settles(deps Dependencies, v ShellVerdict) bool {
	switch g := deps.grade(v); {
	case g.Deny != "":
		return true
	case g.demoted:
		if !w.holding {
			w.held, w.holding = v, true
		}
		return false
	case g.Context != "":
		return !w.holding
	}
	return false
}

// rest is the first demoted match, for a walk that found nothing to settle it.
func (w matchWalk) rest() (ShellVerdict, bool) {
	return w.held, w.holding
}

// speak puts the held advice on judgment when nothing refused or asked, once per session
// per rule. It replaces any advisory there, which it outranks, and notes the demoted deny's
// rationale in whys for shapeAdvice.
func (h heldAdvice) speak(markers hint.Gate, judgment *verdict.Judgment, whys map[string]string) {
	if !h.v.demoted || judgment.Decision == verdict.Deny || judgment.Decision == verdict.Ask {
		return
	}
	if shown := markers.Once(h.v.Kind, h.v.Context); shown != "" {
		judgment.Decision, judgment.Context, judgment.Rule = verdict.Advise, shown, string(h.v.Kind)
		whys[h.v.Context] = h.v.Why
	}
}

// Request is one call the guard was asked to judge: the payload, plus what the caller's
// own flags said about it. A host envelope arriving as Input still answers the same
// questions, and an explicit flag wins over what the envelope implies.
type Request struct {
	Input  string
	IsPath bool
	// Observe records the input as a path the agent REACHED and judges nothing.
	Observe bool
	// Message reads the input as a message the person typed. It judges nothing and
	// records only the topics the message raises, for a rule to read on a later call.
	Message bool
	// DryRun reaches the verdict the call would and writes nothing: the session state the
	// rules spend is read from a discarded copy, and no trail line, policy record, binding
	// or registration is made. One difference in wording: a repeated deny is shown in full,
	// since the short form cites a stored verdict. A spawn or continuation is refused, as
	// judging one records it.
	DryRun bool
	// Lease is the lease an outer judgment already resolved, above every record. Empty
	// resolves through jobs.LeaseQuery.Resolve.
	Lease string
	// Claim is the lease the caller says it acts under, ranked below every record as a
	// BAGGAGE claim is. Empty reads this process's own BAGGAGE.
	Claim string
	// Authority is the revision a caller with no row is judged from (ADR
	// 0045). CI passes its target branch's, so a pull request cannot
	// approve its own loosening.
	Authority string
	// PendingRow is the row of a lease the store does not carry yet, graded as if it did: it
	// joins the rows the rules read, and Lease defaults to its id. For a fork that must know
	// what the guard will say to its holder before the holder exists.
	PendingRow *jobtypes.Job
	// Dir is the absolute directory the call runs in, which decides the workspace and the
	// relative paths a command names. It outranks a host envelope's cwd, which decides both
	// when Dir is empty. Empty, or relative, with no envelope cwd, is the process's working
	// directory, which a daemon serving another workspace does not share with the call.
	Dir string
	// The attribution the caller knows about itself. No verdict reads what it SAYS; Judge
	// reads only whether installed glue (a non-empty Form) named a Host at all.
	Host string
	// Form is the form of the installed hook that called, such as sh or buzz, as that form
	// declares it (`magus shell --transport`). Two forms wired into one session are two
	// callers.
	Form    string
	Session string
	// Agent is the host's subagent id, for a wiring that forwards one field of the event
	// rather than the whole envelope; an envelope's own agent_id fills it otherwise.
	Agent      string
	Transcript string
	Event      string
	// Window names the terminal the call runs in, empty off a terminal. It keys what the
	// guard remembers for a caller no host delivered a session for, and is never recorded
	// as a session: a terminal window is not a host's conversation.
	Window string
	// ObservesSkillLoads is the one CAPABILITY on this struct rather than attribution:
	// the host's wiring lets magus observe skill loads, so a rule may require one. It is set by
	// the wiring that provides the observation, never inferred from Host, because guard
	// code may not branch on a host's name and a name would not prove the wiring anyway.
	//
	// False is the safe answer: rules that need it stand down, which is what keeps them
	// from denying forever on a host that can never satisfy them.
	ObservesSkillLoads bool
	// Tools is the host's own tool table, as the directory the wiring names reads back:
	// what each tool can do where the shape of its input cannot say. Like ObservesSkillLoads
	// it comes from the wiring, never from Host.
	Tools agent.ToolRows
	// RendersAsk is the second capability: the wiring puts an ask verdict in front of the
	// person through the host's own prompt. Without it an ask is returned as a deny,
	// because a glue that predates the decision renders it as nothing and its host reads
	// nothing as allow.
	RendersAsk bool
	// RendersContext is the wiring's word that a --message reply's context
	// reaches the model. Without it an advisory waits for the session's stop.
	RendersContext bool
	// CallBackground is the wiring's word that the host runs this shell command in the
	// background, as the call asked; a bound worker's magus run is then refused. An
	// envelope's run_in_background sets it too.
	CallBackground bool
	// CallTimeout is the one the call gave its shell command, zero when it named none. An
	// envelope's timeout fills it when it is zero.
	CallTimeout time.Duration
	// CallDigest and ResultDigest fingerprint a ToolMs record's call, result.
	CallDigest, ResultDigest string
	// ToolMs records how long the tool named by Input ran, as the host
	// reports it. Nothing is judged. Zero means no such record.
	ToolMs int64
	// HostForegroundDefault is the host's timeout for a shell command that names none, and
	// HostForegroundMax the longest one it allows, both declared by the wiring. With either
	// zero the advice that reads them stands down: a fact nobody declared is not "no
	// timeout".
	HostForegroundDefault time.Duration
	HostForegroundMax     time.Duration
	// HostResumesOnBackgroundFrom is types.Limits.ResumesOnBackgroundFrom as the wiring
	// declares it. Empty, a subagent's stop with a background task running is refused.
	HostResumesOnBackgroundFrom string
}

// A patch writes every file it names. Judge has already graded the first.
func gradeRemainingPatchFiles(ctx context.Context, deps Dependencies, req Request, who hookAttribution, callDir, lease string, files []patchFile, judgment *verdict.Judgment) {
	if len(files) < 2 || judgment.Decision == verdict.Deny {
		return
	}
	switch rest := judgePatchRest(ctx, deps, req, who, callDir, lease, files); {
	case rest.Decision == verdict.Deny:
		judgment.Decision, judgment.Reason, judgment.Context, judgment.Rule = verdict.Deny, rest.Reason, "", rest.Rule
	case rest.Decision == verdict.Advise && judgment.Decision == verdict.Defer:
		judgment.Decision, judgment.Context, judgment.Rule = verdict.Advise, rest.Context, rest.Rule
	}
}

// hostUnnamed refuses a call from installed hook glue that did not say which agent host
// it answers. The glue picks the reply its host can parse from that name, so a call
// without it cannot be answered correctly for any host, and defaulting to one would
// hand another host a reply it drops, which on some hosts runs the call unguarded.
//
// The reason names no form, so the sh and Buzz forms of one template reply alike.
func hostUnnamed() verdict.Judgment {
	return verdict.Judgment{
		APIVersion: agent.GuardAPIVersion,
		Decision:   verdict.Deny,
		Reason: types.FormatDiagnostic(types.HookHostUnnamed,
			"this hook passed no --agent-name, so magus cannot tell which host it answers: "+
				"merge what `magus describe harness` prints into the host's hook configuration."),
	}
}

// Judge evaluates one request against this workspace's rules and reports the verdict.
//
// A request from installed glue (Form set) that names no Host is refused with
// MGS3024 before anything is judged.
//
// An EMPTY input passes: a wrapper that hands the hook nothing must not have every tool
// call blocked. The caller owns the opposite case, a payload that failed to READ, because
// nothing here saw it.
//
// Judging is bounded by the hook's budget (seven seconds) from Judge's start, or by the
// earlier deadline ctx carries. A dry run grades for a person at a terminal (a fork, a
// verb's own edit), not for a host that kills its hook, so its bound is two minutes, and a
// call it denies for running out says it was not graded. Each workspace rule phase spends a
// share of what remains, and one that runs out denies a call that changes state and lets
// one that reads through with a note naming the phase.
//
// A judgment mark BeginJudgment left on ctx is ended here; without one, Judge marks the
// judgment itself once it has resolved the session.
func Judge(ctx context.Context, deps Dependencies, req Request) (judged verdict.Judgment) {
	started := begunJudgment(ctx)
	defer func() { started.end() }()
	if req.Form != "" && strings.TrimSpace(req.Host) == "" {
		return hostUnnamed()
	}
	var cancel context.CancelFunc
	if req.DryRun {
		ctx, cancel = withDryRunDeadline(ctx)
	} else {
		ctx, cancel = WithHookDeadline(ctx)
	}
	defer cancel()
	ctx = withPhaseLog(ctx, deps.RuleLoad)
	judgmentPhases(ctx).settle(deps)
	deps.revisions = &checkoutRevisions{current: map[string]string{}}
	deps.opens = &workspaceOpens{byRoot: map[string]workspaceOpen{}, shared: deps.Opens}
	input := req.Input
	hasInput := input != ""
	who := hookAttribution{Host: req.Host, Form: req.Form, Session: req.Session, Agent: req.Agent, Transcript: req.Transcript, Event: req.Event, Window: req.Window, claim: req.Claim}
	if req.Session != "" && req.Transcript != "" && (req.Message || req.ToolMs > 0 || !strings.HasPrefix(input, "{")) {
		who = who.withTranscriptCaller(true)
	}
	if req.Message {
		if req.DryRun {
			return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Defer}
		}
		at := hookLocation(ctx, deps)
		recordMessageTopics(hint.NewGate(at.cacheDir, who.factsKey()), input)
		clearHandedReply(hint.NewGate(at.cacheDir, who.factsKey()))
		return adviseMessage(ctx, at, who, req.RendersContext)
	}
	if req.ToolMs > 0 {
		if !req.DryRun {
			appendToolTime(ctx, hookLocation(ctx, deps), who, input, req)
		}
		return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Defer}
	}
	isPath := req.IsPath
	// Where the call runs, which the bootstrap rule reads even when no workspace resolves
	// there to pin a location.
	callDir := ""
	if filepath.IsAbs(req.Dir) {
		callDir = req.Dir
		ctx = withHookContext(ctx, deps, req.Dir)
	}
	description := ""
	mcpTool, readOnlyTool := "", false
	var write writeFields
	unjudged := ""
	// unplaced is the advice a first call gets when no waiting spawn names its caller.
	unplaced := ""
	if step, ok := declaredStep(ctx, input, deps.Steps); ok {
		return judgeStepRecord(ctx, deps, req, step)
	}
	// A host that writes its hook payload as JSON needs no jq and no --path: the envelope
	// says what is about to run and whether it is a write. Explicit flags still win, since
	// a wrapper that passed them meant them.
	env, isEnvelope := decodeHookEnvelope(input, req.Tools)
	if isEnvelope {
		// Attribution is resolved BEFORE the nothing-to-judge arm below returns: a skill
		// load is a nothing-to-judge envelope that still has to be recorded against the
		// session that made it, and a session read after the return is read too late.
		// Request.Dir, when the caller set one, has already pinned the location, and decides
		// the call's directory too.
		ctx = withHookContext(ctx, deps, env.Cwd)
		if callDir == "" && filepath.IsAbs(env.Cwd) {
			callDir = env.Cwd
		}
		who = who.withEnvelopeCaller(env.Who, true)
		if who.Event == "" {
			who.Event = env.Who.Event
		}
		if done, expand := handleSkillEvent(ctx, deps, req, env, who); done {
			return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Defer}
		} else if expand {
			defer offerSkillContext(ctx, hookLocation(ctx, deps), env, who, &judged)
		}
		if env.Tool == handbackTool && !req.DryRun && !req.Observe {
			endHandedBack(ctx, hookLocation(ctx, deps), who, time.Now())
		}
		// A foreground spawn returns after its child stopped and a host may send no start for
		// it, so the child's first call joins it to the spawn too; joinStartedChild leaves a
		// child it already has a record of alone, and advises one it cannot place, which a
		// passing verdict carries below.
		if child := cmp.Or(env.ChildStarted, who.Agent); child != "" && !req.DryRun {
			at := hookLocation(ctx, deps)
			refusal, advice := joinStartedChild(withJobStoreRows(ctx, at), at, hint.NewGate(at.cacheDir, who.factsKey()), who, child, time.Now(), env.ChildStarted == "")
			if refusal != "" {
				return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Deny, Reason: refusal}
			}
			unplaced = advice
		}
		if env.NothingToJudge && env.UnjudgedTool == "" {
			return judgeHostEvent(ctx, deps, req, env, who, input)
		}
		input = env.Value
		req.CallBackground = req.CallBackground || env.CallBackground
		req.CallTimeout = cmp.Or(req.CallTimeout, env.CallTimeout)
		mcpTool, readOnlyTool = env.MCPTool, env.ReadOnlyTool
		description = env.Description
		write = env.Write
		hasInput = input != ""
		if env.UnjudgedTool != "" {
			unjudged = env.UnjudgedTool
			input, hasInput = unjudged, true
		}
		if env.Enters {
			input, hasInput = cmp.Or(env.Value, env.EntersNew), true
		}
		switch {
		case env.Read != "" && !req.Observe:
			// A read is judged as the line it stands for, whichever tool performs it.
			input = env.Read
		case env.LoadedSkill != "" && !req.Observe:
			// A skill loaded by reading its file is still a read, judged as the line a
			// host's read tool is restated as.
			input, isPath = "cat "+shellWord(input), false
		case env.IsPath:
			isPath = true
		}
		if env.IsSpawn || env.IsContinue {
			if req.DryRun {
				return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Deny,
					Reason: "magus workspace: a spawn or continuation cannot be checked, since judging one records it."}
			}
			return judgeAgentEvent(ctx, deps, req, env, who)
		}
	}
	// One gate for the whole invocation, holding each enrolled advisory to one firing per
	// session. Built AFTER the envelope is decoded: a host that reports its session id only
	// inside the payload would otherwise be graded as having reported none, and every
	// session on that host would share the anonymous bucket. The acting lease is resolved
	// here for the same reason: the envelope's cwd is what locates the worker's marker.
	location := hookLocation(ctx, deps)
	deps.scope = locationScope(location)
	deps.caller = who.caller()
	deps.callerType = env.CallerType
	deps = withSessionSettings(deps)
	policyDigest := ""
	if !req.DryRun {
		rememberSettings(location.cacheDir, deps.Builtins)
		policyDigest = recordPolicy(ctx, deps, location, false)
	}
	ctx = withJobStoreRows(ctx, location)
	ctx = withOutputStore(ctx, location)
	if deps.RulesOf != nil && hasInput && !req.Observe && unjudged == "" && !env.Enters {
		deps.RulesOf = rememberOwners(deps.RulesOf)
		deps = withOwnerSettings(ctx, deps, placeInputOwners(deps, input, isPath, location))
	}
	if req.PendingRow != nil {
		ctx = withPendingRow(ctx, *req.PendingRow)
		if req.Lease == "" {
			req.Lease = req.PendingRow.ID
		}
	}
	// Where the gates and the workspace rules keep session state. The rest of location is
	// what the rules judge against, so a check swaps only the cache dir.
	stateAt := location
	if req.DryRun {
		var release func()
		stateAt, release = location.dryRunCopy(ctx, who)
		defer release()
	}
	markers := hint.NewGate(stateAt.cacheDir, who.callerKey())
	facts := hint.NewGate(stateAt.cacheDir, who.factsKey())
	deps.facts = facts
	skills := stateAt.skillGate(ctx, who)
	// persists is whether this judgment may change the session's records at all.
	persists := !req.DryRun && !req.Observe
	if started.path == "" && hasInput && persists {
		started = beginJudgment(stateAt.cacheDir, who.factsKey(), time.Now())
	}
	bound := boundJob(who, location)
	binding := bindingUnlessEnded(ctx, location, who, bound)
	if persists && binding.Job == "" && bound.Job != "" && !bound.Gone {
		jobs.NewStore(location.jobs()).Release(who.caller(), bound.Job)
	}
	actingLease, leaseFrom := resolveLease(who, req.Lease, binding.Job)
	if persists && hasInput && !isPath && mcpTool == "" && unjudged == "" && !env.Enters {
		command := input
		defer func() {
			if judged.Decision != verdict.Deny && judged.Decision != verdict.Ask {
				recordDirectiveAct(ctx, location, who, command)
			}
		}()
	}
	deps.lease = actingLease
	// A subagent's first call registers its checkout. A command line runs where the call
	// does; a host's hook may run from the session's checkout, so an envelope counts only
	// the call's reported directory, and without one `magus job exec` registers it.
	hostPlaced := location.workspace != "" && (!isEnvelope || callDir != "" && within(callDir, location.workspace))
	switch {
	case binding.Job == "" || binding.Gone || actingLease != binding.Job || !hostPlaced:
	case req.DryRun:
		ctx = withRegisteredBase(ctx, deps, location, binding.Job)
	case registerAgentBase(ctx, deps, location, binding.Job):
		ctx = rereadJobStoreRows(ctx, location)
	}
	tool := hookToolCommand
	switch {
	case req.Observe:
		tool = hookToolRead
	case unjudged != "" || env.Enters:
		tool = hookToolCall
	case isPath:
		tool = hookToolWrite
	}
	judgment := verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Defer, Lease: actingLease, LeaseFrom: string(leaseFrom)}
	// Where the acting lease STANDS, read once and before any rule. An id the job store does
	// not carry is refused, because every lease-scoped rule below reads that row and
	// finding nothing is how they all fall silent at once: the call would be graded by
	// nobody while looking exactly like a guarded one. A caller whose binding the job store
	// tombstoned is refused too: read as unbound, it would be graded as the orchestrator.
	//
	// Applied INSIDE each arm rather than returned from here, so the documented order
	// holds: the cache-dir rule and the workspace-wide denies are true whoever runs the
	// call. A pre-authorization does not stand it down either, since an id nobody declared means
	// nothing graded the call at all.
	//
	// --observe is exempt, as it is from every other verdict: it carries none.
	judgmentPhases(ctx).enclose(phaseBuiltinRules)
	standing := actingLeaseStanding(ctx, deps, actingLease)
	if binding.Gone {
		standing.endedBinding = binding.Job
	}
	deps, granted := callerRules(ctx, deps, location, standing, unjudged != "" && who.Agent == "" && actingLease == "" && !binding.Gone)
	// pending is the call's first deny the workspace demoted to advise. It is spoken only
	// once every rule has had its turn, so a later deny still wins.
	var pending heldAdvice
	// whys holds the rationale a rule set beside each verdict it refused or advised with,
	// keyed on that verdict, so a later rule that rewords the reason never inherits it.
	whys := map[string]string{}
	// refuseWith grades a compiled rule's would-be deny onto the verdict.
	refuseWith := func(rule denyRuleName, d denial) {
		if v, refused := pending.hold(deps, ShellVerdict{Deny: d.Say, Why: d.Why, Rule: denyRule{Name: rule}}); refused {
			judgment.Decision, judgment.Reason, judgment.Context = verdict.Deny, v.Deny, ""
			judgment.Rule = string(rule)
			judgment.NextSteps = remedies(d.Next)
			whys[v.Deny] = v.Why
		}
	}
	refuse := func(rule denyRuleName, reason string) { refuseWith(rule, denial{Say: reason}) }
	denyUndeclared := func(command string) {
		if req.Observe || judgment.Decision == verdict.Deny {
			return
		}
		if d := denyUndeclaredLease(standing, actingLease, command); d.refused() {
			refuseWith(denyRuleLeaseUndeclared, d)
			return
		}
		// A pending row is a fork grading its check, and the store stamps the
		// authority only as it writes the row.
		if pendingRowID(ctx) == actingLease {
			return
		}
		if d := denyUnauthorizedLease(standing, actingLease, command); d.refused() {
			refuseWith(denyRuleLeaseAuthority, d)
		}
	}
	// A served next is magus's own suggestion, and the guard does not argue with it: no
	// advisory fires on it, and the role-scoped rules stand down. The workspace-wide
	// denies do not, and they are the ones whose reasons say why (see internal/guard/preauth.go).
	var ruleRecord workspaceRuleRecord
	// remedy is the shell deny that carried a computed next, graded for the acting lease
	// once every rule has spoken.
	var remedy ShellVerdict
	preauth := ""
	if hasInput && !req.Observe && !isPath && !env.Enters && !gradingRemedy(ctx) {
		preauth = servedNextPreauthorizes(markers, input)
	}
	switch {
	case !hasInput:
		// Nothing arrived on stdin. The verdict stays pass and the append below no-ops.
	case req.Observe:
		// No rule judges a read or a search, so none is run: the observation IS the whole
		// contribution. Running the write rules here would only ever manufacture a false
		// advisory about editing a file the agent opened read-only.
	case unjudged != "":
		refuseWith(denyRuleUnjudgedStep, denyUnjudgedTool(unjudged, req.Tools))
		pending.speak(markers, &judgment, whys)
	case env.Enters:
		if d := denyEnterCheckout(env.Tool, env.Value, env.EntersNew, ownedCheckouts(ctx, deps, location)); d.refused() {
			refuseWith(denyRuleSiblingCheckout, d)
		}
		pending.speak(markers, &judgment, whys)
	case isPath:
		said := ""
		// adviceKind is which rung spoke, for the verdict to name.
		//
		// NAMING IS NOT HOLDING. A kind is both an identity and a marker key, and the
		// two are separable: a rung sets this to be nameable, and separately chooses
		// whether to route its text through markers.Once.
		//
		// Enrolling these rungs in the gate as a side effect of naming them broke the
		// harness probe, which fires the AGENTS.md advisory once per wired harness and
		// reads the verdict: the first firing spent the marker and the other three
		// harnesses read `pass`, so `magus doctor` reported the guard uncovered. The
		// rungs below name themselves and speak every time, which is what they did
		// before they had names.
		adviceKind := hint.MarkerKind("")
		// Graded ahead of the rules, though it speaks near the end of them: the project
		// this write lands in is recorded whatever verdict they reach, so it cannot be
		// resolved inside a rung that a louder rule skips.
		drift := gradeScopeDrift(ctx, deps, facts, actingLease, input)
		// spoken reports that a rule MATCHED, which is not the same as a rule that
		// produced text. A once-per-session advisory that already fired this session
		// matched and stayed quiet, and the rules below it must not step into the silence
		// it left: without this the second write to a skill source would draw the
		// new-directory advisory instead of nothing.
		spoken := false
		// The checkout's own cache dir speaks before the job store, and it is the only rule
		// that does. Every lease-scoped verdict below is computed from files in there, so
		// a worker whose write paths happen to cover the dir must not be told it owns the
		// dir: what it is editing is whether the boundary was checked.
		if d := newConsentCheck(effectiveDialect(deps.ShellDialect), location, callDir).denyWrite(input, write); d.refused() {
			refuseWith(denyRuleConsentIsAPersons, d)
		}
		if reason := denyCacheDirPath(location, input); reason != "" {
			refuse(denyRuleCacheDirWrite, reason)
		}
		if reason := denyTokenStatePath(location, input); reason != "" {
			refuse(denyRuleTokenState, reason)
		}
		denyUndeclared("")
		if judgment.Decision != verdict.Deny {
			switch g := gradeLeasedEdit(ctx, deps, actingLease, input, write); g.Decision {
			case verdict.Deny:
				refuseWith(denyRuleName(cmp.Or(g.Rule, string(denyRuleLeaseWrite))), denial{Say: g.Reason, Why: g.Why, Next: g.Next})
			case verdict.Advise:
				// Held by its own key when it has one; lease-state only names the rest.
				adviceKind = cmp.Or(g.Kind, hint.MarkerKind(advisoryLeaseState))
				said, spoken = deps.heldBy(markers, string(adviceKind)).Once(cmp.Or(g.Key, g.Kind), g.Context), true
				whys[g.Context] = g.Why
			}
		}
		// Raised to deny it refuses whatever spoke above, as a lease past its deadline does.
		if judgment.Decision != verdict.Deny {
			if a := adviseModelTierContext(ctx, deps, location, who, facts, actingLease); a.Say != "" {
				if s, _ := deps.setting(string(advisoryModelTierContextCap)); s.Decision == builtin.Deny {
					refuseWith(denyRuleName(advisoryModelTierContextCap), denial{Say: a.Say, Why: a.Why})
				} else if !spoken {
					said, adviceKind, spoken = deps.heldBy(markers, string(advisoryModelTierContextCap)).Once(advisoryModelTierContextCap, a.Say), advisoryModelTierContextCap, true
					whys[a.Say] = a.Why
				}
			}
		}
		if judgment.Decision != verdict.Deny {
			if g := denyVCSOffSwitch(actingLease, input, write); g.Decision == verdict.Deny {
				refuse(denyRuleName(g.Rule), g.Reason)
			}
		}
		if judgment.Decision != verdict.Deny {
			if reason := denyDeviationWrite(input, write); reason != "" {
				refuse(denyRuleDeviationAuthor, reason)
			}
		}
		if judgment.Decision != verdict.Deny {
			switch g := gradeHookWiringWrite(location.workspace, actingLease, who.Agent != "", input); g.Decision {
			case verdict.Deny:
				refuse(denyRuleHookWiringWrite, g.Reason)
			case verdict.Advise:
				if !spoken {
					said, adviceKind, spoken = deps.heldBy(markers, string(g.Kind)).Once(g.Kind, g.Context), g.Kind, true
					whys[g.Context] = g.Why
				}
			}
		}
		// Last of the denies: a refused write has nothing to learn first.
		// A write outside the workspace is not briefed.
		briefable := inSource(location.workspace, input)
		if judgment.Decision != verdict.Deny && briefable {
			if reason := denyBuzzWriteWithoutSkill(skills, req.ObservesSkillLoads, location.workspace, input); reason != "" {
				refuse(denyBuzzUnbriefed, reason)
			}
		}
		if judgment.Decision != verdict.Deny && briefable && !removesOnly(write) {
			if reason := denyArchitectureWithoutSkill(facts, skills, req.ObservesSkillLoads, location.workspace, newSourceDir(location.workspace, input)); reason != "" {
				refuse(denyArchitectureUnbriefed, reason)
			}
		}
		if judgment.Decision != verdict.Deny {
			if reason := denyAmbiguousCIWord(facts, hostCIPath(input)); reason != "" {
				refuse(denyRuleAmbiguousCIWord, reason)
			}
		}
		// A script is judged by what running it would be judged by, and the write is the
		// last moment that costs nothing to change. Its verdict is graded already.
		if judgment.Decision != verdict.Deny {
			if v, refused := pending.hold(deps, denyScriptWrite(ctx, deps, input, write)); refused {
				judgment.Decision, judgment.Reason, judgment.Rule = verdict.Deny, v.Deny, v.RuleName()
				whys[v.Deny] = v.Why
			}
		}
		// The generated-output rule is definitive (it reads declared globs), so it
		// outranks the heuristics below; the instruction-file nudge is a heuristic on
		// the filename and only fills the silence it leaves.
		if judgment.Decision == verdict.Defer && !spoken {
			if a := adviseGeneratedWrite(ctx, deps, input); a.Say != "" {
				said, adviceKind, spoken = a.Say, advisoryGeneratedWrite, true
				whys[a.Say] = a.Why
			}
		}
		// The notes rule DENIES, so it is checked before the advisories: a verdict that
		// blocks is not something to fall through to.
		if judgment.Decision == verdict.Defer && !spoken {
			if reason := denyNotesWrite(ctx, deps, input); reason != "" {
				refuse(denyRuleNotesAuthor, reason)
			}
		}
		if judgment.Decision == verdict.Defer && !spoken {
			if a := adviseInstalledSkillWrite(input); a.Say != "" {
				said, adviceKind, spoken = a.Say, advisoryInstalledSkill, true
				whys[a.Say] = a.Why
			}
		}
		// Every rung below advises about THIS workspace, so a write outside it (a scratch
		// file, a user-level config) is none of their business. The two rungs above still
		// speak: host wiring and an installed skill live outside a workspace by design.
		if deps.scope.outside(input) {
			spoken = true
		}
		if judgment.Decision == verdict.Defer && !spoken {
			if a := adviseInstructionWrite(input); a.Say != "" {
				said, adviceKind, spoken = a.Say, advisoryInstruction, true
				whys[a.Say] = a.Why
			}
		}
		// Both of these are inert outside magus's own checkout; see magusOwnSourceTree.
		if judgment.Decision == verdict.Defer && !spoken {
			if a := adviseAgentSourceWrite(location.workspace, input); a.Say != "" {
				said, adviceKind, spoken = deps.heldBy(markers, string(advisorySkillSource)).Once(advisorySkillSource, a.Say), advisorySkillSource, true
				whys[a.Say] = a.Why
			}
		}
		if judgment.Decision == verdict.Defer && !spoken {
			if a := adviseDescriptorWrite(location.workspace, input); a.Say != "" {
				said, adviceKind, spoken = deps.heldBy(markers, string(advisoryRegenSource)).Once(advisoryRegenSource, a.Say), advisoryRegenSource, true
				whys[a.Say] = a.Why
			}
		}
		// Above the new-directory rule because it is the wider question: whether this
		// write belongs in this session at all outranks how its unit is laid out.
		if judgment.Decision == verdict.Defer && !spoken && drift.advice.Say != "" {
			// Not held here: gradeScopeDrift already gates its own firing, on the PROJECT
			// as well as the kind, because a second drift into a different project is a
			// second fact. Re-holding it on the kind alone would report only the first.
			said, adviceKind, spoken = drift.advice.Say, advisoryScopeDrift, true
			whys[drift.advice.Say] = drift.advice.Why
		}
		// Naming advice in a populated directory fires once per session.
		if judgment.Decision == verdict.Defer && !spoken {
			if a := adviseNewFileName(location.workspace, input); a.Say != "" {
				said, adviceKind, spoken = deps.heldBy(markers, string(advisoryNewFile)).Once(advisoryNewFile, a.Say), advisoryNewFile, true
				whys[a.Say] = a.Why
			}
		}
		// Each new directory deserves its own reminder until the skill loads.
		if judgment.Decision == verdict.Defer && !spoken && (!req.ObservesSkillLoads || !skillLoaded(skills, architectureSkill)) {
			if a := adviseNewSourceDir(location.workspace, input); a.Say != "" {
				said, adviceKind = a.Say, advisoryNewSourceDir
				whys[a.Say] = a.Why
			}
		}
		if judgment.Decision == verdict.Defer && said != "" {
			judgment.Decision = verdict.Advise
			judgment.Context = said
			judgment.Rule = string(adviceKind)
		}
		judgment = deps.gradeAdvice(judgment)
		pending.speak(markers, &judgment, whys)
		// The workspace's magus\guard.write rule, last because it may only add.
		judgment, ruleRecord = gradeWorkspaceWrite(ctx, deps, judgment, input, write, actingLease, who, stateAt)
		if req.Form != "" && location.workspace != "" && judgment.Decision != verdict.Deny && !outsideAnyWorkspace(input, location) {
			refuse(denyRuleAgentAuthoring, "Create or replace workspace content with splice: "+spliceRoute+". For a template, pass emit's rendered text to splice.")
		}
		gradeRemainingPatchFiles(ctx, deps, req, who, callDir, actingLease, env.Patch, &judgment)
		// Placement is per creation, even after the naming advice fired.
		// Adding it after grading cannot introduce a refusal.
		if briefable && !removesOnly(write) && (!spoken || adviceKind == advisoryNewFile) {
			advisePlacement(ctx, deps, location, standing.row, input, who.Host != "", &judgment)
		}
		// A denied write never happens, so it never touched anything.
		if judgment.Decision != verdict.Deny {
			drift.record()
		}
	default:
		// The sibling-checkout and cache-dir rules read the FILESYSTEM, so neither can
		// live inside Evaluate's pure rule set; ranking them is pure, and is
		// where the ordering is tested. The cache dir is outermost: what it refuses
		// outranks every other deny on the line (internal/guard/cache.go).
		shellD := effectiveDialect(deps.ShellDialect)
		if callDir == "" {
			callDir = location.dir
		}
		deps.callDir = callDir
		if persists && preauth == "" {
			defer func() { offerRetrospective(skills, location.workspace, input, shellD, &judged) }()
		}
		v := judgeShellLine(ctx, deps, location, callDir, input, shellD)
		// Nothing to park on a read-only row; a writer still gets the advice.
		if v.advisoryName() == string(advisoryCheckpointState) && standing.declared && standing.row.ReadOnly {
			v = ShellVerdict{}
		}
		// Outside judgeShellLine: it reads session state (which skills have loaded) rather
		// than the line alone, and a remedy graded by that function never writes Buzz.
		v = deps.rankGraded(v, denyBuzzUnbriefed, denyBuzzAuthorWithoutSkill(skills, req.ObservesSkillLoads, location.workspace, input, shellD), rankBuzzAuthor)
		// The rules below read and spend the caller's own session record, which is why they
		// sit here rather than in the pure rule set a remedy is graded by.
		now := time.Now()
		// judgeRead lets this caller's next whole read of the file through.
		if v.Deny != "" && v.Rule.Name == denyRuleReadNavigation {
			facts.MarkFired(hint.MarkerKind(fmt.Sprintf("whole-read-%s-%s", shortHash(who.Agent), shortHash(v.Rule.Arg))))
		}
		if v.Deny == "" {
			v = stronger(v, deps.grade(gradeReadPaging(deps, facts, who.Agent, callDir, input, shellD)))
		}
		waiter, waits := waiterCall(ctx, deps, facts, env, req.CallBackground, actingLease, who.Agent, input, shellD, now)
		if waits {
			v = stronger(v, gradeWaiter(deps, facts, who.Agent, waiter, now))
		}
		if v.Deny == "" {
			v = stronger(v, deps.grade(judgeHeredocWrites(ctx, deps, req, who, callDir, actingLease, input, shellD)))
		}
		if v.Deny == "" {
			v = stronger(v, judgeStartedCalls(ctx, deps, req, who, location, callDir, actingLease, input, shellD))
		}
		if v.Deny == "" {
			if reason := denyAmbiguousCIWord(facts, assumesCIWord(input)); reason != "" {
				v = ShellVerdict{Deny: reason, Rule: denyRule{Name: denyRuleAmbiguousCIWord},
					Why: "The bare word \"ci\" names both the magus target and the host's CI/CD; picking either before the person clarifies is the assumption this rule stops."}
			}
		}
		var unbriefed string
		if structureProbe(input, location.workspace) {
			unbriefed = denyArchitectureWithoutSkill(facts, skills, req.ObservesSkillLoads, location.workspace, "")
		}
		switch v = deps.rankGraded(v, denyArchitectureUnbriefed, unbriefed, rankArchitectureUnbriefed); {
		case v.Deny != "":
			// A bound worker's raw tool is refused naming its check, the remedy it can run,
			// rather than raw-tool's generic target.
			if v.Rule.Name == denyRuleRawTool && preauth == "" {
				if d := denyWorkerRawTool(ctx, deps, actingLease, input); d.refused() {
					if refuseWith(denyRuleWorkerCheckOnly, d); judgment.Decision == verdict.Deny {
						break
					}
				}
			}
			// These are the denies that hold for everyone, so a pre-authorization does not
			// reach them: whole-tree VCS, a pipe or redirect of magus's own output, a raw
			// language tool, a relocated checkout. A next magus served would not carry one
			// anyway, and the structural test is what says so before it ships.
			judgment.Decision = verdict.Deny
			judgment.Reason = v.Deny
			judgment.Rule = v.RuleName()
			whys[v.Deny] = v.Why
			if v.Rule.Name == denyRuleSiblingCheckout {
				lead, next := siblingCheckoutRemedy(callDir, input, shellD)
				v = v.withRemedy(lead, next...)
			}
			remedy = v
		case v.demoted:
			pending.hold(deps, v)
		case v.Context != "" && preauth == "":
			if held := markers.OnceOrBrief(v.Kind, v.Context, v.Brief); held != "" {
				judgment.Decision = verdict.Advise
				judgment.Context = held
				judgment.Rule = v.advisoryName()
				whys[v.Context] = v.Why
			}
		}
		// Whatever else refused the line, a change in the wrong place has to move first, and no
		// rewording reaches the person's settings.
		if rule, d := denyPlacement(ctx, deps, commandRuleInput{command: input, dialect: shellD}, location); d.refused() {
			refuseWith(rule, d)
			remedy = ShellVerdict{}
		}
		if d := denyConsentCommand(env, readOnlyTool, location, callDir, input, shellD); d.refused() {
			refuseWith(denyRuleConsentIsAPersons, d)
			remedy = ShellVerdict{}
		}
		// The shell half of hook-wiring-write: a redirect, cp or mv reaches the same files a
		// write tool does. Only the deny arm, so a person's own session keeps its allowance.
		if judgment.Decision != verdict.Deny {
			if reason := denyHookWiringCommand(location, callDir, actingLease, who.Agent != "", input, shellD); reason != "" {
				refuse(denyRuleHookWiringWrite, reason)
			}
		}
		if judgment.Decision != verdict.Deny && location.workspace != "" && req.Form != "" && mcpTool == "" && !readOnlyTool && (preauth != "" || !leaseGradesVCS(ctx, deps, actingLease, input, shellD)) {
			if reason := agentAuthoringCommand(input, shellD, authoringLocation(ctx, location, actingLease), callDir); reason != "" {
				refuse(denyRuleAgentAuthoring, reason)
			}
		}
		denyUndeclared(input)
		if judgment.Decision != verdict.Deny {
			if d := denyAgentGrant(input, shellD); d.refused() {
				refuseWith(denyRuleGrantIsAPersons, d)
			}
		}
		// The job store's half of the shell-command rules, ranked BELOW the rules above
		// (a sibling checkout's gate is the wrong tree before it is the wrong scope).
		// Every one is ROLE-scoped, which is what a pre-authorization stands down: the
		// command came from magus, computed for this role, so refusing it here would be
		// the tool disagreeing with itself.
		for _, rule := range []roleScopedRule{
			{denyRuleLeaseRowUnknown, denyUnknownRowMembers},
			{denyRuleLeaseCheckout, denyLeaseCheckout},
			{denyRuleLeasePaused, denyPausedLease},
			{denyRuleLeaseGate, denyLeaseScopedGate},
			{denyRuleWorkerCheckOnly, denyWorkerRawTool},
			{denyRuleName(advisoryVerifyRepeat), denyRepeatVerify},
			{denyRuleLeaseVCS, leaseVCSDenial},
			{denyRuleLeaseRebind, denyLeaseScopedRebind},
			{denyRuleLeaseHarness, denyLeaseScopedHarness},
			{denyRuleLeaseWrite, oneString(denyWriteOutsideLease)},
			{denyRuleEditUngraded, denyUngradedRewrite},
			{denyRuleSleepPoll, denyRefusedRetry},
		} {
			if judgment.Decision == verdict.Deny || preauth != "" {
				break
			}
			if d := rule.judge(ctx, deps, actingLease, input); d.refused() {
				refuseWith(rule.name, d)
			}
		}
		call := shellCall{background: req.CallBackground, timeout: req.CallTimeout, foregroundDefault: req.HostForegroundDefault, foregroundMax: req.HostForegroundMax}
		if env.IsWatch {
			// The host's foreground limits are its shell tool's; a watcher has its own expiry.
			call.foregroundDefault, call.foregroundMax = 0, 0
		}
		// Read once for the two rules below, and only for a call one of them can judge.
		worker := sync.OnceValues(func() (workerRun, bool) {
			if !call.background && !call.declared() {
				return workerRun{}, false
			}
			return workerRuns(ctx, deps, actingLease, input)
		})
		// Not stood down by a pre-authorization: a served next is a command line, and
		// whether the host backgrounds it is the call's, not the line's.
		if judgment.Decision != verdict.Deny {
			if run, ok := worker(); ok {
				if d := denyWorkerBackgroundRun(run, call); d.refused() {
					refuseWith(denyRuleWorkerBackgroundRun, d)
				}
			}
		}
		// A watcher ends at its own expiry, so only a plain backgrounded call needs a bound.
		// A backgrounded waiter is the waiter rules' to judge: they count it toward the pile
		// and name what to wait on instead, which a bound would not.
		if judgment.Decision != verdict.Deny && !waits {
			if d := denyUnboundedBackground(input, call.background && !env.IsWatch, shellD, configuredBackgroundLimits(deps).ceiling); d.refused() {
				refuseWith(denyRuleBackgroundUnbounded, d)
			}
		}
		// The focus rule. Its DENY outranks any advisory above it, because that one is
		// about a boundary an orchestrator declared; its advisory only fills a silence.
		// Nothing runs once a deny stands: a wrong tree is a bigger mistake than a wrong
		// project, and the rule that caught it is also the cheaper one to have run.
		if judgment.Decision != verdict.Deny && preauth == "" {
			focus := gradeFocusRead(ctx, deps, actingLease, input)
			gate := deps.heldBy(markers, string(advisoryFocus))
			switch {
			case focus.Decision == verdict.Deny:
				refuse(denyRuleFocusRead, focus.Reason)
			case judgment.Decision == verdict.Defer && focus.Decision == verdict.Advise && !gate.MarkFired(advisoryFocusPath(focus.Rel)):
				if held := gate.OnceOrBrief(advisoryFocus, focus.Context, focus.Brief); held != "" {
					judgment.Decision, judgment.Context, judgment.Rule = verdict.Advise, held, string(advisoryFocus)
					whys[focus.Context] = focus.Why
				}
			}
		}
		// Not stood down by a pre-authorization: the approver owns what a needs-approval run
		// costs, whoever suggested it. An ask is graded as the deny it stands in for.
		if judgment.Decision != verdict.Deny {
			decision, reason, lapsed := gradeNeedsApproval(ctx, deps, actingLease, input)
			if decision != "" && !lapsed {
				if _, refused := pending.hold(deps, ShellVerdict{Deny: reason, Rule: denyRule{Name: denyRuleNeedsApproval}}); !refused {
					decision = ""
				}
			}
			switch decision {
			case "", verdict.Defer, verdict.Advise:
			case verdict.Ask:
				judgment.Decision, judgment.Context, judgment.Reason = verdict.Ask, "", reason
				if !req.RendersAsk {
					judgment.Decision, judgment.Reason = verdict.Deny, askUnrenderedDeny(fmt.Sprintf("running %#q", elideCommand(input)))
					whys[judgment.Reason] = fmt.Sprintf("%s\n%s", reason, askUnrendered)
				}
				judgment.Rule = string(denyRuleNeedsApproval)
			case verdict.Deny:
				judgment.Decision, judgment.Context, judgment.Reason, judgment.Rule = verdict.Deny, "", reason, string(denyRuleNeedsApproval)
				if lapsed {
					// A lapse is retried, never a standing refusal.
					judgment.Rule = string(advisoryUnfinished)
				}
			}
		}
		// Last of the worker rules: one that refuses the run outright
		// names the bigger fix.
		if judgment.Decision != verdict.Deny && judgment.Decision != verdict.Ask && preauth == "" {
			if d := denyWorkerBudgetWait(ctx, deps, actingLease, input); d.refused() {
				refuseWith(denyRuleLeaseGate, d)
			}
		}
		// The push gate, upgraded from the advisory gitGuard returned when the run log proves
		// no green gate covers this commit: every session is refused, and a leased worker's
		// reason sends the commit to its orchestrator (see gradePushWithoutGate).
		//
		// Here rather than in gitGuard because that function is pure over the parsed
		// command and this reads the run log and the revision. The rule is split the same
		// way the skill gates are: the parser decides WHAT the command is, and the arm
		// with a location decides what the workspace knows about it.
		if judgment.Rule == string(advisoryPushGate) && preauth == "" {
			ev := pushCoverage(ctx, deps, location, input, shellD, callDir)
			// The same worker test lease-vcs uses: a root session holding a parentless row
			// publishes, so its refusal names no orchestrator. A row that cannot be read
			// stays a worker.
			worker := actingLease
			if me, ok := actingLiveLease(ctx, deps, actingLease); ok && workerRole(me, deps.caller) == "" {
				worker = ""
			}
			decision, reason := gradePushWithoutGate(ev, worker)
			if ev.moved {
				decision, reason = verdict.Deny, movedPushReason
			}
			if decision != "" {
				if _, refused := pending.hold(deps, ShellVerdict{Deny: reason, Rule: denyRule{Name: denyRulePushUnverified}}); !refused {
					decision = ""
				}
			}
			if decision == verdict.Deny {
				judgment.Decision, judgment.Context, judgment.Reason = verdict.Deny, "", reason
				judgment.Rule = string(denyRulePushUnverified)
			} else if note := ev.admitted(); note != "" {
				judgment.Context = note
			}
		}
		if preauth == "" {
			pending.speak(markers, &judgment, whys)
		}
		// Gated on the command being the GATE, not on it merely spawning work: the
		// advisory's answer is to run a narrower target, and firing on one argues with
		// the caller for doing what it asked.
		if judgment.Decision == verdict.Defer && preauth == "" && commandRunsGate(input) {
			full, brief := adviseRepeatVerify(workspaceRunsDir(location.cacheDir), time.Now())
			if notice := deps.heldBy(markers, string(advisoryVerifyRepeat)).OnceOrBrief(advisoryVerifyRepeat, full.Say, brief); notice != "" {
				judgment.Decision = verdict.Advise
				judgment.Context = notice
				judgment.Rule = string(advisoryVerifyRepeat)
				whys[full.Say] = full.Why
			}
		}
		// The guard's half of the index-staleness fact; the load-bearing half rides the
		// command's own output (stale_index.go). alreadyFired is asked BEFORE the rule, not
		// after: producing this text costs a directory walk, and once the session has been
		// told, paying for it again only to discard the answer is the cost nobody sees.
		if stale := deps.heldBy(markers, string(advisoryGraphStale)); judgment.Decision == verdict.Defer && preauth == "" && !stale.AlreadyFired(advisoryGraphStale) && commandReadsGraph(input) {
			if notice := stale.Once(advisoryGraphStale, deps.graphStaleAdvice(ctx)); notice != "" {
				judgment.Decision = verdict.Advise
				judgment.Context = notice
				judgment.Rule = string(advisoryGraphStale)
			}
		}
		// The SPLIT-RUN rule's cross-call shape: the same target run again on a different
		// project set, as a separate command rather than chained on one line (that shape is
		// splitRunLineAdvice's, inside Evaluate). gradeSplitRun records this call's
		// invocation on the SESSION's facts either way, so it must run whenever nothing
		// louder already spoke, not only when it turns out to have something to say.
		if judgment.Decision == verdict.Defer && preauth == "" {
			if a, matched := gradeSplitRun(facts, input); matched {
				if held := deps.heldBy(markers, string(advisorySplitRun)).Once(advisorySplitRun, a.Say); held != "" {
					judgment.Decision = verdict.Advise
					judgment.Context = held
					judgment.Rule = string(advisorySplitRun)
					whys[a.Say] = a.Why
				}
			}
		}
		// Added to whatever advice stands rather than waiting for silence: a worker that
		// misses it parks, which no other advice on the line costs.
		if run, ok := worker(); ok && (judgment.Decision == verdict.Defer || judgment.Decision == verdict.Advise) {
			if a := adviseCheckTimeout(ctx, location, run, call); a.Say != "" {
				if held := deps.heldBy(markers, string(advisoryCheckTimeout)).Once(a.Key, a.Say); held != "" {
					whys[a.Say] = a.Why
					if judgment.Decision == verdict.Advise {
						judgment.Context += "\n\n" + held
					} else {
						judgment.Decision, judgment.Context, judgment.Rule = verdict.Advise, held, string(advisoryCheckTimeout)
					}
				}
			}
		}
		// The root's half of background-silent; a subagent's stop is background-left's. A read
		// passes, so the task's output can still be inspected before it is stopped.
		if setting, ok := deps.setting(string(denyRuleBackgroundSilent)); ok && setting.Decision != builtin.Off && who.Agent == "" && env.Read == "" && !req.DryRun && judgment.Decision != verdict.Deny {
			d, a := judgeBackgroundSilent(who.Transcript, configuredBackgroundLimits(deps), deps.heldBy(markers, string(denyRuleBackgroundSilent)), time.Now())
			switch {
			case d.refused():
				refuseWith(denyRuleBackgroundSilent, d)
			case a.Say != "" && judgment.Decision == verdict.Advise:
				judgment.Context += "\n\n" + a.Say
				whys[a.Say] = a.Why
			case a.Say != "":
				judgment.Decision, judgment.Context, judgment.Rule = verdict.Advise, a.Say, string(denyRuleBackgroundSilent)
				whys[a.Say] = a.Why
			}
		}
		judgment = deps.gradeAdvice(deps.movedUnboundedAdvice(markers, who, req.DryRun, shellD, judgment, whys))
		// The workspace's magus\guard.command rule, last because it may only add to what
		// every rule above said.
		judgment, ruleRecord = gradeWorkspaceCommand(ctx, deps, judgment, commandRuleInput{
			command:     input,
			description: description,
			dialect:     shellD,
			preauth:     preauth,
			lease:       actingLease,
			mcpTool:     mcpTool,
			readOnly:    readOnlyTool,
		}, who, stateAt)
		// Last, so a line any rule refused or put to a person binds nobody.
		if !req.DryRun && (judgment.Decision == verdict.Defer || judgment.Decision == verdict.Advise) {
			bindOnExec(ctx, location, who, input)
			releaseOnEnd(location, who, input)
			if waits {
				recordWatch(facts, who.Agent, waiter.watchCall, now)
			}
			if req.CallBackground && !env.IsWatch {
				writeAgentMarker(facts, hint.MarkerKind(fmt.Sprintf("%s%s-%s", backgroundMarkerPrefix, shortHash(who.Agent), shortHash(input))), []byte(input))
			}
		}
	}
	// The two notices about the acting lease ITSELF: a row that has finished and an id
	// magus cannot parse both leave every lease-scoped rule inert while the verdicts look
	// identical to a session nobody leased. Once per session each, and never on a deny,
	// which explains itself and was reached by a rule that did not need the row. Graded
	// before the gate, so one the workspace raised refuses every call.
	// A release request and a narrowed hold follow, told once per lease.
	judgmentPhases(ctx).enclose(phaseNotices)
	for kind, notice := range map[hint.MarkerKind]advice{
		advisoryLeaseTerminal:    adviseTerminalLease(standing, actingLease),
		advisoryLeaseInvalid:     adviseInvalidLease(actingLease),
		advisoryReleaseRequested: adviseReleaseRequested(standing.row),
		advisoryLeaseNarrowed:    adviseLeaseNarrowed(standing.row),
	} {
		if notice.Say == "" || req.Observe || judgment.Decision == verdict.Deny || judgment.Decision == verdict.Ask {
			continue
		}
		switch g := deps.grade(ShellVerdict{Context: notice.Say, Why: notice.Why, Kind: kind}); {
		case g.Deny != "":
			judgment.Decision, judgment.Reason, judgment.Context, judgment.Rule = verdict.Deny, g.Deny, "", string(kind)
			whys[g.Deny] = g.Why
			continue
		case g.Context == "":
			continue
		}
		gate := markers
		if kind == advisoryReleaseRequested || kind == advisoryLeaseNarrowed {
			gate = stallGate(stateAt.cacheDir, actingLease)
		}
		held := gate.Once(kind, notice.Say)
		if held == "" {
			continue
		}
		whys[notice.Say] = notice.Why
		if judgment.Decision == verdict.Advise {
			judgment.Context += "\n\n" + held
			continue
		}
		judgment.Decision, judgment.Context, judgment.Rule = verdict.Advise, held, string(kind)
	}
	// Graded by nothing: the notice is fixed, since it is how a session learns its own
	// checks were skipped.
	if n := started.abandoned(); n > 0 {
		judgment = applyRuleFailureNote(judgment, unfinishedNote(n), advisoryUnfinished)
	}
	// A workspace rule may ask. A wiring that cannot render the ask refuses the call, as
	// the built-in asks do, under the asking rule's name or else needs-approval.
	if judgment.Decision == verdict.Ask && !req.RendersAsk {
		judgment.Decision, judgment.Reason = verdict.Deny, fmt.Sprintf("%s\n\n%s", judgment.Reason, askUnrenderedDeny("this call"))
		judgment.Rule = cmp.Or(judgment.Rule, string(denyRuleNeedsApproval))
	}
	// Worded after every arm has spoken, so whichever rule refused is the one held to a
	// full explanation per session. An ask is never shortened: it waits on a person.
	verdictRef := ""
	if judgment.Decision == verdict.Deny && judgment.Rule != "" && !req.Observe {
		note := ""
		if tool == hookToolCommand {
			note = nothingRanNote(input, effectiveDialect(deps.ShellDialect))
		}
		shapeGate := hint.NewGate(stateAt.cacheDir, who.readerKey())
		if req.DryRun {
			shapeGate = hint.Gate{} // spends and stores nothing
		}
		// Only while the deny that computed the remedy is still the one standing: a later
		// rule's refusal is about something else.
		var next []types.NextStep
		why := whys[judgment.Reason]
		switch {
		case len(remedy.Next) > 0 && judgment.Reason == remedy.Deny:
			next = servableRemedy(ctx, deps, req, who, callDir, location.workspace, standing, actingLease, remedy.Next)
			if len(next) > 0 {
				judgment.Reason, why = remedy.Lead, remedy.Why
			}
		case len(judgment.NextSteps) > 0:
			// The workspace seam's own deny, which words its reason without the command.
			next = servableRemedy(ctx, deps, req, who, callDir, location.workspace, standing, actingLease, breadcrumbs(judgment.NextSteps))
		}
		var served []types.NextStep
		judgment.Reason, verdictRef, served = shapeDeny(ctx, shapeGate, judgment.Rule, judgment.Reason, why, note, next, req.DryRun, deniedCall{command: input, checkout: callDir, commit: deps.revision(ctx, callDir, "")})
		judgment.NextSteps = remedies(served)
	}
	if judgment.Decision == verdict.Defer && unplaced != "" && !req.Observe {
		judgment.Decision, judgment.Context, judgment.Rule = verdict.Advise, unplaced, string(advisorySpawnUnplaced)
	}
	if judgment.Decision == verdict.Advise && !req.Observe && adviceRepeated(markers, who.Agent, judgment.Rule, judgment.Context) {
		judgment.Decision, judgment.Context, judgment.Rule = verdict.Defer, "", ""
	}
	if g, ok := granted[judgment.Rule]; ok && judgment.Decision == verdict.Advise {
		judgment.Context += fmt.Sprintf("\n%s", grantNote(g))
	}
	if judgment.Decision == verdict.Advise && !req.Observe {
		judgment.Context, verdictRef = shapeAdvice(ctx, markers, judgment.Rule, judgment.Context, whys, req.DryRun)
	}
	// An observation is not a judgment, and the trail already knows the difference: an
	// AgentCommand with no Decision previews as "observed" rather than "guard: <decision>".
	// Recording the defer verdict here would have every read claim the guard ran and cleared
	// it, which is exactly the conflation --observe exists to remove. The WIRE verdict is
	// unchanged: a host still needs a decision it can parse, and defer is the true one.
	record := judgment
	if req.Observe {
		record.Decision, record.Reason, record.Context = "", "", ""
	}
	judgmentPhases(ctx).enclose("")
	if !req.DryRun {
		appendHookActivity(ctx, location, input, who, tool, actingLease, preauth, verdictRef, policyDigest, record, ruleRecord, deps.judging(callDir))
		clearHolderStopped(ctx, location, who)
	}
	return withKeychainNotice(judgment, req, tool == hookToolCommand && mcpTool == "", input, effectiveDialect(deps.ShellDialect), who.Session)
}

// judgeSource is the magus that judged a hook call and the directory it judged the call in,
// as the trail records them.
type judgeSource struct {
	binary, version, cwd string
}

// judging is the judging binary with the directory the call was judged in: dir when the
// call named one, else the hook process's own, which a glue that forwards a bare command
// runs in the call's directory.
func (d Dependencies) judging(dir string) judgeSource {
	if dir == "" {
		dir, _ = os.Getwd()
	}
	return judgeSource{binary: d.Binary, version: d.BinaryVersion, cwd: dir}
}

// judgeShellLine ranks the rules every caller meets on a shell line, whatever lease it
// holds: Evaluate's, then the ones that read the filesystem. Each is graded before it is
// ranked, so a demoted one outranks only an advisory.
func judgeShellLine(ctx context.Context, deps Dependencies, at location, callDir, line string, d Dialect) ShellVerdict {
	v := rankOwnBuild(ctx, Evaluate(ctx, deps, hardResetAsSwitch(ctx, deps, at, callDir, line, d)), ownBuildVerdict(ctx, deps, callDir, line, d))
	// A remedy computed from a script's line would run outside the directory and the
	// lines around it that the script sets up.
	script := denyScriptContent(ctx, deps, callDir, line, d)
	script.Next, script.Lead = nil, ""
	v = rankScriptContent(v, script)
	v = deps.rankGraded(v, denyRuleSiblingCheckout, denySiblingCheckout(callDir, line, d, lineOwns(ctx, deps, at, line, d)), rankSiblingCheckout)
	v = stronger(v, deps.grade(denyWorktreeRemove(ctx, deps, at, callDir, line, d)))
	v = deps.rankGraded(v, denyRuleInterpreterRewrite, denyInterpreterRewrite(ctx, at, line, d), rankInterpreterRewrite)
	v = deps.rankGraded(v, denyRuleConflictRewrite, denyConflictRewrite(ctx, at, line, d), rankConflictRewrite)
	v = deps.rankGraded(v, denyRuleConflictCommit, denyConflictCommit(ctx, at, line, d), rankConflictCommit)
	v = deps.rankGraded(v, denyRuleUnreadCommand, denyUnreadCommand(line, d), rankUnreadCommand)
	v = deps.rankGraded(v, denyRuleCacheClear, denyCacheClear(line, d), rankCacheClear)
	v = deps.rankGraded(v, denyRuleCacheDirWrite, denyCacheDirCommand(at, line, d), rankCacheDirWrite)
	v = deps.rankGraded(v, denyRuleDeviationAuthor, denyDeviationCommand(callDir, line, d), rankDeviationWrite)
	v = deps.rankGraded(v, denyRuleStaleBinary, denyContractPick(ctx, deps, at, line, d), rankContractPick)
	return deps.rankGraded(v, denyRuleTokenState, denyTokenStateCommand(at, line, d), rankTokenState)
}

// denyRuleUnreadCommand is a command word the shell computes, which no rule can read.
const denyRuleUnreadCommand denyRuleName = "unread-command"

// denyUnreadCommand is unread-command's refusal, or "" when every command word on line is
// plain. Every rule reads the program and subcommand as written, so a word the shell rewrites
// first (`\git`, `$x`, `{git,push}`) runs a command none of them judged.
func denyUnreadCommand(line string, d Dialect) string {
	word, ok := unreadCommandWord(line, d)
	if !ok {
		return ""
	}
	return denial{
		Say: fmt.Sprintf("magus workspace: spell the command plainly; the shell computes %#q before it runs.", word),
		Why: "Every rule reads the program and its subcommand as written, so a word the shell rewrites first runs a command no rule judged. Quotes that change nothing and expansions in arguments are fine.",
	}.full()
}

// rankUnreadCommand outranks only a pass or an advisory: a deny already stops the line.
func rankUnreadCommand(v ShellVerdict, reason string) ShellVerdict {
	if reason == "" || v.Deny != "" {
		return v
	}
	return ShellVerdict{Deny: reason, Rule: denyRule{Name: denyRuleUnreadCommand}}
}

// denyHookWiringCommand is hook-wiring-write on a shell line: the refusal for the first
// word the line writes, moves or removes that is the guard's installation, or "".
//
// A line running go is left to raw-tool, which advises the one relink of ./magus a checkout
// that cannot load its sources needs (MGS1021) and refuses every other build of it.
func denyHookWiringCommand(at location, callDir, actingLease string, agentAttributed bool, line string, d Dialect) string {
	if actingLease == "" && !agentAttributed {
		return ""
	}
	workspace := at.workspace
	if cmds, _ := ParseCommandsDialect(line, d); slices.ContainsFunc(cmds, func(c hint.Invocation) bool { return c.Name == "go" }) {
		workspace = ""
	}
	home := userHome()
	for _, c := range placedWriteCandidates(line, d, cmp.Or(callDir, at.dir, at.workspace), home) {
		if strings.HasPrefix(c.word, "-") {
			continue
		}
		target, placed := c.place(home)
		if !placed {
			target = c.word
		}
		if g := gradeHookWiringWrite(workspace, actingLease, agentAttributed, target); g.Decision == verdict.Deny {
			return g.Reason
		}
	}
	return ""
}

// roleScopedRule is a command rule that reads the acting lease's row, with the name its
// refusal is recorded under.
type roleScopedRule struct {
	name  denyRuleName
	judge func(context.Context, Dependencies, string, string) denial
}

// oneString adapts a rule that words its refusal as one string, verdict on the first
// line (see verdictParts).
func oneString(rule func(context.Context, Dependencies, string, string) string) func(context.Context, Dependencies, string, string) denial {
	return func(ctx context.Context, deps Dependencies, actingLease, command string) denial {
		return denial{Say: rule(ctx, deps, actingLease, command)}
	}
}

// servableRemedy keeps the remedies a dry run of Judge passes for who, under the acting
// lease, in callDir, judged as not yet served: a served next is pre-authorized, so one the
// role may not run must never be served. A worker's placement of ./magus is kept whatever
// its write paths, as the only way a worker gets its base's binary.
func servableRemedy(ctx context.Context, deps Dependencies, req Request, who hookAttribution, callDir, root string, standing leaseStanding, actingLease string, next []types.NextStep) []types.NextStep {
	if gradingRemedy(ctx) {
		return nil
	}
	role, writePaths := hint.LeaseRole(standing.rows, actingLease)
	candidates := hint.FilterServable(role, writePaths, next)
	// Job and Git metadata sit outside the lease's file paths.
	// The recursive judgment still grades the command.
	if len(next) == 1 {
		n := next[0]
		if n.ID == hint.DenyRemedyPrefix+string(denyRuleLeaseClaim) || placesBinary(ctx, root, n, actingLease) || preparesOwnCheckout(n, standing.row, actingLease) {
			candidates = next
		}
	}
	ctx = context.WithValue(context.WithValue(ctx, gradingRemedyKey{}, true), judgmentMarkKey{}, judgmentMark{})
	call := Request{
		DryRun: true, Lease: actingLease, PendingRow: req.PendingRow, Dir: callDir,
		Host: who.Host, Form: who.Form, Session: who.Session, Agent: who.Agent, Window: who.Window,
		ObservesSkillLoads: req.ObservesSkillLoads, Tools: req.Tools, RendersAsk: req.RendersAsk,
	}
	var kept []types.NextStep
	for _, n := range candidates {
		call.Input = n.Run
		if Judge(ctx, deps, call).Decision != verdict.Deny {
			kept = append(kept, n)
		}
	}
	return kept
}

// gradingRemedyKey marks a context judging a remedy before it is served.
type gradingRemedyKey struct{}

// gradingRemedy reports a context judging a remedy before it is served: nothing about the
// remedy is pre-authorized yet, and it serves none of its own.
func gradingRemedy(ctx context.Context) bool {
	graded, _ := ctx.Value(gradingRemedyKey{}).(bool)
	return graded
}

// hookEnvelope is the JSON an agent host writes to a hook's stdin: which tool is about to
// run and with what. Only the fields the guard needs are modeled; everything else in the
// payload is ignored rather than rejected, since a host is free to add to it.
type hookEnvelope struct {
	HookEventName string `json:"hook_event_name"`
	SessionID     string `json:"session_id"`
	// ConversationID is an alternate session pointer some hosts put on the envelope
	// instead of session_id. HostAttribution prefers session_id when both are set.
	ConversationID string `json:"conversation_id"`
	// ParentConversationID is the orchestrator session on a spawn event. When set,
	// a spawn is attributed to the parent rather than the child conversation.
	ParentConversationID string `json:"parent_conversation_id"`
	// Command is a shell line at the envelope root. The tool_input.command spelling
	// is preferred when both are present.
	Command string `json:"command"`
	// Task is a spawn prompt at the envelope root. tool_input.prompt is preferred
	// when both are present.
	Task         string `json:"task"`
	SubagentType string `json:"subagent_type"`
	// Cwd is the directory the host reports the tool call runs in. It is what locates the
	// WORKER's checkout when the host runs its hooks somewhere else, such as the
	// orchestrator's directory, and with it the lease marker bound there.
	Cwd string `json:"cwd"`
	// TranscriptPath is the host's own log of this session. Recorded as a pointer so a
	// session id in the activity view leads somewhere; magus never reads the file.
	TranscriptPath string `json:"transcript_path"`
	// AgentID is the subagent making this tool call, on a host that tells a subagent's
	// calls from its root session's; "" for the root session and for hosts that do not.
	AgentID string `json:"agent_id"`
	// AgentType is that subagent's own type, on a host that names it on each of its calls.
	AgentType string `json:"agent_type"`
	// AgentTranscriptPath is that subagent's own log, on an event that reports on the
	// subagent rather than a tool call. Read only for its last usage record.
	AgentTranscriptPath string `json:"agent_transcript_path"`
	ToolName            string `json:"tool_name"`
	// ToolResponse is what a finished call returned, present only on an after-the-call
	// event. Read as any so a host that reports it as a string costs this field rather than
	// the decode of the whole envelope.
	ToolResponse any `json:"tool_response"`
	// ToolInput is read as a plain map, so a field arriving with a type this guard did
	// not expect costs that field rather than the whole decode. Typed, a numeric `op`
	// failed the unmarshal outright and the raw JSON was then judged as a shell line.
	ToolInput map[string]any `json:"tool_input"`
}

// envelopeString reads one tool_input field, treating anything that is not a string as
// absent. A host is free to add to the payload, and a field magus cannot read is one it
// has no business guessing at.
func envelopeString(input map[string]any, key string) string {
	s, _ := input[key].(string)
	return s
}

// envelopeEdits reads an `edits` list of replacements, each shaped like a single edit's
// fields. A list with any entry magus cannot read is no list at all: applying the entries
// it could read would compute a file the host is not about to write.
func envelopeEdits(input map[string]any) []textEdit {
	list, ok := input["edits"].([]any)
	if !ok {
		return nil
	}
	edits := make([]textEdit, 0, len(list))
	for _, item := range list {
		fields, ok := item.(map[string]any)
		if !ok {
			return nil
		}
		oldText, okOld := fields["old_string"].(string)
		newText, okNew := fields["new_string"].(string)
		if !okOld || !okNew {
			return nil
		}
		edits = append(edits, textEdit{OldText: oldText, NewText: newText, ReplaceAll: fields["replace_all"] == true})
	}
	return edits
}

// envelopeWritePath is the file an edit tool is about to write, or "".
//
// `file_path` is the documented spelling and the others are what the same hosts use for
// their other editors, so the fallback is any `*_path` key rather than a list magus would
// have to grow per host: `transcript_path` and `cwd` live on the envelope itself, not in
// tool_input, so nothing here can pick them up.
//
// A patch names its files in its own text, so the first of those wins over any key; the
// rest are judgePatchRest's.
func envelopeWritePath(input map[string]any) string {
	if files, _ := envelopePatch(input, false); len(files) > 0 {
		return files[0].Path
	}
	if p := envelopeString(input, "file_path"); p != "" {
		return p
	}
	keys := slices.Sorted(maps.Keys(input))
	for _, key := range keys {
		if strings.HasSuffix(key, "_path") {
			if p := envelopeString(input, key); p != "" {
				return p
			}
		}
	}
	return ""
}

// The tool labels recorded on an activity event. They are magus's OWN vocabulary, chosen by
// the call's shape and the flags the wrapper passed, never a host's tool name.
//
// A host's words for its tools live in its harness spell's mgs_listTools rows, the table a
// catch-all hook entry needs because it cannot say per tool what the tool does. The
// hostvocab linter keeps them out of guard code: a host's word for a tool may not appear as
// a string literal there, since a switch over "Read"/"Bash" is a per-host branch the
// hostagnostic linter cannot see.
const (
	hookToolCommand = "shell.command"
	hookToolWrite   = "file.write"
	hookToolRead    = "file.read"
	// hookToolCall is a call no rule could read; its recorded input is the tool's name.
	hookToolCall = "tool.call"
)

// judgeHostEvent answers an envelope with nothing to run: a stop, a scheduled prompt, or a
// tool no rule reads.
func judgeHostEvent(ctx context.Context, deps Dependencies, req Request, env hookRequest, who hookAttribution, input string) verdict.Judgment {
	// A host envelope whose tool_input carries no command, path or prompt (a todo
	// list, a search) has nothing any rule can read. Falling through judged the raw
	// JSON as a shell line, so a denied command merely NAMED inside a todo blocked
	// the tool call that wrote the todo. A call to a tool the host's tool rows do not
	// list goes on to unjudged-step instead.
	if env.AgentTranscript != "" {
		recordAgentUsage(hint.NewGate(hookLocation(ctx, deps).cacheDir, who.factsKey()), who.Agent, env.AgentTranscript)
	}
	at := hookLocation(ctx, deps)
	if env.Schedules {
		timer := gradeScheduledPrompt(hint.NewGate(at.cacheDir, who.factsKey()), hint.NewGate(at.cacheDir, who.callerKey()), who.Transcript, time.Now())
		if v := deps.grade(timer); v.Deny != "" {
			return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Deny, Reason: v.Deny, Rule: v.RuleName()}
		}
	}
	v, ok := judgeStop(deps, hint.NewGate(at.cacheDir, who.callerKey()), input, req.HostResumesOnBackgroundFrom, time.Now())
	if !ok {
		v = verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Defer}
	}
	lease, _ := resolveLease(who, req.Lease, boundJob(who, at).Job)
	if v.Decision != verdict.Deny {
		if unfiled, judged := judgeStopUnfiled(withJobStoreRows(ctx, at), deps, input, who, at, lease); judged && (unfiled.Decision == verdict.Deny || v.Decision == verdict.Defer) {
			v = unfiled
		}
	}
	v, handed := gradeHandedStop(withJobStoreRows(ctx, at), deps, req, v, who, at, lease)
	if !req.DryRun && !req.Observe {
		recordHandedReply(hint.NewGate(at.cacheDir, who.factsKey()), who.Agent, handed)
		if _, err := endStoppedSession(ctx, jobs.NewStore(at.jobs()), who.caller(), input, req.HostResumesOnBackgroundFrom, v); err != nil {
			v.Context = fmt.Sprintf("%smagus workspace: the job store did not end the job this session held: %s", strings.TrimPrefix(v.Context+"\n", "\n"), err)
		}
	}
	return v
}

// decodeHookEnvelope pulls the thing to judge out of a host's hook payload, reporting
// whether the input was an envelope at all.
//
// Reading it here keeps `jq` off the critical path of every tool call, and lets
// attribution come from the payload rather than from flags a wrapper has to
// remember. A payload carrying file_path rather than command is a write, so the
// envelope also answers the --path question.
//
// A payload with a file_path rather than a command is a WRITE, which is the --path
// question, so the envelope decides that too: a caller that pipes real JSON should not
// also have to know which flag its shape implies.
//
// The envelope cannot tell a read from a write on its own (both arrive carrying a
// file_path), so it does not try. --observe is what separates them, and only the wrapper
// can set it, because only the wrapper knows which of its host's tools merely look.
//
// A payload carrying a PROMPT rather than either is a spawn: it is RECORDED, and never judged
// as a shell line. A prompt that merely MENTIONS a denied command would otherwise block the
// spawn describing it; the commands it presents as ones to run are graded on their own
// (internal/guard/brief.go).
//
// Anything that is not an object with a usable tool_input is left alone and judged as the
// literal text it is: the bare-command form keeps working exactly as before.
//
// tools are the host's tool rows, which say what a tool does where the input's shape
// cannot: a file path is a read or a write, and an inert tool has nothing to judge.
//
// A Step record of kind tool reads as the envelope it stands for. A
// record of any other kind is no envelope: Judge hands it to JudgeStep.
func decodeHookEnvelope(raw string, tools agent.ToolRows) (hookRequest, bool) {
	if !strings.HasPrefix(raw, "{") {
		return hookRequest{}, false
	}
	var env hookEnvelope
	if step, ok := stepRecord(raw); ok {
		if !hostToolStep(step) {
			return hookRequest{}, false
		}
		env = hookEnvelope{ToolName: step.Name, ToolInput: step.Input, Cwd: step.Dir, SessionID: step.Session, AgentID: step.Agent}
	} else if err := json.Unmarshal([]byte(raw), &env); err != nil {
		return hookRequest{}, false
	}
	req := hookRequest{Cwd: env.Cwd, Who: hookAttribution{
		Session:    envelopeSession(env),
		Transcript: env.TranscriptPath,
		Event:      env.HookEventName,
		Agent:      env.AgentID,
	}}
	if env.AgentID != "" {
		req.CallerType = env.AgentType
	}
	tool := magusToolCall(env.ToolName)
	spawnPrompt, isSpawn := envelopeSpawn(env.ToolInput)
	continueTarget, continueMessage, continuesAgent := envelopeContinuation(env.ToolInput)
	capability := tools.Capability(env.ToolName)
	files, isPatch := envelopePatch(env.ToolInput, capability == types.ToolWrites)
	command := cmp.Or(envelopeString(env.ToolInput, "command"), envelopeString(env.ToolInput, "cmd"))
	switch {
	case tool != "":
		// An MCP call to one of magus's own tools, normalized to the one shape every
		// rule here reads: a command line. It is the SAME work the CLI verbs do, through
		// a different transport, so a rule that held on one channel would move the
		// traffic rather than stop it. Judged on the TOOL NAME rather than on a param
		// being present: requiring `op` left the tools that do not carry one,
		// client and status among them, reaching no rule at all.
		// No workspace at cwd leaves root empty, and a client script named by path then reads
		// as unread.
		root, _ := workspace.FindRoot(env.Cwd)
		req.Value = buildCall(tool, env.ToolInput, root)
		req.MCPTool, req.ReadOnlyTool, req.MCPInput, req.MCPRoot = tool, mcpReadsOnly(tool, env.ToolInput), env.ToolInput, root
	case capability == types.ToolInert && envelopeString(env.ToolInput, "skill") == "":
		// Ahead of every shape: a web fetch's prompt is no spawn's brief, and a tool that
		// touches nothing has nothing to judge whatever its fields are called.
		req.NothingToJudge = true
	case isPatch && (capability == "" || capability == types.ToolWrites):
		// A patch is a write, whichever field the host put it in. Ahead of the command arm
		// because one host sends it as `command`, where it would be judged as a shell line.
		if len(files) == 0 {
			req.NothingToJudge = true
			req.UnjudgedTool = unjudgedTool(env, tools)
			break
		}
		req.Value, req.IsPath = files[0].Path, true
		req.Write = writeFields{Content: patchContent(files)}
		req.Patch = files
	case command != "":
		req.Value = command
		if dir := envelopeString(env.ToolInput, "workdir"); dir != "" {
			req.Cwd = dir
			if !filepath.IsAbs(dir) {
				req.Cwd = filepath.Join(env.Cwd, dir)
			}
		}
		req.Description = envelopeString(env.ToolInput, "description")
		// Only an explicit true, as for a spawn. A JSON number decodes as float64.
		req.CallBackground = env.ToolInput["run_in_background"] == true
		if ms, ok := env.ToolInput["timeout"].(float64); ok && ms > 0 {
			req.CallTimeout = time.Duration(ms) * time.Millisecond
		}
		// A watcher always runs in the background, so a rule about backgrounded work holds
		// on it too.
		if d, ok := envelopeWatch(env.ToolInput); ok {
			req.IsWatch, req.WatchFor, req.CallBackground = true, d, true
		}
	case capability == types.ToolRuns && (envelopeString(env.ToolInput, "path") != "" || envelopeString(env.ToolInput, "name") != ""):
		// No command, but a tree's path or a new tree's name:
		// every later call of the session runs there.
		req.Enters, req.Tool = true, env.ToolName
		req.EntersNew = envelopeString(env.ToolInput, "name")
		if dir := envelopeString(env.ToolInput, "path"); dir != "" {
			req.Value = dir
			if !filepath.IsAbs(dir) {
				req.Value = filepath.Join(env.Cwd, dir)
			}
		}
	case env.Command != "":
		req.Value = env.Command
	case nativeSearchLine(env.ToolInput) != "" && envelopeWritePath(env.ToolInput) == "":
		// A host's own content or file search, judged as the shell line it stands for so
		// the search rules hold on that channel too.
		req.Value = nativeSearchLine(env.ToolInput)
	case envelopeWritePath(env.ToolInput) != "" && tools.Capability(env.ToolName) == types.ToolReads:
		// A file path is a read or a write, and only the tool knows which.
		req.Value = envelopeWritePath(env.ToolInput)
		req.Read = readLine(req.Value, env.ToolInput)
		req.LoadedSkill = envelopeSkillRead(env.ToolInput)
	case envelopeWritePath(env.ToolInput) != "":
		req.Value, req.IsPath = envelopeWritePath(env.ToolInput), true
		// Read by shape, like the path: a whole-file write carries its content, an edit the
		// text it replaces and the replacement. Another shape leaves all three empty.
		req.Write = writeFields{
			Content:    envelopeString(env.ToolInput, "content"),
			OldText:    envelopeString(env.ToolInput, "old_string"),
			NewText:    envelopeString(env.ToolInput, "new_string"),
			ReplaceAll: env.ToolInput["replace_all"] == true,
			Edits:      envelopeEdits(env.ToolInput),
		}
		// A host with no skill tool loads a skill by opening its SKILL.md.
		req.LoadedSkill = envelopeSkillRead(env.ToolInput)
	case envelopeString(env.ToolInput, "skill") != "":
		// A skill load carries nothing to judge; it is recorded so a later spawn can ask
		// whether the session read the brief. The FIELD name is magus's contract with the
		// host config, the way `command` and `file_path` are; the host's tool name stays
		// in its own matcher.
		req.LoadedSkill = envelopeString(env.ToolInput, "skill")
		req.NothingToJudge, req.skillEvent = true, capability == types.ToolInert
	case envelopeSchedules(env.ToolName, env.ToolInput):
		// A prompt queued for a later turn of this session, not a brief for a new agent.
		req.NothingToJudge, req.Schedules = true, true
	case capability == types.ToolContinues && continuesAgent:
		req.IsContinue, req.Tool = true, env.ToolName
		req.Target, req.Value = continueTarget, continueMessage
	case isSpawn || env.Task != "":
		req.Value = cmp.Or(spawnPrompt, env.Task)
		req.IsSpawn = true
		req.Tool = env.ToolName
		// An omitted model inherits the parent’s choice.
		req.DeclaredModel, req.StartsProposal = envelopeString(env.ToolInput, "model"), envelopeString(env.ToolInput, "proposal_id") != ""
		req.Spawn = spawnFields{
			ReasoningEffort: envelopeString(env.ToolInput, "reasoning_effort"),
			Effort:          envelopeString(env.ToolInput, "effort"),
			Variant:         envelopeString(env.ToolInput, "variant"),
			Context:         envelopeString(env.ToolInput, "context"),
			AgentType:       cmp.Or(envelopeString(env.ToolInput, "subagent_type"), env.SubagentType, envelopeString(env.ToolInput, "agent_type")),
			Description:     envelopeSpawnDescription(env.ToolName, env.ToolInput),
			Name:            cmp.Or(envelopeString(env.ToolInput, "name"), envelopeString(env.ToolInput, "task_name")),
			// Only an explicit true: a host whose default is to background agents still
			// reports false here, because a default is not something the caller asked for.
			Background: env.ToolInput["run_in_background"] == true,
			// Any declared isolation mode means the child is not sharing this checkout.
			Isolated: envelopeString(env.ToolInput, "isolation") != "",
		}
		req.AfterCall = env.ToolResponse != nil
		req.SpawnedAgent = spawnedAgentID(env.ToolResponse)
		if env.ParentConversationID != "" {
			req.Who.Session = env.ParentConversationID
		}
		// Most specific label first. A subagent TYPE names what was delegated to and repeats
		// across spawns, so it groups a spawn feed; a description is per-spawn prose; the
		// tool name is the last resort that at least says a spawn happened.
		req.Child = cmp.Or(
			envelopeString(env.ToolInput, "subagent_type"),
			env.SubagentType,
			envelopeString(env.ToolInput, "agent_type"),
			envelopeString(env.ToolInput, "description"),
			envelopeString(env.ToolInput, "title"),
			envelopeString(env.ToolInput, "task_name"),
			env.ToolName,
		)
	case continuesAgent:
		// A message addressed to an agent that already exists: the continuation of a
		// subagent. Read by shape like every arm above, so a host's name for the tool
		// stays in its own matcher. The message goes unjudged for the reason a spawn
		// prompt does, and a structured message has no text to hand the rule.
		req.IsContinue = true
		req.Tool = env.ToolName
		req.Target, req.Value = continueTarget, continueMessage
	default:
		// A payload that identifies itself as a host hook is an envelope even when its
		// tool_input holds nothing this guard reads. Reporting "not an envelope" here sent
		// the raw JSON to the shell rules, which read a denied command quoted inside a todo
		// or a search string as the command about to run and blocked it.
		//
		// Keyed on the envelope's OWN fields, so a bare `{"tool_input":{}}` (which names no
		// host event and could be anything) still falls through to the literal form.
		if env.HookEventName == "" && env.ToolName == "" && env.SessionID == "" && env.ConversationID == "" {
			return hookRequest{}, false
		}
		req.NothingToJudge = true
		req.UnjudgedTool = unjudgedTool(env, tools)
		if env.AgentID != "" {
			req.AgentTranscript = env.AgentTranscriptPath
		}
		// An event naming a subagent and no tool call, and carrying no log of a finished
		// one, reports the child starting.
		if env.AgentID != "" && env.ToolName == "" && env.AgentTranscriptPath == "" && len(env.ToolInput) == 0 {
			req.ChildStarted = env.AgentID
		}
	}
	req.AfterCall = req.AfterCall || req.IsContinue && env.HookEventName == "PostToolUse"
	req.Inert = req.NothingToJudge && tools.Capability(env.ToolName) == types.ToolInert &&
		req.LoadedSkill == "" && req.ChildStarted == "" && req.AgentTranscript == ""
	return req, true
}

// denyEnterCheckout refuses tool's move of the session anywhere but an owned
// checkout (see [ownedCheckouts]). A new tree, named by name, is no job's.
func denyEnterCheckout(tool, path, name string, owned []string) denial {
	if path != "" && slices.ContainsFunc(owned, func(root string) bool { return samePath(root, path) }) {
		return denial{}
	}
	target := path
	if path == "" {
		target = fmt.Sprintf("a new tree %q", name)
	}
	allowed := "no checkout, since no job gives this caller one"
	if len(owned) > 0 {
		allowed = strings.Join(owned, " or ")
	}
	return denial{
		Say: fmt.Sprintf("magus workspace: %s may enter %s, not %s.", tool, allowed, target),
		Why: "A job's checkout is where its write paths, check and binary hold, and the guard grades its calls against it. " +
			"A tree no job owns has none of them, so a worker that moved there would be graded against nothing.",
	}
}

// gradeScheduledPrompt refuses a queued prompt as a timer while the session has
// work whose own notice would wake it. With nothing pending it passes.
func gradeScheduledPrompt(facts, stops hint.Gate, transcript string, now time.Time) ShellVerdict {
	if !pendingWork(facts, stops, transcript, now) {
		return ShellVerdict{}
	}
	return ShellVerdict{Deny: denySleepTimer, Why: denySleepTimerWhy, Rule: denyRule{Name: denyRuleSleepPoll}}
}

// pendingWork is a background task still running or a child the host has not
// said stopped.
func pendingWork(facts, stops hint.Gate, transcript string, now time.Time) bool {
	if transcript != "" {
		if tasks, err := sessions.LiveBackgroundTasks(transcript, facts.CacheDir(), now); err == nil && len(tasks) > 0 {
			return true
		}
	}
	return slices.ContainsFunc(facts.Kinds(spawnedAgentPrefix), func(kind hint.MarkerKind) bool {
		rec, ok := readMarker[spawnedAgent](facts, kind)
		return ok && !stoppedAgent(facts, stops, rec.ID)
	})
}

// envelopeSession picks the session pointer from the fields a host may send.
// session_id wins when both it and conversation_id are present.
func envelopeSession(env hookEnvelope) string {
	if env.SessionID != "" {
		return env.SessionID
	}
	return env.ConversationID
}

// HostAttribution reads the two pointers only a host knows out of its hook payload: its
// session id and its transcript path. Both are empty for anything that is not such an
// envelope, so a caller may hand it whatever arrived on stdin.
//
// Exported because the checkpoint command reads the same payload for the same two fields.
// A second decoder there would be a second copy of a wire contract, which is the drift
// internal/agent's guard constants were moved out of package main to avoid.
func HostAttribution(raw string) (session, transcript string) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "{") {
		return "", ""
	}
	var env hookEnvelope
	if json.Unmarshal([]byte(raw), &env) != nil {
		return "", ""
	}
	if env.SessionID != "" {
		return env.SessionID, env.TranscriptPath
	}
	return env.ConversationID, env.TranscriptPath
}

// hookRequest is what a host's payload asked the guard to judge: the text, whether it is a
// path rather than a command, and who reported it. A spawn asks for nothing to be judged: it
// carries the handed context and the callee's label, and is recorded rather than evaluated.
type hookRequest struct {
	Value  string
	IsPath bool
	// MCPTool is the magus MCP tool Value is the rendering of, "" for any other request.
	// ReadOnlyTool is whether that call only reads, which the line cannot always say.
	MCPTool      string
	ReadOnlyTool bool
	// MCPInput is what that tool was sent, and MCPRoot the workspace its paths are read
	// against.
	MCPInput map[string]any
	MCPRoot  string
	// Description is the label the caller wrote for a shell command, "" when it wrote none.
	Description string
	// Write is the text a file write carries, each field empty when the host sent none.
	Write writeFields
	// Cwd is where the host says the call runs; "" when the envelope carried none.
	Cwd string
	// CallerType is the calling subagent's type as the host named it, "" for a root session
	// or a host that does not say.
	CallerType string
	// NothingToJudge is a recognized host envelope carrying no command, path or prompt.
	// Distinct from "not an envelope", which is judged as the literal text it is.
	NothingToJudge bool
	// Schedules is a prompt queued for a later turn, judged as a timer.
	Schedules bool
	// UnjudgedTool names the tool of a nothing-to-judge call the host's tool rows do not
	// know, "" for any other: the call no rule could read.
	UnjudgedTool string
	// Inert is a nothing-to-judge call to a tool the table calls inert, which records
	// nothing either: the read-only fast path answers it without loading any rule.
	Inert bool
	// Enters moves the session's later calls into the tree
	// Value names, or a new one named EntersNew.
	Enters    bool
	EntersNew string
	// Read is the shell line a read tool's call stands for, "" for any other call; Value
	// is then the path it reads.
	Read    string
	IsSpawn bool
	// IsContinue is a message to an existing subagent; Target is the agent it addresses.
	IsContinue bool
	Target     string
	// Spawn is what a spawn's tool_input said about the child, each field empty when the
	// host sent none.
	Spawn spawnFields
	// AfterCall is a spawn call that has already run: its envelope carries the response.
	// It is recorded and never judged, since there is no longer a call to stop.
	AfterCall bool
	// SpawnedAgent is the id the host gave the child of a spawn call that has already
	// run, read from its response. "" before the call runs, or when the response names none.
	SpawnedAgent string
	Tool         string
	Child        string
	// DeclaredModel is the model the spawning tool_input named, or "" when it named
	// none. Not called Model: that word already means the reply CHANNEL in this
	// guard's coverage vocabulary (deny=model, advise=model), so a bare Model field
	// here would read as a verdict channel rather than a spawn's own claim.
	DeclaredModel string
	// StartsProposal is true when a session start names a proposal_id the host already showed.
	StartsProposal bool
	// LoadedSkill is the skill this envelope reports as loaded, or "" when it reports
	// none. Recorded rather than judged: it is what lets a later spawn ask whether the
	// session read its brief. See denySpawnWithoutBrief.
	LoadedSkill string
	// A named load reported by a tool the host declares inert.
	skillEvent bool
	// CallBackground and CallTimeout are what a shell command's tool_input asked of the
	// host: to run it in the background, and how long to wait on it in the foreground (zero
	// when it named none).
	CallBackground bool
	CallTimeout    time.Duration
	// AgentTranscript is the log of the subagent a nothing-to-judge envelope reports on,
	// "" when it names none. Its last usage record is the subagent's context size.
	AgentTranscript string
	// ChildStarted is the id of a subagent whose start this nothing-to-judge envelope
	// reports, "" for any other: the event names the child and no tool call.
	ChildStarted string
	// Patch is every file a patch writes, in patch order; Value is the first. Nil for any
	// other request.
	Patch []patchFile
	// IsWatch is a shell command a watcher runs in the background, waking the agent on
	// each line it prints until WatchFor has passed.
	IsWatch  bool
	WatchFor time.Duration
	Who      hookAttribution
}

// hookAttribution is what the host wrapper knows about itself and cannot be
// derived here: a hook runs as a short-lived client process with no way to
// discover which agent host started it. It travels beside the input rather than
// inside the judged text because the guard's verdict must never depend on it.
type hookAttribution struct {
	Host string
	// The transcript and hook must agree on the session or parent.
	transcriptRole    types.AgentThread
	transcriptUsage   types.ContextWindow
	conflictingCaller bool
	// Form is the form of the installed hook that called, such as sh or buzz.
	Form       string
	Session    string
	Transcript string
	Event      string
	// Agent is the subagent making the call, "" for a root session or a host that does
	// not say.
	Agent string
	// Window is the terminal the call runs in; see [Request.Window].
	Window string
	// claim is [Request.Claim].
	claim string
}

// callerID is the id this caller goes by: the host's session, else the terminal window.
func (who hookAttribution) callerID() string {
	if s := strings.TrimSpace(who.Session); s != "" {
		return s
	}
	return strings.TrimSpace(who.Window)
}

// callerKeyEscaper keeps the key's delimiter out of every part. '%' is escaped too, so a
// part that already holds "%2F" cannot collide with one that held "/".
var callerKeyEscaper = strings.NewReplacer("%", "%25", "/", "%2F")

// factsKey keys FACTS about a caller, what a rule reads as "did this happen": a skill
// load, the projects written. `<host>/<caller>`, each part escaped, because two hosts may
// present the same id. The hook form is left out so a session wiring some hooks as sh
// and others as Buzz sees one set of facts. A caller with no session is keyed on its
// terminal window; with neither it is empty, so hint.Gate falls back to its anonymous
// window rather than keying every unattributed caller together.
func (who hookAttribution) factsKey() string { return FactsKey(who.Host, who.callerID()) }

// skillsKey keys the skills an AGENT has loaded: factsKey for a root session, and the
// subagent's own id beneath it for a subagent. A skill read into one context is not in
// another, so a parent's load must not brief its child, nor a child's its parent. The
// "agent" segment keeps the key from ever reading as a callerKey's host/form/caller.
func (who hookAttribution) skillsKey() string {
	key := who.factsKey()
	agentID := strings.TrimSpace(who.Agent)
	if key == "" || agentID == "" {
		return key
	}
	return fmt.Sprintf("%s/agent/%s", key, callerKeyEscaper.Replace(agentID))
}

// FactsKey is the marker key the guard files a caller's facts under, for a reader outside
// the package: `<host>/<callerID>` with each part escaped, or "" when callerID is empty.
// callerID is a host session id or a terminal window key.
func FactsKey(host, callerID string) string {
	callerID = strings.TrimSpace(callerID)
	if callerID == "" {
		return ""
	}
	return fmt.Sprintf("%s/%s", callerKeyEscaper.Replace(host), callerKeyEscaper.Replace(callerID))
}

// callerKey keys TEXT a caller has already rendered, a fire-once notice or a deny's full
// reason: `<host>/<form>/<caller>`. The sh and Buzz forms of one hook are two readers of
// their own replies, so each is told a rule in full once. Keyed and empty like factsKey.
func (who hookAttribution) callerKey() string {
	id := who.callerID()
	if id == "" {
		return ""
	}
	return fmt.Sprintf("%s/%s/%s", callerKeyEscaper.Replace(who.Host), callerKeyEscaper.Replace(who.Form), callerKeyEscaper.Replace(id))
}

// readerKey keys a deny's full text by who read it: callerKey, and the subagent beneath
// it. A subagent shares its parent's session and none of its context, so a parent's
// firing has told it nothing.
func (who hookAttribution) readerKey() string {
	key := who.callerKey()
	agentID := strings.TrimSpace(who.Agent)
	if key == "" || agentID == "" {
		return key
	}
	return fmt.Sprintf("%s/agent/%s", key, callerKeyEscaper.Replace(agentID))
}

type location struct {
	cacheDir  string
	workspace string
	// skillCopy holds the skill markers in place of skillsDir: a dry run's copy.
	skillCopy string
	// dir is where the tool call runs, which the focus rule needs and the trail does
	// not: a session opened in a subdirectory stands in a different project than the
	// workspace root does, and that difference is the whole of what focus judges.
	dir string
	// models is the judged request's Dependencies.ModelRows.
	models func() []model.Row
	// policies is what the workspace declares and how it was read, read once per judgment
	// and only when a rule asks.
	policies func() declaredIndex
	// rows is the request's Dependencies.JobReader, nil for the job store.
	rows jobtypes.Reader
	// reviewed reports whether a workspace script is committed as it stands. Nil reads
	// every script as unreviewed.
	reviewed func(file string) bool
	// held is the acting lease's checkout and paths, zero for an unbound caller. Only
	// agent-authoring reads it, to place a spell pull.
	held heldPaths
}

// jobs places the job store and checkout record of the checkout at. A user state dir that
// will not resolve is left empty: the store reports it, and the checkout reads as having
// no record.
func (at location) jobs() jobs.Location {
	stateBase, _ := xdg.StateDir()
	return jobs.Location{CacheDir: at.cacheDir, StateBase: stateBase, Root: at.workspace, Skew: contract.RefuseSkew}
}

type locationKey struct{}

// withJobStoreRows reads the job store once and pins it for the rules below, error
// included: an unreadable store and a store with no rows are different facts, and only the
// first means a rule could not be evaluated at all.
//
// Four of them grade against it on one command arm, and each used to open and parse the
// same file for itself. Nothing inside a hook call writes the store, so one snapshot is
// what those four reads already agreed on. A workspace spawn rule reads the same pin
// through magus\job.list.
//
// A read sweeps the store, and a sweep can run the VCS once per row, so a hook waits on it
// at most jobRowsBudget, ending judgeReserve before ctx does, like a workspace open. The
// read is the job_rows phase underway while it runs, so a judgment that stalls in it names
// it; one that answers leaves no row, and one that runs out pins the deadline's error and is
// recorded lapsed, which askWorkspaceRules reports as a lapse. Once one has run out in a
// judgment the rest answer at once. A dry run waits as long as ctx allows, and its sweep
// writes nothing.
//
// A caller that already swept the store, as a fork grading its check has, pins its rows
// rather than have the judgment decode and sweep the same file again.
func withJobStoreRows(ctx context.Context, at location) context.Context {
	if jobs.HasSnapshot(ctx) {
		return ctx
	}
	return rereadJobStoreRows(ctx, at)
}

// rereadJobStoreRows is withJobStoreRows over any rows already pinned, for a judgment
// that has just written the store.
func rereadJobStoreRows(ctx context.Context, at location) context.Context {
	if at.cacheDir == "" && at.rows == nil {
		return ctx
	}
	log := judgmentPhases(ctx)
	if log.lapsed(phaseJobRows) {
		return jobs.WithSnapshot(ctx, jobs.Snapshot{Err: context.DeadlineExceeded})
	}
	log.begin(phaseJobRows)
	budget := phaseBudget(ctx)
	wait, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	start := time.Now()
	reader, store := at.rows, (*jobs.Store)(nil)
	if reader == nil {
		store = at.store(isDryRun(ctx))
		reader = store
	}
	rows, err := awaitDeadline(wait, func() ([]jobtypes.Job, error) { return reader.List(wait, jobtypes.IncludingEnded()) })
	if err != nil && wait.Err() != nil {
		log.record(timedPhase(phaseJobRows, time.Since(start), budget, true))
	} else {
		log.idle()
	}
	// An embedder's reader answers rows alone: its tasks keep no attempts.
	var tries []jobtypes.Attempt
	if err == nil && store != nil {
		tries, err = store.HeldAttempts(ctx, rows, time.Now().Unix())
	}
	return jobs.WithSnapshot(ctx, jobs.Snapshot{Rows: rows, Attempts: tries, Err: err})
}

// store is the job store of at's checkout, a dry view for a dry run.
func (at location) store(dryRun bool) *jobs.Store {
	loc := at.jobs()
	loc.DryRun = dryRun
	return jobs.NewStore(loc)
}

// withOutputStore lets magus\output in a workspace rule read the output store of the
// checkout being judged, which a description citing its runs is held to. A rule has no
// workspace on its context, and this pins the store alone.
func withOutputStore(ctx context.Context, at location) context.Context {
	if at.cacheDir == "" {
		return ctx
	}
	return types.WithOutputCacheDir(ctx, at.cacheDir)
}

// withPendingRow pins the rows already read with row among them, replacing a stored row
// of the same id. An unreadable store stays unreadable: a rule must not grade a pending row
// against rows it never saw. With no snapshot pinned at all (no cache dir to read one from)
// the row is the only one the rules see.
func withPendingRow(ctx context.Context, row jobtypes.Job) context.Context {
	snap, _ := jobs.SnapshotFromContext(ctx)
	if snap.Err != nil {
		return ctx
	}
	if row.State == "" {
		row.State = jobtypes.StateDeclared
	}
	rows := slices.DeleteFunc(slices.Clone(snap.Rows), func(r jobtypes.Job) bool { return r.ID == row.ID })
	ctx = context.WithValue(ctx, pendingRowKey{}, row.ID)
	return jobs.WithSnapshot(ctx, jobs.Snapshot{Rows: append(rows, row.Clone()), Attempts: snap.Attempts})
}

type pendingRowKey struct{}

// pendingRowID is the row withPendingRow pinned, or "".
func pendingRowID(ctx context.Context) string {
	id, _ := ctx.Value(pendingRowKey{}).(string)
	return id
}

// leaseRows reports the pinned job store, reading it when nothing pinned one. A test that
// calls a single rule gets its own read, which is what every rule used to do.
func leaseRows(ctx context.Context, at location) ([]jobtypes.Job, error) {
	if pinned, ok := jobs.SnapshotFromContext(ctx); ok {
		return pinned.Rows, pinned.Err
	}
	if at.rows != nil {
		return at.rows.List(ctx, jobtypes.IncludingEnded())
	}
	return jobs.NewStore(at.jobs()).List(ctx, jobtypes.IncludingEnded())
}

// hardenCovering is harden, which keeps its rows' order, over rows narrowed to the soft
// entries covering rel, the one path a write grade asks about. Hardening every entry
// checks each against every region of its holder's diff, which ran a test-file edit
// against a 526-entry integration row past the hook's budget.
func hardenCovering(rows []jobtypes.Job, rel string, harden func([]jobtypes.Job) []jobtypes.Job) []jobtypes.Job {
	narrowed := slices.Clone(rows)
	for i, row := range rows {
		narrowed[i].Paths.Soft = slices.DeleteFunc(slices.Clone(row.Paths.Soft), func(entry string) bool {
			_, covers, _ := declarationCovering([]string{entry}, rel)
			return !covers
		})
	}
	hardened := harden(narrowed)
	out := slices.Clone(rows)
	for i := range out {
		made := slices.DeleteFunc(slices.Clone(narrowed[i].Paths.Soft), func(entry string) bool {
			return slices.Contains(hardened[i].Paths.Soft, entry)
		})
		if len(made) > 0 {
			out[i].Paths.Soft = slices.DeleteFunc(slices.Clone(rows[i].Paths.Soft), func(entry string) bool { return slices.Contains(made, entry) })
		}
	}
	return out
}

// dryRunCopies is the per-user directory a dry run's session copy is
// made in, named for the pid that made it. The sweep reads only this
// directory: the temporary directory can hold 100k entries.
func dryRunCopies() string {
	return filepath.Join(os.TempDir(), "magus-guard-dry-run-"+strconv.Itoa(os.Getuid()))
}

// dryRunCopy is at with its session state in a throwaway copy, which release removes.
func (at location) dryRunCopy(ctx context.Context, who hookAttribution) (location, func()) {
	dir, release := sessionCopy(at.cacheDir, at.skillGate(ctx, who), who.callerKey(), who.factsKey(), who.skillsKey())
	at.cacheDir, at.skillCopy = dir, dir
	return at, release
}

// sessionCopy copies into a temporary directory what the gates keyed on keys hold under
// either directory, and the served-next journal, keeping modification times, since an anonymous
// marker expires on its age. "" when there is nothing to copy or the copy cannot be made: a
// dry run then reads a session nothing was told yet, rather than write the real one.
//
// Call release once the judgment returns, never sooner: a judgment past the hook's deadline
// still reads its gates, and a gate's write recreates a removed copy. A hook process exits
// without waiting for a judgment that ran out of time, so the next copy removes every copy
// whose process has exited.
func sessionCopy(cacheDir string, skills hint.Gate, keys ...string) (dir string, release func()) {
	release = func() {}
	if cacheDir == "" {
		return "", release
	}
	removeOrphanedCopies()
	parent := dryRunCopies()
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", release
	}
	dir, err := os.MkdirTemp(parent, strconv.Itoa(os.Getpid())+"-")
	if err != nil {
		return "", release
	}
	copyAll := func() error {
		if err := copyWithModTime(hint.ServedNextPath(cacheDir), hint.ServedNextPath(dir)); err != nil {
			return err
		}
		for _, key := range keys {
			if err := hint.NewGate(cacheDir, key).Copy(dir, copyWithModTime); err != nil {
				return err
			}
		}
		return skills.Copy(dir, copyWithModTime)
	}
	if copyAll() != nil {
		_ = os.RemoveAll(dir)
		return "", release
	}
	return dir, func() { _ = os.RemoveAll(dir) }
}

// copyWithModTime copies src to dst, creating dst's directory, and gives dst src's
// modification time. A missing src copies nothing.
func copyWithModTime(src, dst string) error {
	info, err := os.Stat(src)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	body, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(dst, body, 0o644); err != nil {
		return err
	}
	return os.Chtimes(dst, info.ModTime(), info.ModTime())
}

// removeOrphanedCopies removes the session copies whose process has
// exited. A name that carries no pid is kept: its process may still read it.
func removeOrphanedCopies() {
	parent := dryRunCopies()
	copies, _ := os.ReadDir(parent)
	for _, c := range copies {
		owner, _, named := strings.Cut(c.Name(), "-")
		if n, err := strconv.Atoi(owner); named && err == nil && !pid.Alive(n) {
			_ = os.RemoveAll(filepath.Join(parent, c.Name()))
		}
	}
}

// withRegisteredBase is registerAgentBase for a check: the row is registered in the pinned
// snapshot only. Its base verdict stays unset, so a diverged base is not reported.
func withRegisteredBase(ctx context.Context, deps Dependencies, at location, agentJob string) context.Context {
	snap, ok := jobs.SnapshotFromContext(ctx)
	if !ok || snap.Err != nil {
		return ctx
	}
	i := slices.IndexFunc(snap.Rows, func(row jobtypes.Job) bool { return row.ID == agentJob })
	if i < 0 || !snap.Rows[i].State.Live() || (snap.Rows[i].Registered != 0 && !baseSuperseded(ctx, deps, at, snap.Rows[i])) {
		return ctx
	}
	if here, err := filepath.Abs(at.workspace); err != nil || jobs.WrongCheckout(snap.Rows[i], here) != nil {
		return ctx
	}
	base, err := jobs.NewStore(at.jobs()).CheckoutToken(ctx)
	if err != nil {
		return ctx
	}
	snap = snap.Clone()
	row := &snap.Rows[i]
	row.Registered, row.ReportedBase, row.BaseVerdict, row.CheckoutRoot = time.Now().Unix(), base, "", ""
	if abs, err := filepath.Abs(at.workspace); err == nil && at.workspace != "" {
		row.CheckoutRoot = abs
	}
	return jobs.WithSnapshot(ctx, snap)
}

// WithLocation pins the cache directory, workspace root and calling directory this hook
// call is graded against.
//
// The test seam, and the one the rules have always had: a guard unit test must never write
// its checkout's real activity trail. It is exported because the command that renders a
// verdict now lives in another package and its tests need the same pin.
func WithLocation(ctx context.Context, cacheDir, workspace, dir string) context.Context {
	return context.WithValue(ctx, locationKey{},
		location{cacheDir: cacheDir, workspace: workspace, dir: dir})
}

// appendHookActivity contributes a best-effort, normalized observation to the same durable
// trail used by MCP and server actions. It deliberately runs before rendering the guard response:
// the host may choose not to execute a denied command, and a pre-hook never learns the eventual
// exit status. An audit failure must therefore be invisible to both the verdict and the command.
//
// lease is the acting lease the verdict was graded under, marker included: the trail's own
// fallback reads only the environment, which a host's hook never inherits, so without it a
// marker-bound worker's observations would carry no lease and join nothing.
//
// preauth is the `next` template that had already served this command, and it is recorded
// because a clearance nobody counts is a clearance nobody can audit: uptake per template is
// the number that decides whether a breadcrumb is reworded or deleted.
//
// rule is how the workspace command or write rule judged, which alone knows whether its answer came
// from the approved side or the working tree.
func appendHookActivity(ctx context.Context, location location, input string, who hookAttribution, tool, lease, preauth, verdictRef, policyDigest string, judgment verdict.Judgment, rule workspaceRuleRecord, by judgeSource) {
	if input == "" || location.cacheDir == "" {
		return
	}
	sessions.StampHeartbeat(ctx, location.workspace, sessions.Heartbeat{Session: who.Session, Lease: lease, Transcript: who.Transcript, At: time.Now()})
	cost := observeCall(ctx, location, input, who, tool, lease, judgment)
	phases := judgmentPhases(ctx).phases()
	var judged int64
	if len(phases) > 0 {
		judged = phases[len(phases)-1].ElapsedMs
	}
	command := recorder.AgentCommand{
		PolicyDigest: policyDigest,
		DecidedBy:    cmp.Or(rule.decidedBy, decidedBy(judgment)),
		RuleFailures: rule.failures,
		// A call typed at a terminal entered through the CLI, not a hook.
		EntryPoint:      recorder.EntryPointFromContext(ctx),
		Workspace:       location.workspace,
		Host:            who.Host,
		Session:         who.Session,
		Agent:           who.Agent,
		Transcript:      who.Transcript,
		Event:           who.Event,
		Tool:            tool,
		Lease:           lease,
		LeaseFrom:       jobtypes.LeaseSource(judgment.LeaseFrom),
		PreauthorizedBy: preauth,
		Decision:        judgment.Decision,
		Reason:          judgment.Reason,
		Context:         judgment.Context,
		Rule:            judgment.Rule,
		VerdictRef:      verdictRef,
		Binary:          by.binary,
		BinaryVersion:   by.version,
		Cwd:             by.cwd,
		Phases:          phases,
		GuardMs:         judged,
		AgentFacts:      cost,
	}
	if tool == hookToolCommand {
		command.Command = input
	} else {
		command.Path = input
	}
	recorder.AppendAgentCommand(ctx, location.cacheDir, command)
}

// appendToolTime records how long a host says tool ran, and its digests.
// Best-effort and verdictless, like appendHookActivity.
// A digest the host did not give is named in Unobserved, not left empty.
func appendToolTime(ctx context.Context, location location, who hookAttribution, tool string, req Request) {
	if location.cacheDir == "" {
		return
	}
	lease, _ := resolveActingLease(who, location, "")
	thread, from := callerThread(who, lease)
	facts := types.AgentFacts{
		Thread: thread, ThreadFrom: from,
		CallDigest: req.CallDigest, ResultDigest: req.ResultDigest,
	}
	if req.CallDigest == "" {
		facts.Unobserved = append(facts.Unobserved, "call")
	}
	if req.ResultDigest == "" {
		facts.Unobserved = append(facts.Unobserved, "result")
	}
	recorder.AppendAgentCommand(ctx, location.cacheDir, recorder.AgentCommand{
		AgentFacts: facts,
		EntryPoint: recorder.EntryPointFromContext(ctx),
		Workspace:  location.workspace,
		Host:       who.Host,
		Session:    who.Session,
		Agent:      who.Agent,
		Transcript: who.Transcript,
		Event:      who.Event,
		Tool:       tool,
		ToolMs:     req.ToolMs,
	})
}

// spawnVerdictRecord is what the trail keeps about how a spawn or continuation was judged.
type spawnVerdictRecord struct {
	// verdictRef is the grd blob the spawn's deny or advisory cites, empty when none was stored.
	verdictRef   string
	policyDigest string
	decidedBy    string
	// target is the agent a continuation addresses, resolved to its id when magus knows it.
	target string
	// ruleFailures are the workspace spawn rules that judged nothing, and why.
	ruleFailures []recorder.RuleFailure
}

// appendHookSpawn records a spawn or a continuation into the same trail, so a person
// auditing the activity log later can see WHAT CONTEXT an orchestrator handed a subagent,
// not merely that it spawned one. Like appendHookActivity it is best-effort and cannot fail
// the tool call.
func appendHookSpawn(ctx context.Context, deps Dependencies, req hookRequest, who hookAttribution, rec spawnVerdictRecord) {
	if req.Value == "" {
		return
	}
	location := hookLocation(ctx, deps)
	if location.cacheDir == "" {
		return
	}
	facts := hint.NewGate(location.cacheDir, who.factsKey())
	lease, _ := resolveActingLease(who, location, "")
	thread, from := callerThread(who, lease)
	cost := types.AgentFacts{Thread: thread, ThreadFrom: from, Billing: loadAccount(location.workspace).billing}
	setContext(&cost, callerContext(location, who, thread, facts))
	recordAgentCalls(ctx, cost, nil)
	spawn := recorder.AgentSpawn{
		VerdictRef:    rec.verdictRef,
		PolicyDigest:  rec.policyDigest,
		DecidedBy:     rec.decidedBy,
		Continue:      req.IsContinue,
		Target:        rec.target,
		RuleFailures:  rec.ruleFailures,
		Workspace:     location.workspace,
		EntryPoint:    recorder.EntryPointFromContext(ctx),
		Host:          who.Host,
		Session:       who.Session,
		Agent:         who.Agent,
		Event:         who.Event,
		Tool:          req.Tool,
		Child:         req.Child,
		Context:       req.Value,
		DeclaredModel: req.DeclaredModel,
		Binary:        deps.Binary,
		BinaryVersion: deps.BinaryVersion,
		Cwd:           req.Cwd,
		Phases:        judgmentPhases(ctx).phases(),
		AgentFacts:    cost,
	}
	recorder.AppendAgentSpawn(ctx, location.cacheDir, spawn)
}

// hookLocation resolves the local workspace cache because a hook runs as a short-lived
// client process, outside the server's memory. Tests can pin a temporary base through context so
// a guard unit test never writes its checkout's real activity trail; withHookContext pins the
// checkout a host's envelope named the same way.
func hookLocation(ctx context.Context, deps Dependencies) location {
	if at, ok := ctx.Value(locationKey{}).(location); ok {
		if at.models == nil {
			at.models = deps.ModelRows
		}
		if at.policies == nil {
			at.policies = lazyPolicies(ctx, deps, at.workspace)
		}
		if at.rows == nil {
			at.rows = deps.JobReader
		}
		if at.reviewed == nil {
			at.reviewed = func(file string) bool { return reviewedScript(ctx, file) }
		}
		return at
	}
	at := locateHook(deps, "")
	at.rows = deps.JobReader
	at.reviewed = func(file string) bool { return reviewedScript(ctx, file) }
	return at
}

// locateHook resolves the workspace holding dir, or the process cwd for "".
// The process cwd's workspace is the one the caller's config was loaded for, so its
// resolved config applies; another checkout reads its own magus.yaml, because a cache dir
// configured in the orchestrator's tree says nothing about where a worker's cache lives.
func locateHook(deps Dependencies, dir string) location {
	if dir == "" && deps.Workspace != "" {
		cacheDir, err := deps.cacheDir("")
		if err != nil {
			return location{}
		}
		return location{cacheDir: cacheDir, workspace: deps.Workspace, dir: deps.Workspace, models: deps.ModelRows,
			policies: lazyPolicies(context.Background(), deps, deps.Workspace)}
	}
	root, err := workspace.FindRoot(dir)
	if err != nil {
		return location{}
	}
	ask := root
	if dir == "" {
		ask = ""
	}
	cacheDir, err := deps.cacheDir(ask)
	if err != nil {
		return location{}
	}
	if dir == "" {
		// The process cwd, which for "" is what root was found from. Read rather than
		// assumed to be the root: a session opened in a subdirectory is exactly the
		// case focus exists for, and collapsing it to the root would hide it.
		if wd, wderr := os.Getwd(); wderr == nil {
			dir = wd
		}
	}
	return location{cacheDir: cacheDir, workspace: root, dir: dir, models: deps.ModelRows,
		policies: lazyPolicies(context.Background(), deps, root)}
}

// LineWorkspace is the root of the workspace every call on a bash line runs in, the line
// starting in cwd: a `cd` moves later calls, and so do a magus call's -C and --root. It is
// "" when cwd is relative, the line does not parse or runs no call, a call's directory
// cannot be read off the line, or two calls land in different workspaces.
func LineWorkspace(command, cwd string) string {
	if !filepath.IsAbs(cwd) {
		return ""
	}
	calls, ok := locateCalls(command, DialectBash, cwd, func(hint.Invocation) bool { return true }, false)
	if !ok || len(calls) == 0 {
		return ""
	}
	var root string
	for _, c := range calls {
		dir, placed := c.at.dir, !c.unfollowed && c.at.known && filepath.IsAbs(c.at.dir)
		if isMagusInvocation(c.inv) {
			dir, placed = magusCallDir(c)
		} else if placed && c.inv.Name == "git" {
			dir = gitWorkDir(dir, parseGit(c.inv.Args))
			placed = dir != ""
		}
		if !placed {
			return ""
		}
		found, err := workspace.FindRoot(dir)
		if err != nil || (root != "" && !samePath(found, root)) {
			return ""
		}
		root = found
	}
	return root
}

// withHookContext pins the trail location to the checkout holding cwd, the directory the host
// reported its tool call runs in. A host runs its hooks from wherever it likes, and the
// process cwd is then the orchestrator's tree rather than the worker's: the binding
// `magus job exec` records lives in the worker's checkout, so the envelope's cwd is the
// only thing that finds it. A location already pinned (a test's) wins, and a cwd magus
// cannot resolve to a workspace changes nothing. A relative cwd is ignored rather than
// resolved against the hook process, whose directory is the thing it must not stand for.
//
// A cwd in another repository moves the directory and no more: see [sessionLocation].
func withHookContext(ctx context.Context, deps Dependencies, cwd string) context.Context {
	if !filepath.IsAbs(cwd) {
		return ctx
	}
	if _, pinned := ctx.Value(locationKey{}).(location); pinned {
		return ctx
	}
	location := sessionLocation(deps, locateHook(deps, cwd))
	if location.cacheDir == "" {
		return ctx
	}
	return context.WithValue(ctx, locationKey{}, location)
}

// remedies converts a deny's breadcrumbs to the judgment's remedies, which carry the same
// fields.
func remedies(next []types.NextStep) []verdict.NextStep {
	if next == nil {
		return nil
	}
	out := make([]verdict.NextStep, len(next))
	for i, n := range next {
		out[i] = verdict.NextStep(n)
	}
	return out
}

// breadcrumbs converts a judgment's remedies back to the breadcrumbs the hint package
// serves.
func breadcrumbs(next []verdict.NextStep) []types.NextStep {
	if next == nil {
		return nil
	}
	out := make([]types.NextStep, len(next))
	for i, n := range next {
		out[i] = types.NextStep(n)
	}
	return out
}
