// Package sandbox confines spell code and the processes magus starts to a
// workspace-bounded filesystem and a scrubbed environment.
//
// Two layers enforce one Policy. Magus's own checks run at the fs, archive, crypto,
// http and exec bindings on every platform, and see only what goes through a
// binding. The kernel layer confines each child magus starts: Command hands the rules
// to libs/safetyscissors/sandbox, which re-executes magus as a launcher that applies a
// landlock ruleset to itself and then execs the child, so the child and everything it
// starts are held to the policy. This package adds what that module leaves to its
// caller: the env allowlist, the private temp dir, spell and target scoping, the
// control-file refusal and the record of each denial. Magus itself
// is never confined, so in-process Buzz rests on the binding checks alone. A nil
// Policy means the sandbox is off and every check passes.
package sandbox

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/sandbox/env"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	scissors "github.com/egladman/magus/libs/safetyscissors/sandbox"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/spells"
	"github.com/egladman/magus/types"
)

// Policy is the runtime sandbox policy attached to a context and consulted by spell bindings.
// Immutable after construction; safe for concurrent reads. A nil Policy disables all checks,
// so a caller whose sandbox mode is not off must attach a built one or refuse to run.
type Policy struct {
	FS  filesystem.Ruleset // allowlist for CheckRead/CheckWrite/CheckExec
	Env env.Allowlist      // allowlist of inheritable env-var names
	// BaseEnv is every child's environment: the host's, scrubbed to Env, with TMPDIR
	// pointed at TempDir. Frozen at build time so one run cannot change the next's.
	// Non-nil on a built policy; a child of a policy never inherits the host's.
	BaseEnv    []string
	EnvDropped []string // names withheld from BaseEnv by the allowlist, recorded for the env-dropped metric
	// TempDir is the private temp directory children get as TMPDIR, in place of the
	// shared one, which holds other programs' sockets.
	TempDir string
	// Mode decides a child the kernel cannot confine: best-effort runs it under the
	// binding checks and the env allowlist, required refuses it (MGS2012).
	Mode types.SandboxMode
	// Workspace and GitDirs locate the control files CheckWrite refuses (see
	// controlFile). Resolved like rule paths; empty locates none.
	Workspace string
	GitDirs   []string
	// Lease is the job lease whose declared boundary narrowed FS, empty on a policy
	// derived from config alone. Read only to name the boundary on a denial.
	Lease string
	// LeaseFrom is which source answered Lease, recorded beside it on a denial.
	LeaseFrom job.LeaseSource

	// writtenAt maps a rule's path to the path it was declared at, where following
	// links moved it. Read by WritesOutside.
	writtenAt map[string]string

	// opts is what BuildPolicy built the workspace policy from, every spell's
	// declaration included and no target's, kept so Scoped can build the policy a step
	// gets. nil on a policy assembled by hand, which Scoped returns unchanged.
	opts *PolicyOptions
	// lease is the boundary NarrowToLease applied, reapplied to each Scoped policy.
	lease *scissors.Boundary
	// confined is FS as the module policy Command starts children under, built where
	// the policy is (see withConfinement); confinedErr is why it could not be. Both
	// zero on a policy assembled by hand.
	confined    *scissors.Policy
	confinedErr error
	// probe answers the kernel's landlock ABI in place of the kernel; nil asks it.
	probe func() (int, error)
	// scoped memoizes Scoped by its arguments.
	scoped *scopedPolicies
	// Environment notices share a reporting set across scoped policies and value copies,
	// so changing a step's spell set does not repeat MGS2003 or MGS2013.
	withheld *withheldReads
	// nested is every target's layer as one declaration.
	// Only ForNestedMagus grants it; nil grants nothing.
	nested *spells.Sandbox
}

