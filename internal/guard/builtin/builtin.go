package builtin

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/types"
)

// decision is what a built-in rule does when it matches: say nothing, explain, or refuse.
// The zero value is unset, which Resolve refuses. Callers name it through Off, Advise and
// Deny and a [Setting].
type decision int

// The decisions, least to most refusing.
const (
	Off decision = iota + 1
	Advise
	Deny
)

var decisionNames = [...]string{Off: "off", Advise: "advise", Deny: "deny"}

// String is d's wire name, or "unset" for the zero value.
func (d decision) String() string {
	switch {
	case d == 0:
		return "unset"
	case d.valid():
		return decisionNames[d]
	}
	return fmt.Sprintf("Decision(%d)", int(d))
}

// MarshalText writes d's wire name, or empty text when unset. A value outside the
// constants is an error.
func (d decision) MarshalText() ([]byte, error) {
	switch {
	case d == 0:
		return []byte{}, nil
	case d.valid():
		return []byte(decisionNames[d]), nil
	}
	return nil, fmt.Errorf("guard decision %d is not off, advise or deny", int(d))
}

// UnmarshalText sets d from its wire name. Empty text is unset; any other name than
// off, advise or deny is an error.
func (d *decision) UnmarshalText(text []byte) error {
	if len(text) == 0 {
		*d = 0
		return nil
	}
	i := slices.Index(decisionNames[:], string(text))
	if i <= 0 {
		return fmt.Errorf("unknown decision %q, give off, advise or deny", text)
	}
	*d = decision(i)
	return nil
}

func (d decision) valid() bool { return d >= Off && d <= Deny }

// Setting is one rule's resolved configuration. Each parameter is a threshold the rule
// fires at, taken only by the rules params lists for it; 0 means unset, and the binary
// ships no number for it except the background rules' minutes (see Ceiling).
type Setting struct {
	Decision decision `json:"decision"`
	// Lines is the size of a whole read worth flagging.
	Lines int `json:"lines"`
	// Tokens is a context size in tokens.
	Tokens int `json:"tokens"`
	// Calls is a count of calls in a row.
	Calls int `json:"calls"`
	// Chars is the size of one tool result in characters.
	Chars int `json:"chars"`
	// CeilingMinutes is the bound background-unbounded's refusal offers; see Ceiling.
	CeilingMinutes int `json:"ceiling_minutes"`
	// AdviseMinutes and DenyMinutes are how long a background task may write nothing
	// before background-silent advises, then refuses; see SilentAdvise and SilentDeny.
	AdviseMinutes int `json:"advise_minutes"`
	DenyMinutes   int `json:"deny_minutes"`
	// Markers are text a rule notices a write adding, each matched literally. Resolve
	// fills the rule's own list when none is declared.
	Markers []string `json:"markers"`
	// Profile is the level whose row gave this setting, empty for one the workspace
	// declared or a compiled default. A rule whose figures depend on the level and the
	// account's billing reads it when no parameter is set.
	Profile types.GuardProfile `json:"profile"`
}

const (
	backgroundSilent       = "background-silent"
	backgroundUnbounded    = "background-unbounded"
	compatMarker           = "compat-marker"
	modelTierContextCap    = "model-tier-context-cap"
	modelTierScope         = "model-tier-scope"
	orchestratorGroundwork = "orchestrator-groundwork"
	readNavigation         = "read-navigation"
	rootContextBudget      = "root-context-budget"
	rootHeavyCommand       = "root-heavy-command"
	rootResultCap          = "root-result-cap"
	rootRepeat             = "root-repeat"
	spawnNamesModel        = "spawn-names-model"
	spawnAboveModelTier    = "spawn-above-model-tier"
	spawnAboveParentTier   = "spawn-above-parent-tier"
	stall                  = "stall"
)

// paramSpec is one numeric parameter: its name as magus\guard.builtins spells it, the
// lowest value that loads, and the Setting field that holds it. No parameter has a
// ceiling: only the workspace's model rows know the largest window, and they load later.
type paramSpec struct {
	name  string
	min   int
	field func(*Setting) *int
}

