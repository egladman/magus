package magus

import (
	"context"
	"fmt"
	"io"
	"slices"

	"github.com/egladman/magus/broker"
	"github.com/egladman/magus/internal/agent/model"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/guard"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/guard/steps"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/safetyscissors/step"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/secrets"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/types"
)

// Option configures Open or Inspect.
type Option = workspace.Option

// options is what Open and Inspect are given: the Load the loader reads,
// beside what only this package reads.
type options struct {
	workspace.Load
	spawnRule   SpawnRule
	stepSpecs   []step.Spec
	stepRules   []StepRule
	secretsOpts []secrets.Option
	// docsCommands is WithDocsCommands's tree.
	docsCommands knowledge.CommandTree
}

// sdkOption sets what only this package reads. On a bare Load it records
// the misuse in Load.Misuse, which Open and Inspect return, since an Option
// returns no error.
func sdkOption(name string, set func(*options)) Option {
	return func(o workspace.Options) {
		own, ok := o.(*options)
		if !ok {
			l := o.Loading()
			l.Misuse = append(l.Misuse, fmt.Errorf("magus.%s sets what only magus.Open and magus.Inspect read, and was applied to a %T, which reads none of it", name, o))
			return
		}
		set(own)
	}
}

func collectOptions(opts []Option) *options {
	o := &options{}
	for _, opt := range opts {
		opt(o)
	}
	return o
}

// WithConfigFile causes the constructor to load magus.yaml from path instead of <root>/magus.yaml.
func WithConfigFile(path string) Option {
	return func(o workspace.Options) { o.Loading().ConfigPath = path }
}

// WithMetricsCollection builds an always-on in-process metrics collector for this workspace
// (OTel instruments record even with telemetry export off), so the server can derive the
// /dashboard's metrics via [Magus.MetricsCollector]. The CLI leaves it off.
func WithMetricsCollection() Option {
	return workspace.WithMetricsCollection()
}

// WithEnv hands the workspace env, KEY=VALUE pairs as os.Environ returns them, as the
// environment it reads: the MAGUS_* overrides of its configuration, the remote cache
// signing key and the cache tool-version mode come from it. Without it the workspace reads
// no environment, and magus.yaml alone configures it. The processes a run starts inherit
// this process's environment either way.
func WithEnv(env []string) Option {
	env = slices.Clone(env)
	return func(o workspace.Options) { o.Loading().Env = env }
}

// WithDocsCommands hands the knowledge build the CLI that a docs page's
// `magus <cmd>` is judged against. Without it the docs shard judges no command
// and records one finding that says so.
func WithDocsCommands(tree knowledge.CommandTree) Option {
	return sdkOption("WithDocsCommands", func(o *options) { o.docsCommands = tree })
}

// WithStderr sends the workspace's notices (lock decisions, a run's text report when no
// sink is given) and, under -o jsonl, its records to w. Without it they are discarded.
func WithStderr(w io.Writer) Option {
	return func(o workspace.Options) { o.Loading().Stderr = w }
}

// WithCommandLine is the command line the workspace records as this process's: in the
// owner record of a project lock it takes, and as its identity to the broker. Without it
// the records hold an empty command line.
func WithCommandLine(args []string) Option {
	args = slices.Clone(args)
	return func(o workspace.Options) { o.Loading().CommandLine = args }
}

// WithVCSDriver drives d as the workspace's VCS, in place of the built-in one its markers
// or magus.yaml would pick: a VCS magus does not ship, or a test double. Open fails on a
// nil d, and when magus.yaml's vcs.name names a different VCS than d does.
func WithVCSDriver(d types.VCSDriver) Option {
	return func(o workspace.Options) { l := o.Loading(); l.VCSDriver, l.VCSDriverGiven = d, true }
}

// WithCacheBackend stores the remote cache tier in b, in place of a backend a magusfile
// wires with magus.cache.remote: a store magus does not ship, or a test double. Open fails
// on a nil b, and when the magusfile also wires a backend, naming both. b is held to the
// same trust set as a wired backend (cache.remote.trusted_keys in magus.yaml).
func WithCacheBackend(b types.CacheBackend) Option {
	return func(o workspace.Options) { l := o.Loading(); l.CacheBackend, l.CacheBackendGiven = b, true }
}

// SpawnRule decides whether a job at model tier parent may spawn one at tier child: nil
// allows it, and an error refuses it, saying why. A tier is the zero value when none was
// assigned. [tier.Ceiling] is the reference rule.
type SpawnRule func(parent, child tier.Tier) error

// WithSpawnRule sets the rule the workspace holds every job spawn to. It is required:
// there is no default rule, so Open and Inspect fail without one or on a nil one, naming
// tier.Ceiling, the reference rule the CLI passes.
func WithSpawnRule(rule SpawnRule) Option {
	return sdkOption("WithSpawnRule", func(o *options) { o.spawnRule = rule })
}