// WithNestedTargets returns a copy of p whose ForNestedMagus also grants
// targets, keyed project:target. p's own grants are unchanged.
// Landlock domains stack: a nested magus grants its targets
// only what its own domain holds.
func (p *Policy) WithNestedTargets(targets map[string]spells.Sandbox) *Policy {
	if p == nil || len(targets) == 0 {
		return p
	}
	merged := &spells.Sandbox{}
	for _, key := range slices.Sorted(maps.Keys(targets)) {
		merged.Allow = append(merged.Allow, targets[key].Allow...)
		merged.Env.Passthrough = append(merged.Env.Passthrough, targets[key].Env.Passthrough...)
	}
	q := *p
	q.nested = merged
	return &q
}

// ForNestedMagus is the policy for a nested magus process: every spell,
// with each target layer WithNestedTargets gave merged on top.
// The nested magus confines each step it runs to that step's grants.
// p is returned as it is when it carries no targets.
func (p *Policy) ForNestedMagus() *Policy {
	if p == nil || p.nested == nil {
		return p
	}
	return p.derive(nil, p.nested, false)
}

// Scoped returns the policy for one step: the core and the workspace layer as they are,
// the spell layer cut to the named spells, and target's declaration merged on top.
// names nil keeps every spell. A provider spell's declaration is left out whatever names
// says; ForProvider alone grants it. Unknown names contribute nothing, and a nil policy,
// or one BuildPolicy did not build, is returned as it is.
func (p *Policy) Scoped(names []string, target *spells.Sandbox) *Policy {
	return p.derive(names, target, false)
}

// derive is Scoped, with provider spells' declarations kept only when withProviders is
// set, which ForProvider alone asks for.
func (p *Policy) derive(names []string, target *spells.Sandbox, withProviders bool) *Policy {
	if p == nil || p.opts == nil {
		return p
	}
	if names == nil {
		names = slices.Collect(maps.Keys(p.opts.Spells))
	}
	names = slices.Clone(names)
	slices.Sort(names)
	names = slices.Compact(names)
	// A target's declaration is keyed by identity: each one is decoded once, at load.
	key := fmt.Sprintf("%s\x00%p\x00%t", strings.Join(names, "\x00"), target, withProviders)
	p.scoped.mu.Lock()
	defer p.scoped.mu.Unlock()
	if q, ok := p.scoped.policies[key]; ok {
		return q
	}
	o := *p.opts
	o.Spells = make(map[string]spells.Sandbox, len(names))
	for _, n := range names {
		if sb, ok := p.opts.Spells[n]; ok {
			o.Spells[n] = sb
		}
	}
	o.Target = target
	if withProviders {
		o.Providers = nil
	}
	q := BuildPolicy(o)
	if p.lease != nil {
		q = narrow(q, *p.lease)
	}
	q.opts, q.scoped, q.withheld, q.nested = p.opts, p.scoped, p.withheld, p.nested
	p.scoped.policies[key] = q
	return q
}

// WithReadOnlyObjects returns p with the object store of its checkout's repository
// readable and not writable, so no object a child writes there is later read as one a
// fetch brought. The checkout's own git directory, where its index lives, stays writable.
// A write grant on a directory holding the store is an error, since no rule beneath it
// can take the write back. A policy with no git directory is returned as it is. The
// result is never Scoped, which would build the store's write grant again.
func (p *Policy) WithReadOnlyObjects() (*Policy, error) {
	if p == nil || p.opts == nil || p.opts.GitCommonDir == "" {
		return p, nil
	}
	objects := filesystem.ResolveRulePath(filepath.Join(p.opts.GitCommonDir, "objects"))
	rules := slices.Clone(p.FS.Rules)
	for i, r := range rules {
		switch {
		case !r.Write:
		case filesystem.Under(r.Path, objects):
			rules[i].Write = false
		case filesystem.Under(objects, r.Path):
			return nil, fmt.Errorf("sandbox: %s is granted write, and it holds the git object store %s", r.Path, objects)
		}
	}
	q := *p
	q.FS = filesystem.Ruleset{Rules: rules}
	q.opts, q.scoped = nil, nil
	return q.withConfinement(), nil
}