// paramSpecs are the numeric parameters, in the order validate reports them.
var paramSpecs = []paramSpec{
	{"lines", 1, func(s *Setting) *int { return &s.Lines }},
	{"tokens", 1, func(s *Setting) *int { return &s.Tokens }},
	{"calls", 2, func(s *Setting) *int { return &s.Calls }},
	{"chars", 1000, func(s *Setting) *int { return &s.Chars }},
	{"ceiling_minutes", 1, func(s *Setting) *int { return &s.CeilingMinutes }},
	{"advise_minutes", 1, func(s *Setting) *int { return &s.AdviseMinutes }},
	{"deny_minutes", 1, func(s *Setting) *int { return &s.DenyMinutes }},
}

// The background rules' figures when the workspace sets none. A command bounded at the
// ceiling ends before background-silent would speak of it, and the deny is twice the
// advice so the advice had a chance to be read and acted on.
const (
	defaultCeilingMinutes = 30
	defaultAdviseMinutes  = 30
	defaultDenyMinutes    = 60
)

// Ceiling is the bound background-unbounded's refusal offers: CeilingMinutes, or 30
// minutes when unset.
func (s Setting) Ceiling() time.Duration {
	return minutes(s.CeilingMinutes, defaultCeilingMinutes)
}

// SilentAdvise is how long a background task may write nothing before background-silent
// advises: AdviseMinutes, or 30 minutes when unset.
func (s Setting) SilentAdvise() time.Duration {
	return minutes(s.AdviseMinutes, defaultAdviseMinutes)
}

// SilentDeny is how long a background task may write nothing before background-silent
// refuses: DenyMinutes, or 60 minutes when unset.
func (s Setting) SilentDeny() time.Duration {
	return minutes(s.DenyMinutes, defaultDenyMinutes)
}

func minutes(set, fallback int) time.Duration {
	return time.Duration(cmp.Or(set, fallback)) * time.Minute
}

// SetParam sets the numeric parameter name to n, reporting false for a name that is no
// numeric parameter. Which rules take it, and its floor, are Resolve's to judge.
func (s *Setting) SetParam(name string, n int) bool {
	for _, p := range paramSpecs {
		if p.name == name {
			*p.field(s) = n
			return true
		}
	}
	return false
}

// params maps each rule that takes a parameter to the parameters it takes: a paramSpecs
// name, or markers.
var params = map[string][]string{
	backgroundSilent:    {"advise_minutes", "deny_minutes"},
	backgroundUnbounded: {"ceiling_minutes"},
	compatMarker:        {"markers"},
	readNavigation:      {"lines"},
	rootContextBudget:   {"tokens"},
	rootHeavyCommand:    {"calls"},
	rootResultCap:       {"chars"},
	rootRepeat:          {"calls"},
	stall:               {"calls"},
}

// notices names the rules that only ever state a fact, so a deny declared for one is a
// misdeclaration rather than a refusal nobody would see. The cost rules are here too:
// ADR 0009 sizes their advice by level, and orchestrator-groundwork does their refusing.
var notices = map[string]string{
	compatMarker:          "whether code stays for an old caller is the root's call, and refusing the write would not ask it",
	"echo-on-success":     "the command it rides on already ran, and the echo changes nothing",
	"focus":               "focus-read and lease-write refuse what crosses the boundary; this states where the boundary is",
	"graph-stale":         "it says why a graph-backed deny stood down; refusing the search instead would leave nothing to run",
	"hook-wiring":         "it speaks only to a person's own session, and the check it names runs after the edit",
	"instruction-write":   "only the author can tell whether a sentence restates a rule the tool already enforces",
	"lease-state":         "a diverged base or re-entered path is the row's state, which the write does not change",
	"lease-terminal":      "only the orchestrator reopens a finished row, so refusing its holder's calls would leave it no call to make",
	"leased-path":         "magus cannot tell the lease's own unnamed writer from a stranger, and lease-write refuses the stranger who names a lease",
	"new-file":            "a name that breaks a settled pattern may be the new pattern",
	"new-source-dir":      "a new directory is a boundary only its author can draw",
	"precedent-search":    "it fires with no symbol index too, where the refs it names answers nothing",
	"push-gate":           "it fires on a gated push too; push-unverified refuses the push no green gate covers",
	"read-symbol":         "the bounded read is the fallback read-navigation and read-paging name when the index is stale",
	"regen-source":        "the generate run it names comes after the edit it fires on",
	"release-requested":   "it tells a holder about another fork's request, which the holder's own call does not answer",
	"revert-classify":     "classifying first changes nothing it reads, so a refusal would refuse every revert",
	"scope-drift":         "a missing dependency edge may be the edge this change adds",
	"session-rule-absent": "the other repository's own rules judged the call, and a policy may mean to hold nothing outside its own",
	"shared-checkout":     "it reads neither the new worker's isolation nor a disjointness proof, so a refusal would outlast its remedy",
	"skill-source":        "it does not read whether the skill it names was loaded, so a refusal would outlast its remedy",
	"source-read":         "read-navigation refuses a whole read past its line limit; below it a whole read is the cheap answer",
	"spawn-unplaced":      "the caller may be no worker at all, and a spawn waits for its child up to two minutes",
	"split-run":           "both runs already ran by the time the second is judged",
	"stage-classify":      "stage-all refuses the unclassified stage; this states which files are generated",
	"timed-magus":         "the timed run is the same run, and its durations are already in the log",
	"unleased-write":      "magus cannot attribute the write, so there is nobody to name a remedy to",
	rootContextBudget:     "size only tunes advice; refusing a session's groundwork is orchestrator-groundwork's, by its role",
	rootHeavyCommand:      "it nudges a session that has handed out no work; refusing an orchestrator's groundwork is orchestrator-groundwork's",
	rootRepeat:            "a repeat is advice to a session that has handed out no work; an orchestrator's repeat is groundwork, which orchestrator-groundwork refuses",
	rootResultCap:         "it reads a result the call already returned",
	spawnAboveModelTier:   "work can outgrow the tier its row was forked at, and only the root can tell when it has",
	stall:                 "it routes a block to the root and refuses nothing itself",
}