// WithSecrets adds options to the resolver Open builds for the workspace's secrets, after
// the timeouts magus.yaml sets. A named secret provider resolves only through an opener
// given here (secrets.WithOpener); without one, a magusfile that selects a provider gets
// an error on its first read. Repeated calls accumulate.
func WithSecrets(opts ...secrets.Option) Option {
	return sdkOption("WithSecrets", func(o *options) { o.secretsOpts = append(o.secretsOpts, opts...) })
}

// SpawnCeiling is the workspace's approved spawn-above-parent-tier setting,
// which a fork above its parent's tier follows as the guard's spawn does.
func (w internals) SpawnCeiling(ctx context.Context) (builtin.Setting, error) {
	return guard.SpawnCeilingSetting(ctx, w.Root())
}

// WithVersion supplies the running build's version so Open and Inspect can check it
// against the workspace's magus.yaml required_version floor (MGS1021). cmd/magus
// passes its linker-stamped version; a library caller that omits it gets no floor
// check, since a caller with no version has no version to be too old.
func WithVersion(v string) Option {
	return workspace.WithVersion(v)
}

// WithBroker routes this workspace's host capacity claims and shared services through
// b instead of a client Open would make for itself. Share one client across Open calls,
// as with [WithLimiter], so a process holds one broker connection however many
// workspaces it opens. Open never starts a broker; b dials on first use.
//
// It supplies the connection and never the policy: that stays the workspace's `broker`
// setting unless [WithBrokerPolicy] overrides it. Open fails when the resolved policy is
// off, since b would never be used, and when b is nil.
func WithBroker(b *broker.Client) Option {
	return func(o workspace.Options) { l := o.Loading(); l.Broker, l.BrokerGiven = b, true }
}

// WithBrokerPolicy overrides the workspace's `broker` setting (magus.yaml, MAGUS_BROKER)
// for this Open. An invalid policy fails Open, and so does off beside [WithBroker].
func WithBrokerPolicy(p types.BrokerPolicy) Option {
	return func(o workspace.Options) { o.Loading().BrokerPolicy = p }
}

// WithoutWorkspaceProviders opens the workspace without its provider spells.
// Only magusfile projects are left, none magus\workspaceProvider adds.
// For a caller inspecting a tree that is not a working checkout: an exported revision
// has no installed toolchain for a provider to shell out to.
func WithoutWorkspaceProviders() Option {
	return workspace.WithoutWorkspaceProviders()
}

// WorkspaceRegistry holds project-option overrides and target policies for a single Open.
// Fill one with RegisterProject, then hand it to Open or Inspect with
// [WithWorkspaceRegistry]. Its methods are safe for concurrent use.
type WorkspaceRegistry struct{ r *workspace.WorkspaceRegistry }

// NewWorkspaceRegistry returns an empty WorkspaceRegistry.
func NewWorkspaceRegistry() *WorkspaceRegistry {
	return &WorkspaceRegistry{r: workspace.NewWorkspaceRegistry()}
}

// RegisterProject applies opts to the project at path when the workspace opens. A path
// the workspace does not discover fails the Open.
func (reg *WorkspaceRegistry) RegisterProject(path string, opts ...ProjectOption) {
	reg.r.RegisterProject(path, opts...)
}

// AddProvider wires the named workspace-provider spell.
// magus\workspaceProvider does the same from a magusfile.
// Open runs it to add the projects it reports.
func (reg *WorkspaceRegistry) AddProvider(spellName string) { reg.r.AddProvider(spellName) }

// WithWorkspaceRegistry injects a pre-built WorkspaceRegistry, replacing the default one.
func WithWorkspaceRegistry(reg *WorkspaceRegistry) Option {
	return func(o workspace.Options) { o.Loading().Registry = reg.r }
}

// WithWorkspaceRegistryContext installs reg in ctx so interpreters can retrieve it.
func WithWorkspaceRegistryContext(ctx context.Context, reg *WorkspaceRegistry) context.Context {
	return workspace.ContextWithRegistry(ctx, reg.r)
}

// WorkspaceRegistryFromContext returns the WorkspaceRegistry from ctx, or nil.
func WorkspaceRegistryFromContext(ctx context.Context) *WorkspaceRegistry {
	r := workspace.WorkspaceRegistryFromContext(ctx)
	if r == nil {
		return nil
	}
	return &WorkspaceRegistry{r: r}
}

// installWorkspaceRegistry puts what a magusfile declares into on ctx: the
// registry, and the model tiers and step rules m holds.
func (m *Magus) installWorkspaceRegistry(ctx context.Context) context.Context {
	ctx = model.WithTierState(workspace.ContextWithRegistry(ctx, m.wsReg), &m.modelTiers)
	return steps.WithGroup(ctx, &m.stepRules)
}