// ForAuthoringChild requires kernel confinement for a standalone interpreter's child.
// Only the private temp directory can retain a write grant.
func (p *Policy) ForAuthoringChild() *Policy {
	q := *p
	q.Mode = types.SandboxModeRequired
	q.opts, q.scoped, q.nested = nil, nil, nil
	q.FS.Rules = nil
	for _, r := range p.FS.Rules {
		if !filesystem.Under(r.Path, p.TempDir) || filesystem.Under(p.TempDir, p.Workspace) || filesystem.Under(p.Workspace, r.Path) {
			r.Write, r.Create = false, false
		}
		if r.Read || r.Write || r.Exec {
			q.FS.Rules = append(q.FS.Rules, r)
		}
	}
	return q.withConfinement()
}

// scopedPolicies memoizes the policies Scoped builds from one workspace policy.
type scopedPolicies struct {
	mu       sync.Mutex
	policies map[string]*Policy
}

// stepScope is what runTarget records for the step it runs: the spells its project
// binds and the target's own declaration.
type stepScope struct {
	spells []string
	target *spells.Sandbox
}

type stepScopeKey struct{}

// WithStep confines ctx to one step: its policy gains target's declaration, and a
// child of a spell op started under it (see ScopeToSpell) gets only the grants of
// projectSpells, not of every spell the workspace loaded.
//
// The step's own processes, a magusfile body's proc\exec and a nested magus among
// them, keep every spell's grants. A body shells out to toolchains its project binds
// no spell for, and landlock domains stack, so a nested magus denied a grant could not
// pass it to any target it runs.
func WithStep(ctx context.Context, projectSpells []string, target *spells.Sandbox) context.Context {
	ctx = context.WithValue(ctx, stepScopeKey{}, stepScope{spells: projectSpells, target: target})
	// Rebuilt even without a target: a step reached from inside another carries that
	// step's policy, and its target's grants are not this one's.
	return WithPolicy(ctx, PolicyFromContext(ctx).Scoped(nil, target))
}

// ForProvider returns ctx for an op of the provider spell name, one magus invokes for
// itself while serving a step, such as a remote cache lookup: the workspace policy with
// name's own declaration and no other spell's, and no step recorded, so neither the target
// being served nor its declaration shapes the provider or its children. With no policy,
// ctx is returned as it is; a policy Scoped cannot rebuild leaves the provider under it.
func ForProvider(ctx context.Context, name string) context.Context {
	p := PolicyFromContext(ctx)
	if p == nil {
		return ctx
	}
	ctx = context.WithValue(ctx, stepScopeKey{}, nil)
	return WithPolicy(ctx, p.derive([]string{name}, nil, true))
}

// ScopeToSpell narrows ctx's policy for a child of an op spell declares: the spells
// WithStep recorded plus spell itself, and the step's target declaration. Without a
// recorded step (a `magus buzz` script, a run-level probe) or a policy, ctx is returned
// unchanged, so the child keeps every spell's grants.
func ScopeToSpell(ctx context.Context, spell string) context.Context {
	p := PolicyFromContext(ctx)
	step, ok := ctx.Value(stepScopeKey{}).(stepScope)
	if p == nil || !ok {
		return ctx
	}
	names := slices.Clone(step.spells)
	if names == nil {
		names = []string{}
	}
	if spell != "" {
		names = append(names, spell)
	}
	return WithPolicy(ctx, p.Scoped(names, step.target))
}

// CheckRead reports whether the policy permits a read of path, recording the decision
// to the metrics recorder on ctx and a denial to the run's trail. A nil Policy permits
// everything and records nothing.
func (p *Policy) CheckRead(ctx context.Context, path string) error {
	return p.check(ctx, filesystem.Read, path)
}

// CheckWrite is CheckRead for a write to path. A write to a control file (see
// controlFile) is refused even inside a write grant.
func (p *Policy) CheckWrite(ctx context.Context, path string) error {
	return p.check(ctx, filesystem.Write, path)
}

// CheckExec is CheckRead for executing the binary at path. It does not search $PATH;
// resolve the name with exec.LookPath first.
func (p *Policy) CheckExec(ctx context.Context, path string) error {
	return p.check(ctx, filesystem.Exec, path)
}