// profiles maps each level to the settings it gives the rules it names. A level leaves
// every other rule at its default, and a rule magus\guard.builtins names overrides the
// level's setting for it. The figures each level fires at belong to the rules, which read
// them by the level ResolveProfile stamps on the setting.
var profiles = map[types.GuardProfile]map[string]Setting{
	types.GuardProfileOff: {},
	types.GuardProfileLight: {
		rootContextBudget: {Decision: Advise},
		rootResultCap:     {Decision: Advise},
		stall:             {Decision: Advise},
	},
	types.GuardProfileStandard: {
		rootContextBudget:   {Decision: Advise},
		rootHeavyCommand:    {Decision: Advise},
		rootResultCap:       {Decision: Advise},
		rootRepeat:          {Decision: Advise},
		spawnNamesModel:     {Decision: Advise},
		spawnAboveModelTier: {Decision: Advise},
		stall:               {Decision: Advise},
	},
	types.GuardProfileStrict: {
		rootContextBudget:   {Decision: Advise},
		rootHeavyCommand:    {Decision: Advise},
		rootResultCap:       {Decision: Advise},
		rootRepeat:          {Decision: Advise},
		spawnNamesModel:     {Decision: Deny},
		spawnAboveModelTier: {Decision: Advise},
		stall:               {Decision: Advise},
	},
}