// ProjectOption mutates a Project at registration time. A non-nil error aborts Open.
type ProjectOption = workspace.ProjectOption

// BindingOption mutates a spell Binding at registration time.
type BindingOption = workspace.BindingOption

// TargetOption sets a per-target execution-policy field at registration time.
type TargetOption = workspace.TargetOption

// WithDependsOn adds upstream project paths as dependencies (repo-relative or project-relative).
func WithDependsOn(paths ...string) ProjectOption { return workspace.WithDependsOn(paths...) }

// WithOutputs declares the project-relative file globs this project produces.
func WithOutputs(paths ...string) ProjectOption { return workspace.WithOutputs(paths...) }

// WithWatchIgnore appends patterns to the project's watch ignore list; malformed patterns error at Open.
func WithWatchIgnore(patterns ...types.IgnorePattern) ProjectOption {
	return workspace.WithWatchIgnore(patterns...)
}

// IgnoreGlob constructs a doublestar-glob ignore pattern.
func IgnoreGlob(pattern string) types.IgnorePattern { return workspace.IgnoreGlob(pattern) }

// IgnoreRegex constructs a Go-regexp ignore pattern.
func IgnoreRegex(pattern string) types.IgnorePattern { return workspace.IgnoreRegex(pattern) }

// IgnoreLiteral constructs a literal ignore pattern matching any path segment at any depth.
func IgnoreLiteral(pattern string) types.IgnorePattern { return workspace.IgnoreLiteral(pattern) }

// Drift sets what happens when this target's declared output moves under a read-only run.
// The zero policy already gates a target that declares output, so this is for stating that
// out loud, downgrading to a warning, or switching it off with a reason.
func Drift(policy types.DriftPolicy, reason string) TargetOption {
	return workspace.Drift(policy, reason)
}

// Advisory keeps this target's failure from failing a composite that reaches it through
// ctx.needs; the composite reports the failure and carries on, and running the target by
// name still fails. reason states why a failure here does not mean the change is wrong.
func Advisory(reason string) TargetOption { return workspace.Advisory(reason) }

// NeedsApproval marks this target as one an agent may not run unapproved. An agent's run
// reaching it asks through the host's prompt, and a leased worker's is refused. reason
// states what running it costs.
func NeedsApproval(reason string) TargetOption { return workspace.NeedsApproval(reason) }

// IncludeOS and IncludeArch override cache.include.*.enabled for one target, for a
// target whose artifact varies along one axis but not the other.
func IncludeOS(v bool) TargetOption   { return workspace.IncludeOS(v) }
func IncludeArch(v bool) TargetOption { return workspace.IncludeArch(v) }

// RetryOnVolatile routes this target through volatility detection, so a failure magus
// predicts is volatile is rerun once. reason states why this target fails without the
// code being wrong. The opt-in binds to this target alone.
func RetryOnVolatile(reason string) TargetOption { return workspace.RetryOnVolatile(reason) }

// WithTarget attaches a behavioral policy to the named target; multiple calls are merged.
func WithTarget(name string, opts ...TargetOption) ProjectOption {
	return workspace.WithTarget(name, opts...)
}

// WithSpell registers a built-in spell by name; multiple calls fan out in parallel.
func WithSpell(name string, opts ...BindingOption) ProjectOption {
	return func(p *types.Project) error {
		if name == "" {
			return fmt.Errorf("magus: WithSpell on %q: %w", p.Path, types.ErrSpellNameRequired)
		}
		l, ok := project.DefaultSpellRegistry().Lookup(name)
		if !ok {
			return fmt.Errorf("magus: WithSpell(%q) on %q: %w", name, p.Path, types.ErrSpellNotRegistered)
		}
		return bindSpell(p, l, name, opts...)
	}
}

func bindSpell(p *types.Project, spell *spell.Spell, name string, opts ...BindingOption) error {
	b := &types.Binding{Name: name}
	for _, opt := range opts {
		if err := opt(b); err != nil {
			return err
		}
	}
	// Internal plumbing never claims the primary slot. The magusfile registration
	// binds first on every project (that is how a project is DISCOVERED), so it
	// won this race everywhere, and `magus ls` reported "spell: magusfile" on 9 of
	// this repo's 10 projects: a field that was true by construction and therefore
	// told a reader nothing, while hiding the toolchain they wanted (the root
	// project's real answer is `go`). A project with no toolchain spell now
	// correctly reports none; its targets come from its magusfile.
	sources, outputs, err := types.SpellGlobs(spell)
	if err != nil {
		return fmt.Errorf("magus: WithSpell(%q) on %q: %w", name, p.Path, err)
	}
	if p.Spell == "" && !spell.Internal() {
		p.Spell = name
	}
	p.Spells = append(p.Spells, name)
	p.Bindings = append(p.Bindings, b)
	p.Sources = append(p.Sources, sources...)
	p.Outputs = append(p.Outputs, outputs...)
	return nil
}