// check runs FS.Check, the check a module policy runs, rather than the module
// policy's own: a policy assembled by hand may hold a rule no bind mode spells.
func (p *Policy) check(ctx context.Context, access filesystem.Access, path string) error {
	if p == nil {
		return nil
	}
	var err error
	if denied := p.FS.Check(path, access); denied != nil {
		err = &scissors.DeniedError{Access: access, Path: path, Lease: p.Lease, LeaseFrom: p.LeaseFrom, Err: denied}
	}
	if err == nil && access == filesystem.Write {
		if abs := filesystem.ResolveRulePath(path); p.controlFile(abs) {
			err = fmt.Errorf("%w: write of %s: another tool runs code from it later, outside the sandbox", filesystem.ErrDenied, abs)
		}
	}
	recordCheck(ctx, access, err)
	recordDenial(ctx, p, access, path, err)
	return err
}

// controlNames are the files and directories, at any depth of the workspace, that
// another tool reads and runs code from after the run ends: version-manager pins and
// hooks, direnv, git hook managers, and agent and editor settings. A write to one is
// a way to run code outside the sandbox later, so the binding checks refuse it under
// every mode but off. The kernel layer cannot: landlock has no deny rule inside a
// grant, so a child can still write them.
//
// ./magus is deliberately absent: go-build writes it, and a person runs it next.
var controlNames = map[string]bool{
	"magus.yaml":              true,
	"mise.toml":               true,
	".mise.toml":              true,
	"mise.local.toml":         true,
	".mise.local.toml":        true,
	".mise":                   true,
	".tool-versions":          true,
	".envrc":                  true,
	".claude":                 true,
	".cursor":                 true,
	".mcp.json":               true,
	".pre-commit-config.yaml": true,
	".husky":                  true,
	"lefthook.yml":            true,
	"lefthook.yaml":           true,
	".lefthook.yml":           true,
	".lefthook.yaml":          true,
}

// gitControlNames are the entries of a git directory git runs or obeys: hooks, config
// (core.hooksPath, core.fsmonitor, aliases) and info (attributes, exclude).
var gitControlNames = map[string]bool{"hooks": true, "config": true, "config.worktree": true, "info": true}

// controlFile reports whether abs, a resolved path, is or lies inside a control file
// of the workspace or of one of its git directories. A linked worktree's .git is a
// file naming its git directory, so it is a control file too.
//
// Case is folded on every platform. On macOS .GIT/hooks is .git/hooks.
// Refusing .GIT on a case-sensitive filesystem costs nothing.
func (p *Policy) controlFile(abs string) bool {
	abs = strings.ToLower(abs)
	for _, dir := range p.GitDirs {
		if rel, ok := relUnder(abs, strings.ToLower(dir)); ok {
			first, _, _ := strings.Cut(rel, string(filepath.Separator))
			if rel == "" || gitControlNames[first] {
				return true
			}
		}
	}
	rel, ok := relUnder(abs, strings.ToLower(p.Workspace))
	if !ok || rel == "" {
		return false
	}
	parts := strings.Split(rel, string(filepath.Separator))
	for i, c := range parts {
		next := ""
		if i+1 < len(parts) {
			next = parts[i+1]
		}
		switch {
		case controlNames[c]:
			return true
		case c == ".vscode" && next == "tasks.json":
			return true
		case c == ".git" && (next == "" || gitControlNames[next]):
			return true
		}
	}
	return false
}

// ContainsPath resolves existing ancestors before checking a destination that may be new.
func ContainsPath(dir, path string) bool {
	return filesystem.Under(filesystem.ResolveRulePath(path), filesystem.ResolveRulePath(dir))
}

// relUnder is abs relative to root when abs is at or under it; root "" holds nothing.
func relUnder(abs, root string) (string, bool) {
	if !filesystem.Under(abs, root) {
		return "", false
	}
	return strings.TrimPrefix(abs[len(root):], string(filepath.Separator)), true
}