// defaults must name exactly the rules internal/guard catalogs. Every rule that names a
// remedy the caller can take now denies, recoverable or not (ADR 0013): an agent routes
// around advice that only prints. A notice states a fact with no remedy and never
// refuses. A workspace that wants a rule softer sets it to advise or off by name.
var defaults = map[string]decision{
	// Recoverable: the served command answers what the refused one asked.
	"ambiguous-ci-word":         Deny,
	"architecture-before-skill": Deny,
	"buzz-before-skill":         Deny,
	"chained-run":               Deny,
	"exit-status-echo":          Deny,
	"filter-without-input":      Deny,
	"grep-reader":               Deny,
	"interpreter-rewrite":       Deny,
	"job-record-read":           Deny,
	"interpreter-script":        Deny,
	"magus-timeout":             Deny,
	"monitor-duplicate":         Deny,
	"monitor-pile":              Deny,
	"output-pipe":               Deny,
	"output-redirect":           Deny,
	"raw-tool":                  Deny,
	readNavigation:              Deny,
	"read-paging":               Deny,
	"reply-blocks":              Deny,
	"search-translation":        Deny,
	"sed-in-place":              Deny,
	"sibling-checkout":          Deny,
	"spawn-before-skill":        Deny,
	"spawn-command":             Deny,
	"spawn-plain-commands":      Deny,
	"spawn-waiter":              Deny,
	"stage-all":                 Deny,
	"step-input":                Deny,
	"stop-unfiled":              Deny,
	"symbol-search":             Deny,
	"throwaway-copy":            Deny,
	"unjudged-step":             Deny,
	"unknown-env":               Deny,
	"unknown-magus-argv":        Deny,
	"unread-command":            Deny,

	// Irreversible, or a boundary someone else drew.
	"agent-set-aside":            Deny,
	"agent-sign-off":             Deny,
	"hook-impersonation":         Deny,
	"background-left":            Deny,
	backgroundSilent:             Deny,
	backgroundUnbounded:          Deny,
	"backtick-substitution":      Deny,
	"busy-wait":                  Deny,
	"cache-clear":                Deny,
	"cache-dir-write":            Deny,
	"claimed-declaration":        Deny,
	"copy-write":                 Deny,
	"credential-verb":            Deny,
	"edit-ungraded":              Deny,
	"agent-authoring":            Deny,
	"focus-read":                 Deny,
	"heredoc-write":              Deny,
	"hook-wiring-write":          Deny,
	"hooks-off":                  Deny,
	"needs-approval":             Deny,
	"inline-alias":               Deny,
	"lease-checkout":             Deny,
	"lease-gate":                 Deny,
	"lease-harness":              Deny,
	"lease-paused":               Deny,
	"lease-rebind":               Deny,
	"lease-undeclared":           Deny,
	"lease-authority":            Deny,
	"lease-vcs":                  Deny,
	"lease-write":                Deny,
	"lease-claim":                Deny,
	"person-advisory":            Deny,
	"lease-row-unknown":          Deny,
	"grant-is-a-persons":         Deny,
	"consent-is-a-persons":       Deny,
	"workspace-unlisted":         Deny,
	"workspace-version-mismatch": Deny,
	"pull-request-checkout":      Deny,
	"change-unplaced":            Deny,
	"conflict-commit":            Deny,
	"conflict-rewrite":           Deny,
	"merge-side-checkout":        Deny,
	"notes-author":               Deny,
	"deviation-author":           Deny,
	"policy-unloaded":            Deny,
	"process-lookup":             Deny,
	"process-poll":               Deny,
	"process-signal":             Deny,
	"push-unverified":            Deny,
	"shared-stash":               Deny,
	"sleep-poll":                 Deny,
	"spawn-duplicate":            Deny,
	"spawn-unvalidated":          Deny,
	"spawn-unisolated-row":       Deny,
	"spawn-warm-worker":          Deny,
	"stale-binary":               Deny,
	"token-state":                Deny,
	"vcs-off-switch":             Deny,
	"whole-tree":                 Deny,
	"worker-background-run":      Deny,
	"worker-check-only":          Deny,
	"worktree-remove":            Deny,

	// Advisories whose text names a command: raised to deny, each refuses with that text.
	// lease-invalid and lease-terminal are these, not the lease-* denies above.
	"capture-filter":      Deny,
	"check-timeout":       Deny,
	"checkpoint-state":    Deny,
	"dependency-install":  Deny,
	"dependency-update":   Deny,
	"verify-repeat":       Deny,
	"generated-write":     Deny,
	"graph-pipe":          Deny,
	"installed-skill":     Deny,
	"lease-invalid":       Deny,
	modelTierContextCap:   Deny,
	"spawn-nested-waiter": Deny,

	// Notices: a fact with no remedy, said and never refused; see notices.
	compatMarker:        Advise,
	"echo-on-success":   Advise,
	"focus":             Advise,
	"graph-stale":       Advise,
	"hook-wiring":       Advise,
	"instruction-write": Advise,
	"lease-state":       Advise,
	"lease-terminal":    Advise,
	"leased-path":       Advise,
	"new-file":          Advise,
	"new-source-dir":    Advise,
	"precedent-search":  Advise,
	"push-gate":         Advise,
	"read-symbol":       Advise,
	"regen-source":      Advise,
	"release-requested": Advise,
	"revert-classify":   Advise,
	"scope-drift":       Advise,
	"shared-checkout":   Advise,
	"skill-source":      Advise,
	"source-read":       Advise,
	"spawn-unplaced":    Advise,
	"split-run":         Advise,
	"stage-classify":    Advise,
	// Advises while judging a spawned line as typed is new; a workspace may set deny.
	"buzz-spawn":     Advise,
	"timed-magus":    Advise,
	"unleased-write": Advise,

	// A session's role, not its size or level, decides whether its groundwork is refused,
	// so no level names this rule and the off level leaves it on. It judges only a session
	// magus recorded handing out work: proof refuses, an inference advises.
	orchestratorGroundwork: Deny,

	// A child may outrank its parent: the advice names both tiers and the cost.
	// Only a deny setting refuses it, here and at `magus job fork`.
	spawnAboveParentTier: Advise,

	// A fork's context is predicted, not reported, so its scope is advised; a deny
	// setting refuses a predicted overrun at `magus job fork`.
	modelTierScope: Advise,

	// The cost rules and the stall rule are off until a level turns them on, and the
	// level a workspace gets when it declares none is light.
	rootContextBudget:   Off,
	rootHeavyCommand:    Off,
	rootResultCap:       Off,
	rootRepeat:          Off,
	spawnNamesModel:     Off,
	spawnAboveModelTier: Off,
	stall:               Off,

	"guard-unfinished":         Advise,
	"workspace-command-failed": Advise,
	"session-rule-absent":      Advise,
	"workspace-spawn-failed":   Advise,
	"workspace-write-failed":   Advise,
}

// defaultMarkers are what a rule taking markers notices when the workspace names none: the
// labels code kept for older data or callers carries.
var defaultMarkers = map[string][]string{
	compatMarker: {"compat(until:", "Deprecated:"},
}

// fixed maps each rule a workspace may not set, with any value, to why. Most are notices
// that report on the workspace's own rules, so a setting would let a workspace silence the
// report or promote it to a refusal. Every name is also in defaults.
var fixed = map[string]string{
	"guard-unfinished":           "it is how a workspace learns that a guard check of its own judged nothing, so it can be neither silenced nor promoted",
	"workspace-command-failed":   "it is how a workspace learns that a command rule of its own judged nothing, so it can be neither silenced nor promoted",
	"workspace-spawn-failed":     "it is how a workspace learns that a spawn rule of its own judged nothing, so it can be neither silenced nor promoted",
	"workspace-write-failed":     "it is how a workspace learns that a write rule of its own judged nothing, so it can be neither silenced nor promoted",
	"grant-is-a-persons":         "a grant is a person's approval, so no workspace setting may let an agent issue one",
	"consent-is-a-persons":       "listing a workspace is a person's consent, so no workspace setting may let an agent give it",
	"workspace-unlisted":         "it asks for a person's consent, so no workspace setting may waive it",
	"workspace-version-mismatch": "a policy this magus may not run judged nothing, so no workspace setting may pass the call",
	"person-advisory":            "it shows a person's advisory to every session, so a workspace setting would let a checkout silence the person",
}

// removal is why a rule the guard no longer has under its name is gone, and the name it
// now has when it was renamed rather than dropped.
type removal struct {
	replacement string
	why         string
}

// removed maps each rule the guard no longer has under that name to its removal. A
// workspace that still names one gets that reason rather than a guess at the nearest live
// name.
//
// compat(until: no workspace's guard.builtins still names a removed rule): the entry
// exists only to name the removal in the load error.
var removed = map[string]removal{
	"continue-cold-worker": {
		why: "magus never refuses, holds or delays a message between sessions or workers (docs/design/refusals.md)",
	},
	"stdin-closed": {
		why: "the guard no longer rewrites a shell command to close its stdin, since the hosts that need it already do",
	},
	"spawn-principal-for-economy": {
		replacement: spawnAboveModelTier,
		why:         "it compares any two model tiers by rank, not only principal against economy",
	},
	"brief-command": {
		replacement: "spawn-command",
		why:         "it grades the spawn's prompt, and every spawn-time rule is spawn-* (ADR 0043)",
	},
	"brief-plain-commands": {
		replacement: "spawn-plain-commands",
		why:         "it grades the spawn's prompt, and every spawn-time rule is spawn-* (ADR 0043)",
	},
	"spawn-unbriefed": {
		replacement: "spawn-before-skill",
		why:         "it refuses a spawn before the skill loaded; the name says what it catches (ADR 0043)",
	},
	"buzz-unbriefed": {
		replacement: "buzz-before-skill",
		why:         "it refuses a Buzz write before the skill loaded; the name says what it catches (ADR 0043)",
	},
	"architecture-unbriefed": {
		replacement: "architecture-before-skill",
		why:         "it refuses an architecture act before the skill loaded; the name says what it catches (ADR 0043)",
	},
}

// Fixed reports whether name is a rule a workspace may not set.
func Fixed(name string) bool {
	_, ok := fixed[name]
	return ok
}