// recordDenial records a refused access in the activity log. One producer at
// the decision covers every Go-side denial; landlock tells Go nothing. Allows
// are dropped, since a read check fires once per glob match.
func recordDenial(ctx context.Context, p *Policy, access filesystem.Access, path string, err error) {
	if err == nil {
		return
	}
	base := recorder.BaseFromContext(ctx)
	if base == "" {
		return
	}
	recorder.AppendCall(ctx, base, journal.Call{
		Time: time.Now(),
		Kind: journal.CallKindSandboxDenial,
		// Set only on a lease-narrowed policy, so a reader can tell a boundary a lease
		// declared for itself from the workspace default every run already has.
		Lease:     p.Lease,
		LeaseFrom: p.LeaseFrom,
		// Reads as a sentence where the console renders it: "Sandbox denied read of <path>."
		Name:    fmt.Sprintf("%s of %s", access.String(), path),
		Outcome: journal.OutcomeError,
		Error:   err.Error(),
	})
}

// OutsideWrite is a path a policy grants write on outside the directories it was held
// to (see Policy.WritesOutside).
type OutsideWrite struct {
	Path string // as the rule holds it, links followed
	// Linked is set when the grant was declared inside those directories and a symbolic
	// link there leads it out.
	Linked bool
}

// WritesOutside returns every path p grants write on that lies under none of dirs,
// leaving out the devices every policy grants and the checkout's own git directory (see
// PolicyOptions.GitDir), where its index lives. The repository's object store is not
// left out: every checkout of the repository shares it, so a caller holding its
// children to their own directories takes its write away first (WithReadOnlyObjects).
// dirs are resolved as rule paths are. A nil policy grants every write and reports none:
// the caller decides what off means.
func (p *Policy) WritesOutside(dirs ...string) []OutsideWrite {
	if p == nil {
		return nil
	}
	var resolved, written []string
	for _, d := range dirs {
		if d != "" {
			resolved = append(resolved, filesystem.ResolveRulePath(d))
			written = append(written, filepath.Clean(d))
		}
	}
	under := func(path string, dirs []string) bool {
		return slices.ContainsFunc(dirs, func(d string) bool { return filesystem.Under(path, d) })
	}
	exempt := map[string]bool{}
	for _, r := range systemRules {
		if r.Write {
			exempt[filesystem.ResolveRulePath(r.Path)] = true
		}
	}
	// GitDirs, not opts: WithReadOnlyObjects keeps the one and drops the other.
	if len(p.GitDirs) > 0 {
		exempt[p.GitDirs[0]] = true
	}
	var out []OutsideWrite
	for _, r := range p.FS.Rules {
		if !r.Write || exempt[r.Path] || under(r.Path, resolved) {
			continue
		}
		at, moved := p.writtenAt[r.Path]
		at = filepath.Clean(at)
		out = append(out, OutsideWrite{Path: r.Path, Linked: moved && (under(at, written) || under(at, resolved))})
	}
	return out
}

// TempBase is the directory a run under p makes its temp files in: p's private temp
// dir, or "" (os.TempDir) for a nil p. The shared temp dir is granted to nothing under
// a policy, so a file made there is one the run's own children cannot touch.
func (p *Policy) TempBase() string {
	if p == nil {
		return ""
	}
	return p.TempDir
}

// AllowsEnv reports whether the policy lets a child inherit the variable name. A nil
// Policy permits everything.
func (p *Policy) AllowsEnv(name string) bool {
	if p == nil {
		return true
	}
	return p.Env.Allows(name)
}

type policyKey struct{}

// WithPolicy attaches p to ctx; pass nil to clear. Read with PolicyFromContext.
func WithPolicy(ctx context.Context, p *Policy) context.Context {
	return context.WithValue(ctx, policyKey{}, p)
}

// PolicyFromContext returns the Policy attached by WithPolicy, or nil when absent (sandbox off).
func PolicyFromContext(ctx context.Context) *Policy {
	if ctx == nil {
		return nil
	}
	p, _ := ctx.Value(policyKey{}).(*Policy)
	return p
}