// Verdicts returns the verdicts rule name can give under any setting a workspace may
// declare, least refusing first: advise alone for a notice, the default alone for a rule a
// workspace may not set, advise and deny for any other.
func Verdicts(name string) []verdict.Decision {
	if _, notice := notices[name]; notice {
		return []verdict.Decision{verdict.Advise}
	}
	if Fixed(name) {
		return []verdict.Decision{verdict.Decision(defaults[name].String())}
	}
	return []verdict.Decision{verdict.Advise, verdict.Deny}
}

// Defaults returns every compiled rule's name mapped to the decision it takes when the
// workspace declares nothing for it. The map is the caller's to modify.
func Defaults() map[string]decision {
	return maps.Clone(defaults)
}

// Resolve returns a setting for every compiled rule: the declared one where the workspace
// declared it, the default otherwise. Every misdeclaration is reported at once, each as an
// MGS1045 error: a name no rule has (naming the nearest one), a rule that is fixed, a
// decision other than off, advise or deny, a parameter on a rule that takes no such
// parameter, or a parameter out of its range (see validate). declared takes no profile;
// expand one with ResolveProfile first.
func Resolve(declared map[string]Setting) (map[string]Setting, error) {
	out := make(map[string]Setting, len(defaults))
	for name, d := range defaults {
		out[name] = Setting{Decision: d, Markers: slices.Clone(defaultMarkers[name])}
	}
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		s := declared[name]
		if err := validate(name, s); err != nil {
			errs = append(errs, err)
			continue
		}
		if len(s.Markers) == 0 {
			s.Markers = slices.Clone(defaultMarkers[name])
		}
		out[name] = s
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return out, nil
}

func validate(name string, s Setting) error {
	if _, ok := defaults[name]; !ok {
		if r, gone := removed[name]; gone {
			if r.replacement != "" {
				return types.DiagnosticErrorf(types.GuardRuleMisdeclared,
					"built-in rule %q was renamed to %q; declare it under that name", name, r.replacement).WithWhy(r.why)
			}
			return types.DiagnosticErrorf(types.GuardRuleMisdeclared,
				"built-in rule %q was removed; delete it from the declaration", name).WithWhy(r.why)
		}
		if near := nearest(name); near != "" {
			return types.DiagnosticErrorf(types.GuardRuleMisdeclared,
				"unknown built-in rule %q; did you mean %q?", name, near)
		}
		return types.DiagnosticErrorf(types.GuardRuleMisdeclared,
			"unknown built-in rule %q; `magus describe rules` lists every name", name)
	}
	if why, ok := fixed[name]; ok {
		return types.DiagnosticErrorf(types.GuardRuleMisdeclared,
			"built-in rule %q cannot be set; remove it from the declaration", name).
			WithWhy(why)
	}
	if s.Decision == 0 {
		return types.DiagnosticErrorf(types.GuardRuleMisdeclared,
			"built-in rule %q names no decision; give off, advise or deny", name)
	}
	if !s.Decision.valid() {
		return types.DiagnosticErrorf(types.GuardRuleMisdeclared,
			"built-in rule %q: decision %s is not off, advise or deny", name, s.Decision)
	}
	if why, ok := notices[name]; ok && s.Decision == Deny {
		return types.DiagnosticErrorf(types.GuardRuleMisdeclared,
			"built-in rule %q is a notice and never refuses; give off or advise", name).WithWhy(why)
	}
	for _, p := range paramSpecs {
		value := *p.field(&s)
		if value == 0 {
			continue
		}
		if !slices.Contains(params[name], p.name) {
			return takesNo(name, p.name)
		}
		if value < p.min {
			return types.DiagnosticErrorf(types.GuardRuleMisdeclared,
				"built-in rule %q: %s is %d; give %d or more, or leave it out", name, p.name, value, p.min)
		}
	}
	if name == backgroundSilent && s.SilentDeny() <= s.SilentAdvise() {
		return types.DiagnosticErrorf(types.GuardRuleMisdeclared,
			"built-in rule %q: deny_minutes (%d) must be more than advise_minutes (%d)",
			name, int(s.SilentDeny().Minutes()), int(s.SilentAdvise().Minutes())).
			WithWhy("the advice is what gives a stuck task's owner the chance to stop it before calls are refused; unset, they are 60 and 30")
	}
	if len(s.Markers) > 0 && !slices.Contains(params[name], "markers") {
		return takesNo(name, "markers")
	}
	if slices.ContainsFunc(s.Markers, func(m string) bool { return strings.TrimSpace(m) == "" }) {
		return types.DiagnosticErrorf(types.GuardRuleMisdeclared,
			"built-in rule %q: a marker is blank; give the text to notice, or leave markers out", name)
	}
	return nil
}

// takesNo is the misdeclaration of param on a rule that does not take it, naming every
// rule that does.
func takesNo(name, param string) error {
	var takers []string
	for rule, ps := range params {
		if slices.Contains(ps, param) {
			takers = append(takers, rule)
		}
	}
	slices.Sort(takers)
	if len(takers) == 1 {
		return types.DiagnosticErrorf(types.GuardRuleMisdeclared,
			"built-in rule %q takes no %s parameter; only %s does", name, param, takers[0])
	}
	return types.DiagnosticErrorf(types.GuardRuleMisdeclared,
		"built-in rule %q takes no %s parameter; only %s do", name, param, strings.Join(takers, ", "))
}

// Stricter returns whichever of a and b refuses more, ranking off < advise < deny. At the
// same decision each parameter takes the lower threshold of the two, since a lower one
// fires sooner. An unset Lines beats any set one, since unset judges every whole read
// rather than only the long ones; any other unset parameter yields to a set one, since
// unset defers to the rule's own figure. Of two levels the higher-ranked one stands, since
// its figures are the lower.
func Stricter(a, b Setting) Setting {
	ra, rb := rank(a.Decision), rank(b.Decision)
	switch {
	case ra > rb:
		return a
	case rb > ra:
		return b
	}
	lower := func(x, y int) int {
		if x == 0 || (y != 0 && y < x) {
			return y
		}
		return x
	}
	out := a
	if a.Lines != 0 && (b.Lines == 0 || b.Lines < a.Lines) {
		out.Lines = b.Lines
	}
	out.Tokens = lower(a.Tokens, b.Tokens)
	out.Calls = lower(a.Calls, b.Calls)
	out.Chars = lower(a.Chars, b.Chars)
	out.CeilingMinutes = lower(a.CeilingMinutes, b.CeilingMinutes)
	out.AdviseMinutes = lower(a.AdviseMinutes, b.AdviseMinutes)
	out.DenyMinutes = lower(a.DenyMinutes, b.DenyMinutes)
	out.Markers = slices.Clone(a.Markers)
	for _, m := range b.Markers {
		if !slices.Contains(out.Markers, m) {
			out.Markers = append(out.Markers, m)
		}
	}
	if b.Profile != "" && (a.Profile == "" || b.Profile.Rank() > a.Profile.Rank()) {
		out.Profile = b.Profile
	}
	return out
}

// ResolveProfile expands profile p into the declaration Resolve takes: the settings p
// gives its rules, each stamped with p's level, with declared applied over them rule by
// rule. Unset p is light. An unknown p is an MGS1045 error. Neither map is modified.
func ResolveProfile(p types.GuardProfile, declared map[string]Setting) (map[string]Setting, error) {
	level := p.Effective()
	row, ok := profiles[level]
	if !ok {
		return nil, types.DiagnosticErrorf(types.GuardRuleMisdeclared,
			"unknown guard profile %q; give one of %s", string(p), strings.Join(p.Values(), ", "))
	}
	out := make(map[string]Setting, len(row)+len(declared))
	for name, s := range row {
		s.Profile = level
		out[name] = s
	}
	maps.Copy(out, declared)
	return out, nil
}

// rank orders decisions by how much they refuse; unset or unknown ranks below off.
func rank(d decision) int {
	if !d.valid() {
		return -1
	}
	return int(d - Off)
}

// nearest is the rule name within a typo's reach of typed, or "". The tolerance matches
// internal/hint.Nearest, which this leaf cannot import.
func nearest(typed string) string {
	limit := 2
	if utf8.RuneCountInString(typed) >= 8 {
		limit = 3
	}
	folded := strings.ToLower(typed)
	best, bestDist := "", limit+1
	for _, name := range slices.Sorted(maps.Keys(defaults)) {
		if d := distance(folded, name); d < bestDist {
			best, bestDist = name, d
		}
	}
	return best
}

// distance is the Levenshtein distance between a and b, counted in runes.
func distance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}
