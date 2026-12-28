package magus

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egladman/magus/broker"
	"github.com/egladman/magus/internal/agent/model"
	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/ci/forecast"
	"github.com/egladman/magus/internal/ci/volatility"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/config/gen/env"
	"github.com/egladman/magus/internal/graph/dependency"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/graph/knowledge/warm"
	"github.com/egladman/magus/internal/guard"
	"github.com/egladman/magus/internal/guard/steps"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/observability"
	"github.com/egladman/magus/internal/observability/otlp"
	"github.com/egladman/magus/internal/proc/spawn"
	"github.com/egladman/magus/internal/readlog"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/report"
	"github.com/egladman/magus/internal/risk"
	"github.com/egladman/magus/internal/spell"
	remotespell "github.com/egladman/magus/internal/spell/remote"
	"github.com/egladman/magus/internal/symbols"
	"github.com/egladman/magus/internal/ward"
	"github.com/egladman/magus/internal/workspace"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/oci"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/secrets"
	spells "github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/project/impact"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/daemon"
	difftypes "github.com/egladman/magus/types/diff"
	"github.com/egladman/magus/types/release"
	typesvcs "github.com/egladman/magus/types/vcs"
	"github.com/egladman/magus/vcs"
)

// withRecordedOutput routes output written outside a target's capture, a magusfile's
// print at load or a target body a dry run evaluates, to records when this is a -o
// jsonl invocation. ctx already carrying writers is returned as is.
func (m *Magus) withRecordedOutput(ctx context.Context) context.Context {
	if m.records == nil {
		return ctx
	}
	if _, _, ok := spawn.CapturedOutput(ctx); ok {
		return ctx
	}
	return spawn.WithOutputWriters(ctx,
		report.NewLineNotices(ctx, m.records, "stdout"),
		report.NewLineNotices(ctx, m.records, "stderr"))
}

// collapseOnSuccess decides whether per-project subprocess output is withheld until a
// failure. It is the default for human output; -v streams live. A structured run always
// withholds, whatever -s or -vv say: a raw line on either stream breaks the one contract
// it has, and the stage observer this attaches is what emits run.step.
func collapseOnSuccess(l config.Log) bool {
	if strings.EqualFold(l.Format, "jsonl") {
		return true
	}
	switch strings.ToLower(l.Format) {
	case "pretty", "plain", "":
		// human formats can collapse
	default:
		return false
	}
	// Keyed on Stream, not on Level. Raising the log level asks for more RECORDS;
	// it is not a request to stop withholding each target's own output. -vv sets
	// Stream explicitly for callers who do want that.
	if l.IsSilent() || l.IsStream() {
		return false
	}
	return true
}

// Magus is the high-level orchestrator. Read paths and the server's warm caches
// (warmGraph, symbolStatus) are safe for concurrent use: that is what backs
// `magus server`, where one Magus is shared across goroutines. A run reports its graph
// traversal to the observer it was given (WithObserver), never to one the workspace
// holds. Inspect-constructed workspaces have no cache.
type Magus struct {
	ws    *types.Workspace
	cfg   config.Config
	cache *cache.Cache
	// version is the running build, as the caller reported it via WithVersion.
	version string
	// records receives a -o jsonl invocation's stderr records: the cache's log and any
	// output that runs outside a target's capture. Nil for every other format.
	records slog.Handler

	historySaid sync.Once

	limOnce   sync.Once
	lim       *budget.Limiter
	slotWaits cache.SlotWaitMeter
	// poolEvents is what the limiter reports its slot changes to, set by Open, and
	// poolTelemetry is whether Open has finished wiring what they record into.
	poolEvents    func(budget.PoolEvent)
	poolTelemetry atomic.Bool

	buzzPoolOnce sync.Once
	buzzPoolReg  *buzz.PoolRegistry

	warmGraphOnce sync.Once
	warmGraph     *warm.Graph

	// publishedShards is the read-only knowledge-shard source UsePublishedShards installs,
	// which is after Open or Inspect has returned: the destination comes from config a
	// command reads, not from a workspace fact. Atomic because every later graph build
	// reads it, and the server builds on its own goroutines.
	publishedShards atomic.Pointer[knowledge.RemoteShards]

	symbolStatus symbolStatusCache

	// probeCache backs freshnessCache on an Inspect-constructed workspace, which has no
	// cache of its own. Opened at most once, because the handle carries the mtime-keyed
	// hash memo: a second probe in the same process re-stats rather than re-hashes.
	probeCacheOnce sync.Once
	probeCache     *cache.Cache

	wsReg *workspace.WorkspaceRegistry
	// loadReads is what every project's load read beyond its sources: the environment
	// variables and files a top level consulted. The knowledge store folds them into the
	// stamp that stands for "this evaluation still holds" (see knowledgeFastStamps), so a
	// declaration that depends on the environment is re-evaluated when the environment
	// moves. Nil until preloadMagusfiles runs.
	loadReads *readlog.Log

	// magusfileExports are the target keys each project's magusfile registered when
	// load evaluated it, by project path. A project absent here was not evaluated.
	magusfileExports map[string][]string

	// binaryAnswerTargets are the targets whose bodies ask the running binary for their
	// answer (interp.BinaryAnswerTargets). buildStep keys them on answerCatalogs. Written once
	// by the load, read by every run after.
	binaryAnswerTargets map[types.TargetRef]bool
	// driftGateTargets are the targets that declare outputs and branch on the rw charm: without
	// rw such a target compares its outputs, so its hit must find them as the entry
	// recorded them (cache.Step.VerifyOutputs). Written once by the load.
	driftGateTargets map[types.TargetRef]bool
	// charmReads are the charms each target's body reads by literal name
	// (ctx.hasCharm("rw")), which keyedWriteGrants consults. Written once by the load.
	charmReads map[types.TargetRef][]string
	// foldedEdges are, by project path, the dependencies the load folded
	// from a cross-project ctx.needs or ctx.readsFiles that no depends_on
	// declares. They order no same-name target. Written once by the load.
	foldedEdges map[string][]string

	// resolver is shared with preloadMagusfiles, so a magusfile with a top-level
	// magus\secret.read costs one provider invocation rather than two. load derives it
	// once through the provider the magusfiles chose.
	resolver *secrets.Resolver
	// choices are the secret provider and remote cache backend the magusfiles chose,
	// merged across projects. Written once by load.
	choices interp.Choices

	// spellImports is resolved once in load, before any magusfile, and read by every
	// import resolver after; see SpellImports.
	spellImports *remotespell.Imports

	// hostMemBytes caches the memory this process may commit; see hostUsableBytes.
	hostMemOnce  sync.Once
	hostMemBytes int64

	tel            observability.Provider
	injectedTel    observability.Provider // shared provider supplied via workspace.WithTelemetryProvider; adopted verbatim in Open
	metricsCollect bool                   // server: build an always-on local metrics collector for the dashboard
	// broker is this workspace's broker client, nil when the policy is off. ownsBroker is
	// set when Open made it, and Close then hangs it up.
	broker        *broker.Client
	brokerGiven   bool // the caller passed WithBroker, so wireBroker must use it or refuse
	ownsBroker    bool
	brokerPolicy  types.BrokerPolicy // WithBrokerPolicy's override; empty keeps the config's
	skipProviders bool               // open without running wired workspace providers (see WithoutWorkspaceProviders)

	// environ is the environment WithEnv gave, and getenv reads it; both are empty
	// without one.
	environ []string
	getenv  func(string) string
	// stderr is where WithStderr sends notices; io.Discard without one.
	stderr io.Writer
	// commandLine is WithCommandLine's; empty without one.
	commandLine []string
	// spawnRule is WithSpawnRule's, which Open and Inspect require.
	spawnRule SpawnRule
	// docsCommands is WithDocsCommands's; zero without one, and then the docs
	// adapter judges no command a page cites.
	docsCommands types.CommandTree
	// cacheBackend is WithCacheBackend's; nil without one, when the magusfile may wire
	// one instead.
	cacheBackend types.CacheBackend
	// jobReader is WithJobReader's; nil reads the job store.
	jobReader job.Reader
	// steps is WithStepRows' and WithStepRule's, checked at Open.
	steps guard.StepTable
	// modelTiers is what the root magusfile's magus\modelTiers declared.
	modelTiers model.TierState
	// stepRules is what the root magusfile's magus\guard.step registered.
	// Load checks the step specs against its kinds.
	stepRules steps.Group
}

// env reads key from the environment WithEnv gave, "" for a key unset there or with no
// environment given.
func (m *Magus) env(key string) string {
	if m.getenv == nil {
		return ""
	}
	return m.getenv(key)
}

// processOptions are the WithEnv, WithStderr, WithCommandLine, WithSpawnRule and
// WithDocsCommands this workspace was opened with, for a workspace it opens on its
// own behalf.
func (m *Magus) processOptions() []Option {
	return []Option{WithEnv(m.environ), WithStderr(m.noticeWriter()), WithCommandLine(m.commandLine), WithSpawnRule(m.spawnRule),
		WithDocsCommands(m.docsCommands)}
}

// noticeWriter is where WithStderr sends this workspace's notices, io.Discard without one.
func (m *Magus) noticeWriter() io.Writer {
	if m.stderr == nil {
		return io.Discard
	}
	return m.stderr
}

// envGetter is a getenv over env, KEY=VALUE pairs as os.Environ returns them. A key set
// twice reads its last value, as the process environment does.
func envGetter(env []string) func(string) string {
	vals := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			vals[k] = v
		}
	}
	return func(k string) string { return vals[k] }
}

// internal/workspace cannot import this package, so the view is registered from here.
func init() { workspace.SetView(internalView) } //nolint:gochecknoinits // internal/workspace cannot import this package, so the view registers from here

// internalView is workspace.ViewAs's answer: a *Magus as its internals, any other workspace
// unchanged.
func internalView(ws types.WorkspaceRepository) types.WorkspaceRepository { //nolint:ireturn // the workspace backing is chosen at runtime
	if m, ok := ws.(*Magus); ok {
		return m.internals()
	}
	return ws
}

// internals is a *Magus as magus's own packages see it: the same workspace, with the
// methods whose signatures name internal types and so stay off the public API. Root puts
// it, never a bare *Magus, on a context (types.WithWorkspace), where std, the Buzz
// bindings and the spell import resolvers recover them by assertion; a caller holding a
// *Magus gets it from workspace.ViewAs.
type internals struct{ *Magus }

func (m *Magus) internals() internals { return internals{m} }

// BuzzFFI reports whether magus.yaml declares buzz_ffi; the interpreter asks it
// before a magusfile session gets zdef.
func (w internals) BuzzFFI() bool { return w.cfg.BuzzFFI }

// Context returns a copy of parent carrying m as the workspace the std doors read
// (std.MagusQuery, std.MagusRefs, std.MagusExplain and the rest), the same view Run hands
// a target. Put m there with types.WithWorkspace instead and the graph doors fail as
// having no knowledge graph. The copy reads m, so it is valid only until m.Close.
func (m *Magus) Context(parent context.Context) context.Context {
	return types.WithWorkspace(parent, m.internals())
}

// KnowledgeGraph returns the workspace knowledge graph req asks for. See
// Magus.knowledgeGraph.
func (w internals) KnowledgeGraph(ctx context.Context, req types.GraphRequest) (*knowledge.Graph, error) {
	return w.knowledgeGraph(ctx, req)
}

// JobLimits is the magus.yaml jobs section, which every door that forks a job enforces.
func (w internals) JobLimits() config.Jobs { return w.cfg.Jobs }

// SpellImports returns the spells magus.yaml declares, as this workspace's load resolved
// them.
func (w internals) SpellImports() *remotespell.Imports { return w.spellImports }

// CheckSpawn holds a job at tier parent spawning one at tier child to the workspace's
// spawn rule.
func (w internals) CheckSpawn(parent, child tier.Tier) error {
	return w.spawnRule(parent, child)
}

// Telemetry returns this workspace's observability provider: nil on an Inspect workspace,
// which builds none, and the shared instance when Open was given one
// (workspace.WithTelemetryProvider).
func (w internals) Telemetry() observability.Provider { return w.tel } //nolint:ireturn // the observability backend is Nop or OTel, chosen at runtime

// FindRoot walks up from dir to the workspace root. The nearest magus.yaml wins; with
// none, the root is the outermost contiguous directory holding a magusfile
// (magusfiles/ or magusfile.buzz), and then the nearest VCS checkout, which logs a
// warning naming `magus init`. No language manifest roots one. With none, the error carries
// [types.NoWorkspaceRoot]. An empty dir is an error: a library has no working directory
// to fall back to, so pass the directory to start from (os.Getwd's, if that is meant).
func FindRoot(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("magus: FindRoot needs a directory to start from, so pass one, such as the result of os.Getwd")
	}
	return workspace.FindRoot(dir)
}

// Inspect discovers the workspace without opening the cache (for introspection commands).
func Inspect(ctx context.Context, root string, opts ...Option) (types.WorkspaceRepository, error) { //nolint:ireturn // the workspace backing is chosen at runtime
	m, err := inspect(ctx, root, opts...)
	if err != nil {
		return nil, err
	}
	if err := m.load(ctx); err != nil {
		return nil, explainStale(err, m.Root())
	}
	return m, nil
}

// WorkspaceLoadFailure describes err, a failed Open of root, as the server reports a FAILED
// workspace: the error as rendered, plus the source position of each failing file that has
// one. A position outside root keeps its absolute path.
func WorkspaceLoadFailure(root string, err error) *daemon.WorkspaceFailure {
	f := &daemon.WorkspaceFailure{Message: err.Error()}
	for _, branch := range joinedBranches(err, "") {
		d, ok := buzz.DiagnosticFromError(branch.err)
		if !ok {
			continue
		}
		sd := daemon.SourceDiagnostic{Code: d.Code, Line: d.Line, Column: d.Col, Message: d.Msg}
		// A BZZ code's error carries its docs URL; an outer MGS wrapper must not lend its own.
		var de *types.DiagnosticError
		if d.Code != "" && errors.As(branch.err, &de) && de.Code == d.Code {
			sd.URL = de.BuzzError()["url"]
		}
		if branch.file != "" {
			sd.File = branch.file
			if rel, rerr := filepath.Rel(root, branch.file); rerr == nil && !strings.HasPrefix(rel, "..") {
				sd.File = filepath.ToSlash(rel)
			}
		}
		f.Diagnostics = append(f.Diagnostics, sd)
	}
	return f
}

// locatedBranch is one leaf of a load error and the innermost file that encloses it.
type locatedBranch struct {
	err  error
	file string
}

// joinedBranches splits err at every errors.Join in its chain: a load joins one error per
// failing file, and one file's imports join one error per import, and errors.As would only
// ever find the first. file is the location inherited from above the split, since a join
// under an ImportError leaves the file on the wrapper rather than on each branch.
func joinedBranches(err error, file string) []locatedBranch {
	for e := err; e != nil; e = errors.Unwrap(e) {
		switch l := e.(type) { //nolint:errorlint // one link at a time; As would skip past the innermost file
		case *interp.ExecError:
			file = l.Path
		case *interp.ImportError:
			file = l.Path
		}
		if j, ok := e.(interface{ Unwrap() []error }); ok {
			branches := j.Unwrap()
			out := make([]locatedBranch, 0, len(branches))
			for _, b := range branches {
				out = append(out, joinedBranches(b, file)...)
			}
			return out
		}
	}
	return []locatedBranch{{err: err, file: file}}
}

// load completes workspace setup shared by Inspect and Open: magusfile preloading,
// workspace-registry application, and magusfile spell autobind.
func (m *Magus) load(ctx context.Context) error {
	// Thread the workspace into ctx for the whole preload, so a magusfile's import
	// resolver (and magusSearchPaths) can read the workspace root. Without this the
	// root is only present on the run path (Magus.Run), so preload-time resolution
	// (describe, affected, ls) could not walk spell imports up to the root.
	ctx = types.WithWorkspace(ctx, m.internals())
	ctx = m.withRecordedOutput(ctx)
	ctx, sealProbes := interp.WithImportProbes(ctx)
	defer sealProbes()
	// Remote spells resolve before any Buzz loads, from magus.lock alone: a load never
	// asks a registry what a tag means.
	imports, err := remotespell.LoadImports(ctx, m.ws.Root, m.cfg.Spells, remotespell.LoadOptions{
		Client: m.spellRegistryClient,
		Embedded: func(name string) bool {
			_, ok := spell.Builtins()[name]
			return ok
		},
	})
	if err != nil {
		return err
	}
	m.spellImports = imports
	// Read before any magusfile adds to the registry, so a magusfile's policy table is
	// still held to targets that exist.
	goDeclared := goDeclaredTargets(m)
	customTargets, choices, err := preloadMagusfiles(ctx, m)
	if err != nil {
		// Apply and the policy check would judge a registry the failed magusfiles
		// never populated. The shadow ward reads only the tree, so it still reports.
		return errors.Join(err, m.spellShadows())
	}
	m.magusfileExports = customTargets
	m.choices = choices
	m.resolver = m.resolver.WithProvider(choices.SecretProvider)
	if err := m.steps.CheckJudged(m.stepRules.Kinds()); err != nil {
		return fmt.Errorf("magus: WithStepSpecs: %w", err)
	}
	// Workspace providers run HERE, where both facts they need hold.
	// The magusfiles ran, so magus\workspaceProvider named its spells.
	// The registry waits, so magus\project still layers on top.
	if !m.skipProviders {
		if err := workspace.AddProvidedProjects(ctx, m.ws, m.wsReg.Providers(), workspace.ProviderCache{
			Dir:       resolveCacheDir(m.ws.Root, m.cfg),
			Immutable: cacheImmutable(m.cfg),
		}); err != nil {
			return err
		}
	}
	if err := m.wsReg.Apply(m); err != nil {
		return err
	}
	if err := validateTargetPolicies(m, customTargets, goDeclared); err != nil {
		return err
	}
	// Fold target-level static facts (cross-project deps, and per-target
	// magus.inputs/outputs cache footprint) into the project model.
	if err := m.applyTargetDepsAndFootprint(ctx); err != nil {
		return err
	}
	if err := refuseNeedsApprovalInGate(m.All(), m.Get); err != nil {
		return err
	}
	m.autobindMagusfileSpell()
	if err := checkSymbolIndexerOptIns(m.cfg.Spells.SymbolIndexers, m.All()); err != nil {
		return err
	}
	return m.spellShadows()
}

// checkSymbolIndexerOptIns refuses a spells.symbol_indexers entry that names no spell
// with an external SCIP indexer, built in or bound by a project. A misspelled entry would
// otherwise opt nothing in, and the language would keep reporting no index with no word
// about why.
func checkSymbolIndexerOptIns(optIns []string, projects []*types.Project) error {
	if len(optIns) == 0 {
		return nil
	}
	external := map[string]bool{}
	for name, d := range spell.Builtins() {
		if d.SymbolIndexer != nil && d.SymbolIndexer.Format == spells.SymbolFormatSCIP {
			external[name] = true
		}
	}
	for _, p := range projects {
		for _, sp := range p.ResolvedSpells {
			if si := sp.SymbolIndexer(); si != nil && si.Format == spells.SymbolFormatSCIP {
				external[sp.Name()] = true
			}
		}
	}
	var errs []error
	for _, name := range optIns {
		if !external[name] {
			errs = append(errs, fmt.Errorf("magus.yaml %s lists %q, which names no spell with an external SCIP indexer (the spells that declare one: %s)",
				symbols.OptInSetting, name, strings.Join(slices.Sorted(maps.Keys(external)), ", ")))
		}
	}
	return errors.Join(errs...)
}

// refuseNeedsApprovalInGate errors when a project's `ci`, or a target its ctx.needs chain
// reaches, is needs_approval. The push gate needs a passing `ci`, so an agent could never
// clear it; a paid suite runs as its own CI step instead.
func refuseNeedsApprovalInGate(projects []*types.Project, lookup func(path string) *types.Project) error {
	gate := string(types.TargetCI)
	seen := map[string]bool{}
	var errs []error
	for _, p := range projects {
		_ = types.WalkChain(p, gate, lookup, func(v types.ChainVisit) error {
			if !v.Project.TargetPolicies[v.Target].NeedsApproval {
				return nil
			}
			if seen[v.Key()] {
				return types.ErrSkipChain
			}
			seen[v.Key()] = true
			what := fmt.Sprintf("`%s` in project %q reaches needs_approval target %s:%s", gate, p.Path, v.Project.Path, v.Target)
			if v.Depth == 0 {
				what = fmt.Sprintf("project %q declares its `%s` needs_approval", p.Path, gate)
			}
			errs = append(errs, fmt.Errorf(
				"magus: %s, so no agent could pass the gate a push needs: take it out of the gate and run `%s` as its own CI step",
				what, hint.Run.With(v.Target, v.Project.Path)))
			return types.ErrSkipChain
		})
	}
	return errors.Join(errs...)
}

// spellRegistryClient is the client a remote spell pull uses for host: authenticated
// by its spells.registries entry when there is one, anonymous otherwise. It runs before
// any magusfile could select a secret provider, so the reference resolves through the
// built-in environment provider.
func (m *Magus) spellRegistryClient(ctx context.Context, host string) (*oci.Client, error) {
	c := &oci.Client{CheckRequest: config.CheckRegistryRequest, HTTP: &http.Client{Timeout: spellPullTimeout}}
	entry, ok := m.cfg.Spells.Registry(host)
	if !ok {
		return c, nil
	}
	pass, err := m.resolver.Read(ctx, entry.PasswordRef)
	if err != nil {
		return nil, fmt.Errorf("spells.registries %s: %w", host, err)
	}
	c.Credentials = oci.Credentials{Username: entry.Username, Password: pass}
	return c, nil
}

// spellPullTimeout bounds one registry request of a remote spell pull.
const spellPullTimeout = 2 * time.Minute

// spellShadows is the shadow ward: a nested spells/<name> that a root-wins ancestor
// already defines is dead code (its import always resolves to the ancestor). Block it
// unless the author acknowledged the shadow in magus.yaml, so the footgun is visible
// without removing the escape hatch for a deliberate override. Every shadow is
// reported, so fixing one does not uncover the next.
func (m *Magus) spellShadows() error {
	diags, err := ward.SpellShadows(m.ws.Root, m.shadowAcknowledged)
	if err != nil {
		return err
	}
	errs := make([]error, len(diags))
	for i, d := range diags {
		errs[i] = d
	}
	return errors.Join(errs...)
}

// shadowAcknowledged reports whether a spell-import shadow is deliberately allowed
// by a spells.allow_shadow entry in this workspace's config. A reason is required,
// so an entry without one does not acknowledge: the shadow keeps blocking (MGS1002)
// until the author records why, keeping the escape hatch auditable at load time
// even though config schema validation runs only on save.
func (m *Magus) shadowAcknowledged(importPath string) bool {
	for _, a := range m.cfg.Spells.AllowShadow {
		if a.Name == importPath && a.Reason != "" {
			return true
		}
	}
	return false
}

func inspect(ctx context.Context, root string, opts ...Option) (*Magus, error) {
	if err := errors.Join(collectOptions(opts).Misuse...); err != nil {
		return nil, err
	}
	cfg, err := loadConfig(root, opts...)
	if err != nil {
		return nil, err
	}
	// Before project discovery, and long before any magusfile is evaluated. The
	// magusfile is the thing that explodes when the binary is too old, so a floor
	// checked after it has already failed reports nothing anyone can act on.
	vo := collectOptions(opts)
	if d := ward.CheckRequiredVersion(cfg.RequiredVersion, vo.Version); d != nil {
		return nil, d
	}
	ws, err := project.Discover(ctx, root)
	if err != nil {
		return nil, err
	}
	// vcs.Resolve falls back to MAGUS_VCS_* env vars on a zero VCSOptions, so this
	// wiring was the only thing standing between magus.yaml's vcs.* keys and every
	// caller of vcs.Resolve(..., m.ws.VCSOptions); without it the keys parsed and
	// validated but never reached a resolution.
	ws.VCSOptions = types.VCSOptions{Enabled: cfg.VCS.Enabled, Name: cfg.VCS.Name, BaseRef: cfg.VCS.BaseRef}
	if vo.VCSDriverGiven {
		if vo.VCSDriver == nil {
			return nil, errors.New("magus: WithVCSDriver was given a nil driver, so pass a driver, or leave the option out to use the built-in one")
		}
		if cfg.VCS.Name != "" && cfg.VCS.Name != vo.VCSDriver.Name() {
			return nil, fmt.Errorf("magus: WithVCSDriver gives the %q driver but vcs.name in magus.yaml names %q, so drop one or make them agree",
				vo.VCSDriver.Name(), cfg.VCS.Name)
		}
		ws.VCSOptions.Driver = vo.VCSDriver
	}
	// Before any magusfile is evaluated: one may read or import through
	// .magus/workspaces, so the paths must be there first.
	stderr := vo.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	if ws.Workspaces, err = reconcileWorkspaces(ctx, root, cfg.User.KnowledgeWorkspaces, ws.VCSOptions, stderr); err != nil {
		return nil, err
	}
	if vo.spawnRule == nil {
		return nil, errors.New("magus: no spawn rule: a workspace has no default one, so open it with WithSpawnRule(tier.Ceiling), the reference rule, or a rule of your own")
	}
	if vo.CacheBackendGiven && vo.CacheBackend == nil {
		return nil, errors.New("magus: WithCacheBackend was given a nil backend, so pass a backend, or leave the option out to use the one the magusfile wires")
	}
	if vo.JobReaderGiven && vo.JobReader == nil {
		return nil, errors.New("magus: WithJobReader was given a nil reader, so pass a reader, or leave the option out to read the job store")
	}
	rules := make([]guard.StepRule, len(vo.stepRules))
	for i, r := range vo.stepRules {
		rules[i] = guard.StepRule(r)
	}
	steps, err := guard.NewStepTable(vo.stepSpecs, rules)
	if err != nil {
		return nil, fmt.Errorf("magus: WithStepSpecs: %w", err)
	}
	m := &Magus{ws: ws, cfg: cfg, version: vo.Version, spawnRule: vo.spawnRule, docsCommands: vo.docsCommands, cacheBackend: vo.CacheBackend,
		environ: vo.Env, getenv: envGetter(vo.Env), stderr: io.Discard, commandLine: vo.CommandLine, jobReader: vo.JobReader, steps: steps}
	if vo.Stderr != nil {
		m.stderr = vo.Stderr
	}
	if strings.EqualFold(cfg.Log.Format, "jsonl") {
		m.records = secrets.NewRedactingHandler(report.NewNoticeHandler(report.NewLineEncoder(m.stderr), cfg.Log.SlogLevel()))
	}
	m.poolEvents = func(ev budget.PoolEvent) { m.recordPoolEvent(ctx, ev) }
	if vo.Limiter != nil {
		// The caller built its limiter before this Magus had telemetry, so this Magus
		// takes its own view of that pool, reporting what it takes.
		m.limOnce.Do(func() { m.lim = vo.Limiter.WithPoolEvents(m.poolEvents) })
	}
	m.broker, m.brokerGiven, m.brokerPolicy = vo.Broker, vo.BrokerGiven, vo.BrokerPolicy
	m.metricsCollect = vo.MetricsCollect
	m.injectedTel = vo.Provider
	m.skipProviders = vo.SkipWorkspaceProviders
	if vo.Registry != nil {
		m.wsReg = vo.Registry
	} else {
		m.wsReg = workspace.NewWorkspaceRegistry()
	}
	workspace.BindRegistry(m, m.wsReg)
	m.resolver, err = recorder.NewSecretResolver(append([]secrets.Option{secrets.WithTimeouts(secrets.Timeouts{
		Interactive: m.cfg.Secret.Interactive,
		Unattended:  m.cfg.Secret.Unattended,
	})}, vo.secretsOpts...)...)
	if err != nil {
		return nil, fmt.Errorf("secret resolver: %w", err)
	}
	return m, nil
}

func loadConfig(root string, opts ...Option) (config.Config, error) {
	o := collectOptions(opts)
	if o.Preloaded != nil {
		return *o.Preloaded, nil
	}
	getenv := envGetter(o.Env)
	path := o.ConfigPath
	if path == "" {
		path = filepath.Join(root, "magus.yaml")
	}
	cfg, err := config.LoadFile(path, false)
	if errors.Is(err, fs.ErrNotExist) {
		// A workspace with no magus.yaml configures nothing, but the environment still
		// does: MAGUS_BROKER=off must hold for it as for any other. Not validated: the
		// zero Config under it is not one Validate accepts, and it never was.
		var zero config.Config
		if err := env.ApplyEnv(&zero, getenv); err != nil {
			return config.Config{}, fmt.Errorf("invalid configuration from the environment: %w", err)
		}
		return zero, nil
	}
	if err != nil {
		return config.Config{}, err
	}
	// LoadFile validated the yaml; the environment overwrites those fields after it.
	if err := errors.Join(env.ApplyEnv(&cfg, getenv), config.Validate(cfg)); err != nil {
		return config.Config{}, fmt.Errorf("invalid configuration from the environment: %w", err)
	}
	return cfg, nil
}

// ChoiceConflictError is two magusfiles naming different spells for one workspace-wide
// choice, such as the secret provider or the remote cache backend. Open returns it.
type ChoiceConflictError = interp.ChoiceConflictError

// preloadMagusfiles parses magusfiles in each project so magus.project() calls
// populate m.wsReg, and returns each project's custom (export fun) target names,
// keyed by project path — used afterward by validateTargetPolicies to confirm a
// project's per-target policy table names only targets that actually exist — and the
// choices every magusfile made, merged. Two magusfiles naming different spells for one
// choice are a [*ChoiceConflictError].
//
// Every evaluation here reads through the base resolver: a provider one magusfile
// chooses applies to its own reads and, after preload, to every run, but never to
// another magusfile's top level.
//
// A failing magusfile does not stop the rest: the error joins every failure, so one
// load names all of them instead of one per fix.
func preloadMagusfiles(ctx context.Context, m *Magus) (map[string][]string, interp.Choices, error) {
	customTargets := make(map[string][]string)
	var merged interp.ChoiceMerge
	ctx = m.installWorkspaceRegistry(ctx)
	ctx = interp.WithBytecodeWarnings(ctx)
	// The workspace's resolver, not a fresh one: this path evaluates magusfile top levels,
	// so a top-level read here must be the SAME read the run sees.
	ctx = m.ContextWithSecrets(ctx)
	m.loadReads = &readlog.Log{}
	ctx = readlog.With(ctx, m.loadReads)
	var errs []error
	for _, p := range m.All() {
		srcs, err := interp.FindAll(p.Dir)
		if err != nil {
			if errors.Is(err, interp.ErrNoMagusfile) {
				continue
			}
			errs = append(errs, fmt.Errorf("magus: %s: %w", types.ProjectLabel(p.Path, p.Dir), err))
			continue
		}
		if !interp.Available() && len(srcs) > 0 && len(srcs[0].Files) > 0 {
			return nil, interp.Choices{}, &types.EngineNotLinkedError{Op: "evaluate " + srcs[0].Files[0]}
		}
		label := types.ProjectLabel(p.Path, p.Dir)
		pctx := interp.WithProjectPath(ctx, p.Path)
		for _, src := range srcs {
			parsed, err := interp.Parse(pctx, src)
			if err != nil {
				errs = append(errs, fmt.Errorf("magus: %s: %w", label, err))
				continue
			}
			if err := merged.Add(label, parsed.Choices); err != nil {
				errs = append(errs, fmt.Errorf("magus: %w", err))
			}
			for _, t := range parsed.Targets {
				customTargets[p.Path] = append(customTargets[p.Path], t.Key)
			}
		}
	}
	if len(errs) > 0 {
		return nil, interp.Choices{}, errors.Join(errs...)
	}
	return customTargets, merged.Choices(), nil
}

// validateTargetPolicies errors when a project's per-target policy table
// (magus.project's "targets" map) names a target that doesn't exist: neither a
// spell-contributed op nor a custom export fun in that project's magusfile.
// Without this, a typo (or a target later removed from the magusfile) silently
// produces a phantom "custom" entry in `magus describe targets` instead of
// surfacing as a load error. customTargets comes from preloadMagusfiles; spell
// targets come from each project's already-resolved spells (wsReg.Apply having
// just run), so both "kinds" of known target (per describe.go's byName) count.
// goDeclared comes from goDeclaredTargets: a target a Go program names with WithTarget
// is one it declares, as an export fun is one a magusfile declares.
func validateTargetPolicies(m *Magus, customTargets, goDeclared map[string][]string) error {
	for _, p := range m.All() {
		if len(p.TargetPolicies) == 0 {
			continue
		}
		known := make(map[string]struct{})
		for _, s := range p.ResolvedSpells {
			for _, t := range s.Targets() {
				known[t] = struct{}{}
			}
		}
		for _, t := range customTargets[p.Path] {
			known[t] = struct{}{}
		}
		for _, t := range goDeclared[p.Path] {
			known[t] = struct{}{}
		}
		declared := make([]string, 0, len(known))
		for t := range known {
			declared = append(declared, t)
		}
		sort.Strings(declared)

		policyNames := make([]string, 0, len(p.TargetPolicies))
		for name := range p.TargetPolicies {
			policyNames = append(policyNames, name)
		}
		sort.Strings(policyNames)

		for _, name := range policyNames {
			if _, ok := known[name]; ok {
				continue
			}
			msg := fmt.Sprintf("magus: project %q: per-target policy names unknown target %q", p.Path, name)
			if sug := hint.Nearest(name, declared); sug != "" {
				msg += fmt.Sprintf(", did you mean %q", sug)
			}
			if len(declared) > 0 {
				msg += fmt.Sprintf(" (declared targets: %s)", strings.Join(declared, ", "))
			} else {
				msg += " (this project declares no targets)"
			}
			return errors.New(msg)
		}
	}
	return nil
}

// goDeclaredTargets names each project's policy targets as the Go caller's own registry
// declares them, keyed by project path. It runs those registrations against scratch
// projects, so the real ones are untouched until wsReg.Apply; a registration Apply
// would refuse is Apply's to report.
func goDeclaredTargets(m *Magus) map[string][]string {
	probe := policyProbe{WorkspaceRepository: m, scratch: map[string]*types.Project{}}
	_ = m.wsReg.Apply(probe)
	out := make(map[string][]string, len(probe.scratch))
	for path, p := range probe.scratch {
		for name := range p.TargetPolicies {
			out[path] = append(out[path], name)
		}
	}
	return out
}

// policyProbe hands a registry a scratch copy of each project it asks for, and lists none,
// so Apply resolves no spell.
type policyProbe struct {
	types.WorkspaceRepository
	scratch map[string]*types.Project
}

func (w policyProbe) Get(path string) *types.Project {
	p := w.WorkspaceRepository.Get(path)
	if p == nil {
		return nil
	}
	c := &types.Project{Path: p.Path, Dir: p.Dir}
	w.scratch[p.Path] = c
	return c
}

func (policyProbe) All() []*types.Project { return nil }

// autobindMagusfileSpell binds the "magusfile" spell to projects with a magusfile but no resolved spell.
func (m *Magus) autobindMagusfileSpell() {
	magusfileSpell, ok := project.DefaultSpellRegistry().Lookup("magusfile")
	if !ok {
		return
	}
	for _, p := range m.All() {
		if len(p.ResolvedSpells) > 0 {
			continue
		}
		if _, err := interp.Find(p.Dir); err != nil {
			continue
		}
		p.AttachSpell(magusfileSpell)
		p.ResolvedSpells = []*spells.Spell{magusfileSpell}
	}
}

// signingKeyEnv carries the base64 Ed25519 seed used to sign remote cache entries:
// a secret, set only in trusted CI.
const signingKeyEnv = "MAGUS_CACHE_SIGNING_KEY"

// insecureRemoteOverride phrases the refusal a bare cache.remote.insecure earns.
//
// Every other machine that reads this cache inherits the decision from the committed
// config, and the check it drops is the one that says whether an artifact came from
// who it claims. A bare true leaves the next reader nothing to weigh.
var insecureRemoteOverride = ward.Override{
	Name:     "cache.remote.insecure",
	Silences: "turns off remote-cache signature verification, so unsigned artifacts are imported and produced",
	Spelling: `cache.remote.insecure_reason: "<why>" beside it in magus.yaml`,
	Records:  "stays in the committed config, where every machine that trusts this cache reads it",
}

// remoteCacheSigningOptions turns the declared trust set (base64 public keys) plus the
// signing key (signingSeedB64, read from signingKeyEnv; empty for none) into cache options. A wired remote backend must declare a non-empty
// trust set, so a shared cache never comes up unverified. The exception is insecure, the
// explicit opt-out that accepts and produces unsigned artifacts (no trust set, no signing
// key) for trusted single-repo CI or backend validation. That opt-out has to say why; see
// [ward.RequireReason].
func remoteCacheSigningOptions(trustedB64 []string, insecure bool, insecureReason, signingSeedB64 string) ([]cache.Option, error) {
	if insecure {
		if err := ward.RequireReason(insecureRemoteOverride, true, insecureReason); err != nil {
			return nil, fmt.Errorf("magus: %w", err)
		}
		return []cache.Option{cache.WithInsecureRemote()}, nil
	}
	if len(trustedB64) == 0 {
		return nil, fmt.Errorf("magus: a remote cache backend is wired (magus.cache.remote) but no trust set is declared, " +
			"set cache.remote.trusted_keys in magus.yaml to the Ed25519 public key(s) that sign artifacts (or set " +
			"cache.remote.insecure with cache.remote.insecure_reason to accept unsigned artifacts): " +
			"a shared cache with no signature verification is a supply-chain hazard and is not allowed by default")
	}
	pubkeys := make([][]byte, 0, len(trustedB64))
	for i, k := range trustedB64 {
		raw, err := base64.StdEncoding.DecodeString(k)
		if err != nil {
			return nil, fmt.Errorf("magus: trusted key %d is not valid base64: %w", i, err)
		}
		pubkeys = append(pubkeys, raw)
	}
	opts := []cache.Option{cache.WithTrustedKeys(pubkeys)}

	if signingSeedB64 != "" {
		seed, err := base64.StdEncoding.DecodeString(signingSeedB64)
		if err != nil {
			return nil, fmt.Errorf("magus: %s is not valid base64: %w", signingKeyEnv, err)
		}
		opts = append(opts, cache.WithSigningKey(seed))
	}
	return opts, nil
}

// Open opens a Magus orchestrator rooted at root with cache and telemetry. It evaluates
// magusfiles first, so project registration and any remote-cache wiring are set up
// before the cache is built. Use [Inspect] for read-only callers that need no cache.
func Open(ctx context.Context, root string, opts ...Option) (*Magus, error) {
	m, err := inspect(ctx, root, opts...)
	if err != nil {
		return nil, err
	}
	// Evaluate magusfiles before building the cache: project registration, spell
	// autobind, and any magus.cache.remote() backend wiring all happen here, so a
	// magusfile-chosen remote backend can be attached at cache construction.
	if err := m.load(ctx); err != nil {
		return nil, explainStale(err, m.Root())
	}

	cacheDir := resolveCacheDir(m.ws.Root, m.cfg)
	storeDir, err := config.StoreDir(m.ws.Root, m.cfg)
	if err != nil {
		return nil, err
	}
	cfgOpts := []cache.Option{cache.WithLocalWrite(m.cfg.Cache.WriteEnabled()), cache.WithStoreDir(storeDir), cache.WithClaims(m.claims())}
	// Only a declared value is passed: undeclared, the cache decides from the signing
	// key, while a declared true is a requirement it must be able to honor.
	if v := m.cfg.Cache.Remote.Write.Enabled; v != nil {
		cfgOpts = append(cfgOpts, cache.WithRemoteWrite(*v))
	}
	if m.cfg.Cache.SizeMB != 0 {
		cfgOpts = append(cfgOpts, cache.WithSizeMB(m.cfg.Cache.SizeMB))
	}
	if m.records != nil {
		cfgOpts = append(cfgOpts, cache.WithRecordOnlyOutput(m.records))
	} else {
		cfgOpts = append(cfgOpts, cache.WithLog(m.cfg.Log.Format, m.cfg.Log.SlogLevel()))
	}
	cfgOpts = append(cfgOpts, cache.WithSilent(m.cfg.Log.IsSilent()))
	cfgOpts = append(cfgOpts, cache.WithCollapse(collapseOnSuccess(m.cfg.Log)))
	// Build the telemetry provider before the cache so a wired remote backend can
	// be instrumented as it is attached. When the caller injected a shared provider
	// (workspace.WithTelemetryProvider), adopt it verbatim and skip construction: the server shares ONE
	// provider across its bridge Magus and every per-workspace registry Magus, so a
	// build routed to any workspace feeds the same instruments the dashboard reads,
	// and workspace eviction never discards the accumulated counters. Otherwise build
	// one here; init failure falls back to a no-op.
	var tel observability.Provider
	if m.injectedTel != nil {
		tel = m.injectedTel
	} else {
		telCfg := observability.ConfigFromTelemetry(m.cfg.Telemetry, "", m.ws.Root)
		telCfg.LocalCollect = m.metricsCollect // server: record metrics even when export is off
		built, err := otlp.New(ctx, telCfg)
		if err != nil {
			slog.With(attr.Component("magus")).WarnContext(ctx, "telemetry init failed; falling back to no-op", "err", err)
			built, _ = otlp.New(ctx, observability.Config{})
		}
		tel = built
	}
	m.tel = tel
	// Close is what shuts a provider Open built, and neither error path below reaches it:
	// they return before the caller has a *Magus to close. An injected provider is the
	// server's, so it is left alone here for the reason Close leaves it alone.
	shutdownTel := func() {
		if m.injectedTel == nil {
			_ = tel.Shutdown(ctx)
		}
	}
	// A magusfile may wire a remote cache backend via magus.cache.remote(<spell>);
	// resolve it through the bindings-registered opener and attach it. The backend
	// self-gates, so wiring it is harmless locally; InstrumentRemoteBackend is a
	// no-op wrapper when telemetry is off. A shared cache is a trust boundary, so it
	// REQUIRES a trust set (cache.remote.trusted_keys in magus.yaml), enforced at load on
	// every machine so the misconfiguration can't silently go live. A backend the caller
	// gave with WithCacheBackend is held to the same trust set.
	name := m.choices.RemoteBackend
	if name != "" && m.cacheBackend != nil {
		shutdownTel()
		return nil, fmt.Errorf("magus: WithCacheBackend gives the %q backend and the magusfile wires magus.cache.remote(%q), and a workspace has one remote cache, so drop one",
			m.cacheBackend.Name(), name)
	}
	if name != "" || m.cacheBackend != nil {
		trusted, sErr := remoteCacheSigningOptions(m.cfg.Cache.Remote.TrustedKeys, m.cfg.Cache.Remote.Insecure, m.cfg.Cache.Remote.InsecureReason, m.env(signingKeyEnv))
		if sErr != nil {
			shutdownTel()
			return nil, sErr
		}
		cfgOpts = append(cfgOpts, trusted...)
		if m.cacheBackend != nil {
			cfgOpts = append(cfgOpts, cache.WithRemoteBackend(observability.InstrumentRemoteBackend(m.cacheBackend, tel)))
		} else if opt := remoteBackendOption(ctx, name, tel); opt != nil {
			cfgOpts = append(cfgOpts, opt)
		}
	}
	// Host capacity. Wired here rather than inside cache.Open because the arbiter is a
	// property of the HOST, and the composition root is the only layer that knows where
	// this machine keeps it. A cache that found its own arbiter would give every worktree
	// a different one, and N of them would each admit a full machine's worth of work.
	brokerOpts, err := m.wireBroker()
	if err != nil {
		shutdownTel()
		return nil, err
	}
	cfgOpts = append(cfgOpts, brokerOpts...)
	c, err := cache.Open(ctx, cacheDir, cfgOpts...)
	if err != nil {
		shutdownTel()
		return nil, errors.Join(err, m.closeBroker())
	}
	m.cache = c
	m.poolTelemetry.Store(true)
	return m, nil
}

// remoteBackendOption opens the remote backend the magusfile wired. A backend that
// fails to start is handed to the cache rather than logged, so a required remote write
// fails Open and an optional one names the reason in the run header.
func remoteBackendOption(ctx context.Context, name string, tel observability.Provider) cache.Option {
	rb, err := cache.OpenRemoteBackend(ctx, name)
	switch {
	case err != nil:
		return cache.WithRemoteUnavailable(name, err)
	case rb == nil:
		return nil
	default:
		return cache.WithRemoteBackend(observability.InstrumentRemoteBackend(rb, tel))
	}
}

func (m *Magus) Root() string                   { return m.ws.Root }
func (m *Magus) All() []*types.Project          { return m.ws.All() }
func (m *Magus) Get(path string) *types.Project { return m.ws.Get(path) }
func (m *Magus) Graph() (*types.Graph, error)   { return dependency.Build(m.ws) }

func (m *Magus) VCSOptions() types.VCSOptions { return m.ws.VCSOptions }

// changeClassifier is the workspace's change risk classifier (internal/risk), the classes
// AssessChange tiers and merge auto-resolution settles by: describe-file roles,
// the effective gate_low_risk prose globs, and the comment syntax the projects' spells
// declare. at reads a file at the revision a delta is measured from and working its
// changed content; with either nil, a comment-only edit classifies as code.
func (m *Magus) changeClassifier(at func(ctx context.Context, rev, path string) (string, error), working func(path string) (string, error)) risk.Classifier {
	return risk.Classifier{
		At:      at,
		Working: working,
		Role: func(ctx context.Context, paths []string) (map[string]string, error) {
			entries, err := m.ClassifyFiles(ctx, paths)
			if err != nil {
				return nil, err
			}
			roles := make(map[string]string, len(entries))
			for _, e := range entries {
				roles[e.Path] = e.Role
			}
			return roles, nil
		},
		Prose:  risk.ProseScopes(m.All()),
		Syntax: spells.CommentSyntaxIndex(m.resolvedSpells()),
	}
}

// AutoResolvable reports whether a conflicted path a three-way merge settled may be
// settled without a person: the edit from base, the merge base's content, to merged is
// low risk by the change classifier (generated, prose, comment-only), or path is code a
// project's merge_low_risk claims. verdict is the classifier's line for the path,
// `<path>: <class> (<why>)`, either way.
func (m *Magus) AutoResolvable(ctx context.Context, path string, base, merged []byte) (verdict string, ok bool) {
	v, ok := m.changeClassifier(nil, nil).Merge(ctx, path, string(base), string(merged), risk.MergeScopes(m.All()))
	return v.Line(), ok
}

// ClassifyEdit is the change classifier's class of one path's edit from old to cur, and
// why. class is one of "generated", "prose", "comment-only" and "code", the words the
// per-path verdict lines print. A nil side is the path absent there, so adding or
// deleting a file is never comment-only. The merge queue carries an approval over an edit
// by this class.
func (m *Magus) ClassifyEdit(ctx context.Context, path string, old, cur []byte) (class, why string) {
	c := m.changeClassifier(nil, nil).Edit(ctx, path, old, cur)
	return c.Class.String(), c.Why
}

// AutoResolve settles a conflicted path the way the merge queue does: MergeThreeWay settles
// every region both sides changed, by the same rule, and AutoResolvable allows the result. It
// returns the merge when it settles; report names the path's class and why, and each
// region as a location (path#declaration) with how it settled, either way.
func (m *Magus) AutoResolve(ctx context.Context, path string, base, ours, theirs []byte) (merged []byte, report string, ok bool) {
	res, ok := types.MergeThreeWay(path, base, ours, theirs)
	if !ok {
		if len(res.Regions) == 0 {
			return nil, path + ": binary, or too far from the merge base to merge by line", false
		}
		return nil, res.Label(), false
	}
	verdict, ok := m.AutoResolvable(ctx, path, base, res.Content)
	report = fmt.Sprintf("%s; %s", verdict, res.Label())
	if !ok {
		return nil, report, false
	}
	return res.Content, report, true
}

// MergeMarkers is the three-way merge a person finishes by hand: what AutoResolve's merge
// settles, and every other region between conflict markers markerSize wide. It reports
// false for input no line merge applies to.
func MergeMarkers(base, ours, theirs []byte, markerSize int) ([]byte, bool) {
	return types.MergeThreeWayMarkers(base, ours, theirs, markerSize)
}

// AutoResolveGlobs are the workspace-relative globs a merge driver registration routes to
// magus for auto-resolution: the declared gate_low_risk and merge_low_risk globs, sorted
// and deduplicated, since they are rendered into tracked VCS config. The built-in
// markdown defaults are not routed: a workspace that declares nothing keeps the VCS
// config it had, and the queue, which needs no routing, still applies them. A
// comment-only edit has no glob, so a VCS that picks its tool by path reaches it only in
// a routed file.
func (m *Magus) AutoResolveGlobs() []string {
	var globs []string
	for _, s := range slices.Concat(risk.ProseScopes(m.All()), risk.MergeScopes(m.All())) {
		if s.Origin != risk.ProseOriginDefault {
			globs = append(globs, s.WorkspaceGlobs()...)
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(globs)))
}

// DiffTUIEnabled reports whether `magus diff` may open its viewer, per workspace config.
//
// One question rather than an exported Config accessor: the caller needs this answer, not the
// whole configuration, and a broad getter is how a command ends up branching on settings that
// were never meant to reach it.
func (m *Magus) DiffTUIEnabled() bool { return m.cfg.Diff.TuiEnabled() }

// WorkingDiff returns the working tree's uncommitted changes as the backend's own unified
// diff, scoped to paths when non-empty and repository-wide otherwise. Empty when the tree
// is clean.
//
// It is the SELF-REVIEW half of the review API: what you are about to commit, before
// any provider is involved. The committed-range half (base..head, a pull request) is a
// different question and deliberately not folded in here: a range diff has to name two
// revisions, and answering both through one signature would make the common case carry
// arguments it never uses.
//
// Every backend already implements DirtyDiff, so this is VCS-agnostic without a per-backend
// branch. The bytes are NOT identical across backends and are not meant to be: git, hg, and
// jj each emit their native diff header, and a wrapper that reconciled them would be lying
// about what ran. A reader parses the unified body, which they do share.
//
// A workspace with no VCS is not an error (it is a clean tree with nothing to review), so
// an unresolvable backend yields "" rather than failing the caller.
func (m *Magus) WorkingDiff(ctx context.Context, paths []string) (string, error) {
	res, err := vcs.Resolve(ctx, m.ws.Root, "", m.ws.VCSOptions)
	if err != nil || res.VCS == nil {
		//nolint:nilerr // a workspace with no VCS has nothing to review, which is a clean
		// tree rather than a failure; erroring would make the review unopenable in
		// exactly the workspaces where it has least to say.
		return "", nil
	}
	tracked, err := res.VCS.DirtyDiff(ctx, m.ws.Root, paths)
	if err != nil {
		return "", err
	}
	// A diff of tracked changes MISSES a brand-new file entirely, and a new file is the thing
	// a reviewer most wants to see. Every backend's dirty-diff is tree-against-index by
	// design (that is what a drift gate needs, and DirtyDiff must keep meaning exactly that),
	// so the untracked half is composed here rather than by widening a contract other callers
	// depend on.
	untracked, uerr := m.untrackedPatch(ctx, res.VCS, paths)
	if uerr != nil || untracked == "" {
		//nolint:nilerr // the tracked half is still worth showing: a permission error on one
		// scratch file must not make the whole changeset unreadable.
		return tracked, nil
	}
	if tracked == "" {
		return untracked, nil
	}
	// The newline between the halves is load-bearing. A patch whose last line is not
	// newline-terminated (which is exactly what a diff ending in "\ No newline at end of
	// file" produces) would otherwise have the first synthesized header glued onto it, so
	// that header stops starting a line, every reader misses it, and the first untracked file
	// silently disappears from the review while the rest show up fine. Measured: it ate
	// exactly one new file and nothing reported an error.
	if !strings.HasSuffix(tracked, "\n") {
		return fmt.Sprintf(`%s
%s`, tracked, untracked), nil
	}
	return tracked + untracked, nil
}

// BranchChanges reports what other remote-tracking branches are changing, so a reader can be told
// that a file in front of them is also being edited elsewhere.
//
// Empty rather than an error whenever the answer cannot be had: no VCS, a backend without the
// capability, a repository with no other branches. The three are the same to the reader, and a
// client that has nothing to say about competition should say nothing. That is also why a
// backend lacking BranchChangeReporter must not be reported as "nothing competes": those are
// different facts, and the caller can only tell them apart by getting nothing at all here.
//
// Read through the optional capability rather than by shelling a git command, for the reason
// ReviewOrigin reads the remote that way: the backend is asked, never its name.
func (m *Magus) BranchChanges(ctx context.Context, limit int) ([]types.BranchChange, error) {
	res, err := vcs.Resolve(ctx, m.ws.Root, "", m.ws.VCSOptions)
	if err != nil {
		return nil, fmt.Errorf("resolving the version control backend: %w", err)
	}
	if res.VCS == nil {
		// Version control disabled for this workspace. There are genuinely no other branches, so
		// this is an empty answer rather than a gap: the distinction the error below exists for.
		return nil, nil
	}
	out, err := res.VCS.BranchChanges(ctx, m.ws.Root, res.Base, limit)
	if errors.Is(err, types.ErrVCSUnsupported) {
		// NAMED, not swallowed. A backend that cannot answer and a repository where nothing
		// competes are different facts, and a client shown the same emptiness for both tells
		// the reader "nothing competes", reassurance magus has not earned. The caller reports
		// which backend fell short so the gap is legible rather than invisible.
		// Coded, so a client can render the gap as a gap rather than as an empty answer, and
		// so the reader has a page explaining why an empty list here would have been a lie.
		// Still wraps ErrVCSUnsupported: callers match the sentinel, not the prose.
		return nil, fmt.Errorf("%w: %w",
			types.DiagnosticErrorf(types.VCSCapabilityMissing, "%s does not report branch changes", res.Name),
			err)
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// RangeDiff returns the unified diff of what head added since it diverged from base: the
// COMMITTED half of review, which is a colleague's branch or your own agent's finished work.
//
// The counterpart to WorkingDiff, and separate from it on purpose. A range names two revisions and
// the working tree names none, so folding them into one signature would make the common case carry
// arguments it never uses: the reason WorkingDiff's doc gives for not answering both.
//
// A gap is REFUSED rather than answered empty, which is the opposite of BranchChanges. There,
// silence and "nothing competes" are both true-ish and the caller can tell them apart by getting
// nothing at all. Here an empty string reads as "this branch changed nothing", and reporting a
// colleague's work as untouched is the one wrong answer this method must never give.
func (m *Magus) RangeDiff(ctx context.Context, base, head string, paths []string) (string, error) {
	res, err := vcs.Resolve(ctx, m.ws.Root, "", m.ws.VCSOptions)
	if err != nil {
		return "", fmt.Errorf("resolving the version control backend: %w", err)
	}
	if res.VCS == nil {
		return "", fmt.Errorf("%w: %w",
			types.DiagnosticErrorf(types.VCSCapabilityMissing,
				"this workspace has version control disabled, so there is no revision range to read"),
			types.ErrVCSUnsupported)
	}
	return res.VCS.RangeDiff(ctx, m.ws.Root, base, head, paths)
}

// Regions is the workspace's footprint since base: files, as ChangedFiles reported them,
// refined into the declaration every changed line of the working tree falls in, per
// [types.RegionReporter]. It is the one implementation the job store's overlap report and
// the merge queue's independence proof both read, so two callers comparing footprints are
// comparing the same computation.
//
// Refused, never answered empty, for the reason RangeDiff gives: an empty footprint reads as
// "this change touched nothing".
func (m *Magus) Regions(ctx context.Context, base string, files []job.FileChange) ([]job.RegionChange, error) {
	res, err := vcs.Resolve(ctx, m.ws.Root, "", m.ws.VCSOptions)
	if err != nil {
		return nil, fmt.Errorf("resolving the version control backend: %w", err)
	}
	if res.VCS == nil {
		return nil, fmt.Errorf("%w: %w",
			types.DiagnosticErrorf(types.VCSCapabilityMissing,
				"this workspace has version control disabled, so there is no diff to place"),
			types.ErrVCSUnsupported)
	}
	return res.VCS.Regions(ctx, m.ws.Root, base, files)
}

// RevisionCheckpoint resolves a revision expression to the checkpoint that names it.
//
// The point is Revision: a movable name resolves to the full id it currently points at, so a
// caller recording what it read records something that still means the same thing after somebody
// pushes to that branch. Dirty and PatchDigest stay zero, because a committed revision is not a
// working tree and reporting it as clean-or-dirty would be answering a question nobody asked.
func (m *Magus) RevisionCheckpoint(ctx context.Context, rev string) (typesvcs.Checkpoint, error) {
	res, err := vcs.Resolve(ctx, m.ws.Root, "", m.ws.VCSOptions)
	if err != nil || res.VCS == nil {
		return typesvcs.Checkpoint{}, fmt.Errorf("%w: %w",
			types.DiagnosticErrorf(types.VCSCapabilityMissing,
				"this workspace has version control disabled, so %q names no revision", rev),
			types.ErrVCSUnsupported)
	}
	commit, err := res.VCS.FindCommit(ctx, m.ws.Root, rev)
	if err != nil {
		return typesvcs.Checkpoint{}, fmt.Errorf("resolving %q: %w", rev, err)
	}
	return typesvcs.Checkpoint{Revision: commit.ID, Branch: rev, VCS: res.Name}, nil
}

// FileAt returns a repo-relative path's content at a revision.
//
// A path absent at that revision is an error and not empty content, which is RevisionFileReader's
// own contract: the two are indistinguishable to a caller, and only one of them means the file was
// empty. Callers digesting for a receipt must treat the error as "nothing to attest to" rather
// than hashing "".
func (m *Magus) FileAt(ctx context.Context, rev, path string) (string, error) {
	res, err := vcs.Resolve(ctx, m.ws.Root, "", m.ws.VCSOptions)
	if err != nil || res.VCS == nil {
		return "", fmt.Errorf("%w: %w",
			types.DiagnosticErrorf(types.VCSCapabilityMissing,
				"this workspace has version control disabled, so there is no revision to read %s at", path),
			types.ErrVCSUnsupported)
	}
	return res.VCS.ReadRevisionFile(ctx, m.ws.Root, rev, path)
}

// ReviewOrigin reports the branch this tree is on and the remote it would be pushed to, for a
// caller asking a provider which review is open.
//
// Never an error. A workspace with no VCS, a backend that cannot name a remote, a detached
// HEAD: all of them yield an empty field, and every one is an ordinary state of a tree rather
// than a failure. The caller's next question ("is a review open?") has the same answer for
// all of them, so making this fail would only move a branch nobody needs up a layer.
//
// The remote is read through the RemoteReporter capability rather than by shelling a git
// command, so it works on every backend that answers and degrades to empty on the ones that
// cannot.
func (m *Magus) ReviewOrigin(ctx context.Context) difftypes.ReviewOrigin {
	res, err := vcs.Resolve(ctx, m.ws.Root, "", m.ws.VCSOptions)
	if err != nil || res.VCS == nil {
		return difftypes.ReviewOrigin{}
	}
	return m.resolveReviewOrigin(ctx, res.VCS)
}

func (m *Magus) resolveReviewOrigin(ctx context.Context, driver types.VCSDriver) difftypes.ReviewOrigin {
	var out difftypes.ReviewOrigin
	if ref, err := driver.Ref(ctx, m.ws.Root); err == nil {
		out.Branch = ref
	}
	if remote, err := driver.RemoteURL(ctx, m.ws.Root, ""); err == nil {
		out.Remote = remote
	}
	return out
}

// releaseStage is the stage of the workspace's newest release tag, or the zero (unknown)
// stage when there is no VCS or no tag to read.
func (m *Magus) releaseStage(ctx context.Context) release.Stage {
	res, err := vcs.Resolve(ctx, m.ws.Root, "", m.ws.VCSOptions)
	if err != nil || res.VCS == nil {
		return release.Stage{}
	}
	return releaseStage(ctx, res.VCS, m.ws.Root)
}

// releaseStage treats a driver that cannot list tags as one with none: the stage is
// then unknown, which a reader must not mistake for pre-1.0.
func releaseStage(ctx context.Context, driver types.VCSDriver, root string) release.Stage {
	tags, err := driver.Tags(ctx, root, "")
	if err != nil {
		return release.Stage{}
	}
	return types.NewestReleaseStage(tags)
}

// untrackedPatch synthesizes a unified patch for files the VCS does not track yet: every line
// is an addition against /dev/null, which is exactly how git renders a new file.
//
// Untracked paths are derived from two capabilities the backends already expose rather than
// by parsing status output (DirtyFiles lists everything dirty, TrackedFiles says which of
// those the VCS knows), so this stays backend-agnostic instead of learning git's porcelain
// column format.
func (m *Magus) untrackedPatch(ctx context.Context, driver types.VCSDriver, paths []string) (string, error) {
	lines, err := driver.DirtyFiles(ctx, m.ws.Root, paths)
	if err != nil || len(lines) == 0 {
		return "", err
	}
	dirty := make([]string, 0, len(lines))
	for _, l := range lines {
		if p := statusLinePath(l); p != "" {
			dirty = append(dirty, p)
		}
	}
	if len(dirty) == 0 {
		return "", nil
	}
	known, err := driver.TrackedFiles(ctx, m.ws.Root, dirty)
	if err != nil {
		return "", err
	}
	isTracked := make(map[string]bool, len(known))
	for _, p := range known {
		isTracked[p] = true
	}

	var b strings.Builder
	for _, p := range dirty {
		if isTracked[p] {
			continue
		}
		body, rerr := os.ReadFile(filepath.Join(m.ws.Root, p))
		if rerr != nil {
			continue // unreadable or already gone; see the note in WorkingDiff
		}
		if bytes.IndexByte(body, 0) >= 0 {
			// A binary file gets git's own marker rather than a wall of mojibake.
			fmt.Fprintf(&b, "diff --git a/%s b/%s\nnew file mode 100644\nBinary files /dev/null and b/%s differ\n", p, p, p)
			continue
		}
		content := strings.TrimSuffix(string(body), "\n")
		added := strings.Split(content, "\n")
		fmt.Fprintf(&b, "diff --git a/%s b/%s\nnew file mode 100644\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@\n", p, p, p, len(added))
		for _, line := range added {
			fmt.Fprintf(&b, "+%s\n", line)
		}
	}
	return b.String(), nil
}

// statusLinePath strips a backend's status columns off one dirty-file line.
//
// Every backend prints "<status> <path>" with the status first and no spaces in it (git
// porcelain "?? a/b.go", hg "? a/b.go", jj "A a/b.go"), so splitting on the last run of
// leading non-space plus space recovers the path without knowing which backend wrote it. A
// rename arrow ("R old -> new") keeps the NEW name, which is the file that exists on disk.
func statusLinePath(line string) string {
	s := strings.TrimSpace(line)
	if s == "" {
		return ""
	}
	if i := strings.Index(s, " -> "); i >= 0 {
		return strings.TrimSpace(s[i+4:])
	}
	i := strings.IndexByte(s, ' ')
	if i < 0 {
		return s // no status column at all; the whole line is the path
	}
	return strings.TrimSpace(s[i+1:])
}

// Diff annotates a changed-path set with what the workspace already knows about each file:
// whether it is generated, which project owns it, how widely its changed symbols are
// referenced, and what coverage was observed on it.
//
// Each changed function also carries a change risk check.
//
// It is a JOIN, not a computation. Every input already exists: ClassifyFiles reads the same
// declared globs `magus describe file` reads, and impact.Compute/Enrich are what `magus
// affected --impact` prints. Assembling them here rather than in the console keeps one
// definition of review order (types.Diff.SortForReading), so a Buzz advisor writing a
// pull-request comment ranks files the same way the console scrolls them.
//
// EVERY overlay is best-effort and degrades to a Note rather than an error. A workspace with
// no symbol index still gets roles and ownership, which is most of the value; failing the
// whole review because coverage was never run would make the useful part unreachable. A
// reader must be able to tell "nothing depends on this" from "nothing was measured", which is
// what Notes is for.
func (m *Magus) Diff(ctx context.Context, paths []string) (difftypes.Diff, error) {
	return m.DiffWith(ctx, paths, difftypes.Options{})
}

func (m *Magus) diff(ctx context.Context, paths []string, cfg diffConfig) (difftypes.Diff, error) {
	out := difftypes.Diff{Base: "working"}

	entries, err := m.ClassifyFiles(ctx, paths)
	if err != nil {
		return difftypes.Diff{}, err
	}
	byPath := make(map[string]*difftypes.File, len(entries))
	out.Files = make([]difftypes.File, 0, len(entries))
	for _, e := range entries {
		out.Files = append(out.Files, difftypes.File{
			Path: e.Path, Project: e.Project, Role: e.Role, Hint: e.Hint,
		})
	}
	for i := range out.Files {
		byPath[out.Files[i].Path] = &out.Files[i]
	}

	// The blast radius and the symbol/coverage overlays. Computed from the SAME path set
	// rather than from a fresh VCS diff, so the annotations describe exactly the files the
	// caller is reviewing: re-diffing here would race an edit made since the patch was read
	// and annotate a file the reader cannot see.
	res, ierr := impact.ComputeFromPaths(ctx, m, paths)
	if ierr != nil {
		// Every overlay is best-effort and degrades to a Note. Roles and ownership are most
		// of the value and are already computed; failing the whole review because a blast
		// radius could not be walked would make the useful part unreachable, and the Note is
		// what keeps the absence visible rather than silent.
		out.Notes = append(out.Notes, "blast radius unavailable: "+ierr.Error())
		out.ConformanceError = &types.Diagnostic{
			Message: "the conformance checks could not run: the blast radius could not be computed: " + ierr.Error(),
		}
		out.SortForReading()
		return out, nil //nolint:nilerr // reported as a Note, see above
	}
	// Before the graph loads, so the symbols it merges describe the tree under review.
	var touched []string
	for _, f := range out.Files {
		if f.Project != "" && !slices.Contains(touched, f.Project) {
			touched = append(touched, f.Project)
		}
	}
	freshErr := m.freshenSymbolIndexes(ctx, touched, nil)
	out.Uncovered = uncoveredProjects(out.Files, m.symbolCapableIn(touched))
	graph, gerr := m.knowledgeGraph(ctx, types.GraphRequest{Symbols: types.AllSymbols})
	// indexed is the real question, and it is NOT "did a graph load". A graph loads fine with
	// no symbol shards in it, so gating on a non-nil graph reports every file's reach as a
	// measured zero on exactly the workspaces that have no index, which is the collapse the
	// nil is there to prevent. HasSymbols is the same predicate impact.Enrich gates its own
	// overlays on, so the ranking and the overlays can never disagree about whether anyone
	// looked.
	indexed := false
	if gerr == nil {
		store := impact.GraphStore(graph)
		indexed = store.HasSymbols()
		impact.Enrich(res, store)
	} else {
		out.Notes = append(out.Notes,
			"changed-symbol reach and coverage skipped (no symbol index loaded): "+gerr.Error())
	}
	out.Notes = append(out.Notes, res.Notes...)
	// SeedProjects is documented as "the ones the author actually edited", so a project whose
	// only changed file is a declared output does not belong in it: the whole premise of the
	// fold is that a regenerated file is a machine's restatement, not an edit. Counting it
	// has one line folding files and un-folding projects in the same breath: measured, a
	// background regeneration moves "3 projects edited" to 6 while the read list stays
	// byte-identical.
	//
	// AffectedProjects deliberately keeps the FULL closure over every changed path, generated
	// included, because a regenerated output really does invalidate a downstream cache key.
	// The two numbers answer different questions (who wrote something, and what has to run),
	// so they must not be conflated.
	out.SeedProjects = authorEditedProjects(res.SeedProjects, out.Files)
	out.AffectedProjects = res.AffectedProjects

	// Visibility starts UNKNOWN everywhere and is only lowered to internal for a file the symbol
	// index actually covered. Defaulting to internal would report every unindexed file as
	// safe, which is the one wrong answer that costs something.
	for i := range out.Files {
		out.Files[i].Visibility = difftypes.VisibilityUnknown
	}
	// Reach gets a measured baseline of zero ONLY when an index was loaded; otherwise it stays
	// nil and Review.Ranked() reports that there was no ranking key. The flag is workspace-wide
	// rather than per-file because that is the granularity magus actually knows: it can tell
	// whether an index loaded, not whether this particular path was in it.
	if indexed {
		for i := range out.Files {
			zero := 0 // one pointer PER FILE: a shared one would raise every file's reach at once
			out.Files[i].Reach = &zero
		}
	}
	// Read once here rather than in conformance: which symbols count as changed depends on it.
	patch, patchErr := cfg.patch, error(nil)
	if !cfg.patchGiven {
		patch, patchErr = m.WorkingDiff(ctx, paths)
	}
	var changed map[string]touchedSymbol
	switch {
	case patchErr != nil:
		out.Notes = append(out.Notes,
			"the patch could not be read, so each changed file lists every symbol it defines rather than the ones the change touched: "+patchErr.Error())
	case graph != nil:
		changed = touchedSymbols(graph, patch, byPath)
	}
	placesByFile := map[string]map[string]hunkPlace{}
	for _, s := range res.ChangedSymbols {
		f, ok := byPath[s.File]
		if !ok {
			continue
		}
		// The index covered this file whether or not the patch touched a symbol in it.
		if f.Visibility == difftypes.VisibilityUnknown {
			f.Visibility = difftypes.VisibilityInternal
		}
		// A package symbol is defined by every file of its package and referenced by every
		// importer, so it would set every file's reach and changes nothing a caller sees.
		t, hit := changed[s.Symbol]
		if namespaceSymbol(s.Symbol, "") || (changed != nil && !hit) {
			continue
		}
		sym := difftypes.Symbol{ID: s.Symbol, Label: s.Label, RefCount: s.RefCount, FileCount: s.FileCount}
		if t.change != "" {
			sym.Change, sym.Qualified, sym.Signature = t.change, qualifiedName(s.Symbol, s.Label), t.signature
		}
		sym.PublicBeyondWorkspace = exportedFromModule(s.File, s.Label, s.Symbol)
		if graph != nil {
			sym.PublicTo, sym.PublicFileCount = m.externalReferents(graph, s.Symbol, f.Project)
		}
		if listedDiffSymbol(sym, t.kind) {
			f.Symbols = append(f.Symbols, sym)
			if len(t.place.hunks) > 0 {
				if placesByFile[f.Path] == nil {
					placesByFile[f.Path] = map[string]hunkPlace{}
				}
				placesByFile[f.Path][sym.ID] = t.place
			}
		}
		// Reach is the WIDEST file count among the file's changed symbols, not their sum: a
		// file is as dangerous as its most-depended-on export, and summing would rank a file
		// with many narrow symbols above one with a single load-bearing API.
		if s.FileCount > f.ReachOr(-1) {
			n := s.FileCount // a fresh pointer, never a write through the shared baseline
			f.Reach = &n
		}
		// One symbol crossing a project boundary makes the whole file public: a
		// reviewer needs to know the file contains something a consumer can see, and burying
		// that because its neighbors are internal is how the signal gets missed.
		if len(sym.PublicTo) > 0 || sym.PublicBeyondWorkspace {
			f.Visibility = difftypes.VisibilityPublic
		}
	}
	// scip-go indexes only the files that build for the host's GOOS, GOARCH and default
	// tags, in the projects it reaches, so a file under another build tag defines nothing in
	// the graph; its declarations come from its own syntax instead.
	if patchErr == nil {
		defined := map[string]bool{}
		for _, s := range res.ChangedSymbols {
			defined[s.File] = true
		}
		byHunk, pf := impact.ChangedLinesByHunk(patch), readPatchFacts(patch)
		for i := range out.Files {
			f := &out.Files[i]
			if defined[f.Path] || !strings.HasSuffix(f.Path, ".go") {
				continue
			}
			hunks := byHunk[f.Path]
			syms, perHunk := parsedGoSymbols(m.ws.Root, f.Path, hunks, pf)
			f.Symbols = append(f.Symbols, syms...)
			// Top-level declarations never nest, so no start or extent is needed to order them.
			for j, hunkSyms := range perHunk {
				for _, s := range hunkSyms {
					if placesByFile[f.Path] == nil {
						placesByFile[f.Path] = map[string]hunkPlace{}
					}
					p := placesByFile[f.Path][s.ID]
					p.hunks = append(p.hunks, hunks[j].Index)
					placesByFile[f.Path][s.ID] = p
				}
			}
		}
	}
	for _, c := range res.ChangedFileCoverage {
		if f, ok := byPath[c.File]; ok {
			cov := c.Coverage
			f.Coverage = &cov
		}
	}
	in := conformanceInput{patch: patch}
	if cfg.baseline != nil {
		if indexed {
			in.changes, in.removed, in.base = attachAPIDelta(&out, byPath, graph, cfg, m.externalReferents)
			if out.API != nil {
				out.API.Stage = m.releaseStage(ctx)
			}
		} else {
			out.Notes = append(out.Notes, "API delta skipped: no symbol index loaded for this tree, so nothing could be compared against "+cfg.baselineLabel)
		}
	}
	switch {
	case freshErr != nil:
		d := toDiagnostic(freshErr)
		out.ConformanceError = &d
	case !indexed && len(m.symbolCapableIn(touched)) > 0:
		d := toDiagnostic(types.DiagnosticErrorf(types.SymbolIndexNotCurrent,
			"no symbol index loaded for %s; run `magus graph build`",
			strings.Join(m.symbolCapableIn(touched), ", ")).WithWhy(conformanceSkippedWhy))
		out.ConformanceError = &d
	case indexed:
		m.conformance(ctx, &out, byPath, graph, cfg, in, patchErr)
	}
	if indexed {
		m.attachChangeRisk(&out, byPath, graph, in.changes)
		attachPublicThrough(out.Files, newCallGraph(graph, m.projectOwner()))
	}
	if patchErr == nil {
		attachHunks(out.Files, patch, placesByFile)
		if !cfg.skipOrder {
			m.attachRisk(ctx, &out, cfg.riskBase, patch)
			m.attachOrder(ctx, &out, graph, patch, m.orderSkip(ctx, touched, freshErr, indexed))
		}
	}

	out.SortForReading()
	return out, nil
}

// touchedSymbol is what a patch says about one symbol whose lines it changed. kind is the
// symbol's SCIP kind.
type touchedSymbol struct {
	change    string
	signature string
	kind      string
	place     hunkPlace
}

// listedDiffSymbol reports whether a changed file lists sym. touchedKind is the SCIP kind of
// a symbol the patch touched, "" for one it did not.
//
// SCIP indexes every binding, so a changed function brings its parameters and temporaries
// (`signal0`, `headers1`, `body0`), roughly two thirds of the payload on a real file. A
// symbol nothing references that leaves neither the project nor the module cannot change
// how anyone reads the diff, unless the patch touched it and it is a declaration: a changed
// test function has no referents and is still the declaration a reviewer and a split plan
// need named. A newly added export has no referents yet and is kept by its exposure.
func listedDiffSymbol(sym difftypes.Symbol, touchedKind string) bool {
	return sym.RefCount > 0 || sym.FileCount > 0 || sym.PublicBeyondWorkspace || len(sym.PublicTo) > 0 ||
		declarationKinds[touchedKind]
}

// declarationKinds are the SCIP kinds of what a reader edits as a declaration. Fields,
// parameters and the UnspecifiedKind an object-literal property gets are left out.
var declarationKinds = map[string]bool{
	"Class": true, "Constant": true, "Constructor": true, "Enum": true, "Function": true,
	"Interface": true, "Macro": true, "Method": true, "Struct": true, "Trait": true,
	"Type": true, "TypeAlias": true, "Variable": true,
}

// touchedSymbols reads which symbols the reviewed files define on lines the patch changed, and
// what it did to each, from the head graph's definition ranges. Package and namespace symbols
// are never touched.
func touchedSymbols(head *knowledge.Graph, patch string, byPath map[string]*difftypes.File) map[string]touchedSymbol {
	lines := impact.ChangedLinesByHunk(patch)
	pf := readPatchFacts(patch)
	defs := definedSymbols(head.Nodes())
	spans := map[string][]impact.Span{}
	for id, def := range defs {
		if _, ok := byPath[def.path]; !ok || namespaceSymbol(id, def.node.Attrs[attrSymbolKind]) {
			continue
		}
		end, _ := strconv.Atoi(def.node.Attrs[attrDefEndLine])
		spans[def.path] = append(spans[def.path], impact.Span{ID: id, Start: sourceLine(def.node.Source), End: end})
	}
	out := map[string]touchedSymbol{}
	for path, ss := range spans {
		// File-local, so a short name one other file also removed does not read as re-signed.
		removed := strings.Join(pf.removed[path], "\n")
		spanOf := map[string]impact.Span{}
		for _, s := range ss {
			spanOf[s.ID] = s
		}
		for id, hunks := range impact.TouchedByHunk(ss, lines[path]) {
			place := hunkPlace{hunks: hunks}
			if s := spanOf[id]; s.End > 0 {
				place.start, place.extent = s.Start, s.End-s.Start+1
			}
			def := defs[id]
			change := difftypes.ChangeBody
			if _, added := pf.added[path][sourceLine(def.node.Source)]; added {
				change = difftypes.ChangeAdded
				if knowledge.IndexIdentifier(removed, def.node.Label) >= 0 {
					change = difftypes.ChangeSignature
				}
			}
			out[id] = touchedSymbol{change: change, signature: def.node.Attrs[knowledge.AttrSignature], kind: def.node.Attrs[attrSymbolKind], place: place}
		}
	}
	return out
}

// The symbol attrs the knowledge graph writes and keeps unexported.
const (
	attrDefEndLine = "def_end_line"
	attrSymbolKind = "symbol_kind"
	attrNamespace  = "namespace"
)

// namespaceSymbol reports whether a symbol is a package or namespace: its SCIP kind says so, or
// its ID ends in a namespace descriptor, which SCIP spells with a trailing slash in every
// language.
func namespaceSymbol(id, kind string) bool {
	return kind == "Package" || kind == "Namespace" || strings.HasSuffix(id, "/")
}

// attachPublicThrough sets PublicThrough on every listed symbol.
func attachPublicThrough(files []difftypes.File, g impact.CallGraph) {
	for i := range files {
		for j := range files[i].Symbols {
			files[i].Symbols[j].PublicThrough = impact.PublicThrough(g, files[i].Symbols[j].ID)
		}
	}
}

// callGraph is [impact.CallGraph] over a knowledge graph's SCIP calls, defines and references
// edges.
type callGraph struct {
	g       *knowledge.Graph
	owner   func(path string) string
	symbols map[string]types.KnowledgeNode
	callers map[string][]string
	// namespaces are the namespaces each file defines a symbol in.
	namespaces map[string][]string
}

func newCallGraph(g *knowledge.Graph, owner func(string) string) callGraph {
	cg := callGraph{
		g: g, owner: owner, symbols: map[string]types.KnowledgeNode{},
		callers: map[string][]string{}, namespaces: map[string][]string{},
	}
	for _, n := range g.Nodes() {
		if n.Kind == types.KindSymbol {
			cg.symbols[n.ID] = n
		}
	}
	for _, e := range g.Edges() {
		switch e.Relation {
		case types.RelationCalls:
			if _, ok := cg.symbols[e.Source]; ok {
				cg.callers[e.Target] = append(cg.callers[e.Target], e.Source)
			}
		case types.RelationDefines:
			ns := cg.symbols[e.Target].Attrs[attrNamespace]
			file := strings.TrimPrefix(e.Source, types.KindFile+":")
			if ns != "" && !slices.Contains(cg.namespaces[file], ns) {
				cg.namespaces[file] = append(cg.namespaces[file], ns)
			}
		case types.RelationAnnotates, types.RelationAuthored, types.RelationCoChanges, types.RelationConsumes, types.RelationContains, types.RelationDependsOn, types.RelationDepicts, types.RelationDocuments, types.RelationEmits, types.RelationImplements, types.RelationImports, types.RelationOwns, types.RelationProduces, types.RelationRationaleFor, types.RelationReferences, types.RelationSplits, types.RelationUses:
		}
	}
	for _, c := range cg.callers {
		slices.Sort(c)
	}
	return cg
}

func (c callGraph) Callers(id string) []string { return c.callers[id] }

func (c callGraph) Qualified(id string) string { return qualifiedName(id, c.symbols[id].Label) }

// Boundary reports a file of another project before a file of another namespace, because the
// project is the wider of the two. A referencing file that defines no symbol says nothing
// about its namespace and is not counted.
func (c callGraph) Boundary(id string) string {
	n, ok := c.symbols[id]
	if !ok {
		return ""
	}
	refs, ok := c.g.Refs(id)
	if !ok {
		return ""
	}
	path := n.Source
	if i := strings.LastIndexByte(path, ':'); i >= 0 {
		path = path[:i]
	}
	owner, ns := c.owner(path), n.Attrs[attrNamespace]
	out := ""
	for _, site := range refs.Refs {
		if p := c.owner(site.File); p != "" && p != owner {
			return difftypes.BoundaryProject
		}
		if theirs := c.namespaces[site.File]; ns != "" && len(theirs) > 0 && !slices.Contains(theirs, ns) {
			out = difftypes.BoundaryPackage
		}
	}
	return out
}

// conformance runs the conformance checks for diff. Whatever keeps them from running is set as
// out.ConformanceError, in place of findings; a weaker input they fall back to is a Note.
func (m *Magus) conformance(ctx context.Context, out *difftypes.Diff, byPath map[string]*difftypes.File,
	graph *knowledge.Graph, cfg diffConfig, in conformanceInput, patchErr error,
) {
	fail := func(msg string, err error) {
		d := types.Diagnostic{Message: fmt.Sprintf("the conformance checks could not run: %s: %s", msg, err.Error())}
		out.ConformanceError = &d
	}
	if in.changes == nil {
		if cfg.baseline != nil {
			out.Notes = append(out.Notes, "conformance: the baseline could not be compared, so what the change adds was read from its patch, which cannot tell a re-signed symbol from an unchanged one")
		}
		if patchErr != nil {
			fail("the working tree's patch could not be read", patchErr)
			return
		}
	}
	generated, err := m.generatedFiles(ctx, graph)
	if err != nil {
		fail("generated files could not be classified", err)
		return
	}
	in.generated = generated
	in.read = func(path string) (string, bool) {
		b, err := os.ReadFile(filepath.Join(m.ws.Root, filepath.FromSlash(path)))
		return string(b), err == nil
	}
	conformance, err := diffConformance(m.cfg.Knowledge.Conformance.Options(), cfg, generated)
	if err != nil {
		fail("knowledge.conformance could not be read", err)
		return
	}
	in.conformance = conformance
	attachConformance(byPath, graph, in)
}

// authorEditedProjects narrows a seed set to the projects a PERSON changed something in.
//
// A seed whose every changed file is a declared output was not edited; a target rewrote it.
// Keeping it made "N projects edited" count projects with nothing to read, which is
// indefensible in the same sentence that folds those files away. A seed with no files at all
// in the review is kept: that means the review does not know the file's project rather than
// that the project was untouched, and dropping it would silently shrink the count on the
// strength of an absence.
func authorEditedProjects(seeds []string, files []difftypes.File) []string {
	authored := make(map[string]bool, len(seeds))
	known := make(map[string]bool, len(seeds))
	for _, f := range files {
		if f.Project == "" {
			continue
		}
		known[f.Project] = true
		if !f.Generated() {
			authored[f.Project] = true
		}
	}
	out := make([]string, 0, len(seeds))
	for _, s := range seeds {
		if authored[s] || !known[s] {
			out = append(out, s)
		}
	}
	return out
}

// exportedFromModule reports whether a symbol defined at path with the given label and
// symbol ID is reachable from OUTSIDE the module: the boundary a semver bump is actually
// about.
//
// It is deliberately per-language and deliberately narrow. Go is the only language answered
// here because Go states export in the language itself (an initial capital) and states
// unreachability in the path (an `internal/` segment the toolchain enforces), so the answer
// is a fact rather than a heuristic. Every other language returns false, which reads as "not
// known to be module API" and never as "internal": the caller keeps PublicTo, which
// is language-neutral, and the answer stays honest about what was not checked.
//
// Adding a language here needs the same standard: a rule the toolchain ENFORCES, not a
// convention it merely encourages. TypeScript's `export` keyword does not qualify, because
// what a package actually publishes is decided by its entry points and its `exports` map,
// which this signature cannot see.
func exportedFromModule(path, label, id string) bool {
	if !strings.HasSuffix(path, ".go") || label == "" {
		return false
	}
	// `internal/` anywhere in the path makes the package unimportable outside the module,
	// whatever the symbol's case. Checked on segments so a directory merely CONTAINING the
	// word (say "internals/") is not mistaken for the enforced one.
	for _, seg := range strings.Split(path, "/") {
		if seg == "internal" {
			return false
		}
	}
	// A test file exports nothing a consumer can import.
	if strings.HasSuffix(path, "_test.go") {
		return false
	}
	// The ID names the symbol's enclosing declarations too, and Go exports a method or field
	// only through an exported type.
	if exported, ok := goDescriptorsExported(id); ok {
		return exported
	}
	r := rune(label[0])
	return r >= 'A' && r <= 'Z'
}

// externalReferents reports which OTHER projects reference symbolID, and how many of its
// referencing files sit outside owner. It is the semver-relevant half of the review: a symbol
// used only inside its own project cannot break a consumer the workspace does not also
// rebuild, and one used across a boundary can.
//
// Ownership is by directory containment, longest project path first, which is the same rule
// ClassifyFiles uses, so a file in a nested project is attributed to the nested one rather
// than to the root, and a nested project consuming its parent's symbol reads as external.
//
// A file owned by nothing is NOT counted as external. It affects no target and rebuilds
// nothing, so calling it a downstream consumer would inflate the count with paths that
// cannot break.
func (m *Magus) externalReferents(g *knowledge.Graph, symbolID, owner string) ([]string, int) {
	refs, ok := g.Refs(symbolID)
	if !ok {
		return nil, 0
	}
	projectOf := m.projectOwner()

	seen := map[string]bool{}
	external := 0
	for _, site := range refs.Refs {
		proj := projectOf(site.File)
		if proj == "" || proj == owner {
			continue
		}
		external++
		seen[proj] = true
	}
	projects := make([]string, 0, len(seen))
	for p := range seen {
		projects = append(projects, p)
	}
	slices.Sort(projects)
	return projects, external
}

// projectOwner returns a lookup from a workspace-relative path to the project owning it, by
// directory containment with the longest project path first, or "" when none does.
func (m *Magus) projectOwner() func(path string) string {
	owners := slices.Clone(m.ws.All())
	slices.SortFunc(owners, func(a, b *types.Project) int {
		if c := cmp.Compare(len(b.Path), len(a.Path)); c != 0 {
			return c
		}
		return cmp.Compare(a.Path, b.Path)
	})
	return func(path string) string {
		for _, p := range owners {
			if p.Path == "." || strings.HasPrefix(path, p.Path+"/") {
				return p.Path
			}
		}
		return ""
	}
}

func (m *Magus) Where(dir string) (*types.Project, bool) {
	return project.Where(m.ws, dir)
}

// BaseLastPassed is the base ref that means "the commit this branch last completed a
// fully passing run at", read from the run history rather than from the VCS. Every
// entry point that takes a base ref accepts it.
// `--base last-passed` and magus\change().affected() reach one resolution.
const BaseLastPassed = "last-passed"

// Affected computes projects touched by VCS changes since base.
//
// Files that seeded a project by directory containment while it declares none of them
// come back on [types.AffectedResult.UndeclaredBySeed]; reporting them (MGS1028) is the
// caller's, because this is a library call and its caller owns whatever stream a person
// is reading. The CLI reports it in cmd/magus/affected.go.
func (m *Magus) Affected(ctx context.Context, base string) (*types.AffectedResult, error) {
	base, err := m.resolveLastPassed(ctx, base)
	if err != nil {
		return nil, err
	}
	return project.Affected(ctx, m.ws, base)
}

// resolveLastPassed translates [BaseLastPassed] into the commit the current branch last
// passed at, and passes any other base through untouched.
//
// It resolves HERE, not in vcs.Resolve: the answer is the run history.
// Every affected computation goes through Affected.
// So one resolution covers the CLI, the planner and change().affected.
//
// The fallback when nothing was recorded is the PARENT of HEAD, announced. It is not the
// configured default: on the branch that builds itself the default base is that same
// branch, so falling back to it compares a commit against itself, reports nothing
// affected, and runs nothing: a gate that passes having checked nothing. Diffing one
// commit is the wrong answer only when a preceding run failed, which is loud here rather
// than silent.
func (m *Magus) resolveLastPassed(ctx context.Context, base string) (string, error) {
	// Resolve FIRST and test the winner, rather than testing the argument. The sentinel
	// can arrive from --base, MAGUS_VCS_BASE_REF, magus.yaml, or a per-VCS env var, and
	// vcs.Resolve is what knows the precedence between them. Asking it who won means the
	// sentinel works from every source without this function restating that order, and
	// without a caller who set the env var getting `git diff last-passed`.
	res, err := vcs.Resolve(ctx, m.ws.Root, base, m.ws.VCSOptions)
	if err != nil {
		return "", err
	}
	if res.Base != BaseLastPassed {
		return base, nil
	}
	return m.lastPassedBase(ctx, res)
}

func (m *Magus) lastPassedBase(ctx context.Context, res types.VCSResolution) (string, error) {
	// Refused, not silently downgraded. With the run log off there is nothing to read,
	// and every fallback available here is a base that gates less than the caller asked
	// for, which is the failure this base ref exists to prevent. Naming the switch that
	// caused it beats a warning nobody reads under a green check.
	if !m.cfg.CI.RecordRuns {
		return "", fmt.Errorf("base %q needs the run log, and ci.record_runs is off, set it true or pass an explicit --base", BaseLastPassed)
	}
	if res.VCS == nil || res.Source == types.VCSSourceDisabled {
		return "", fmt.Errorf("base %q needs a VCS to resolve against, and none is active", BaseLastPassed)
	}
	ref, err := res.VCS.Ref(ctx, m.ws.Root)
	if err != nil {
		return "", fmt.Errorf("base %q: read %s metadata: %w", BaseLastPassed, res.Name, err)
	}

	var hist forecast.History
	if err := hist.Load(ctx, m.cfg.HistoryPath); err != nil {
		return "", fmt.Errorf("base %q: %w", BaseLastPassed, err)
	}
	if commit, ok := hist.PassedCommit(ref, ""); ok {
		slog.With(attr.Component("affected")).DebugContext(ctx, "base resolved from run history",
			slog.String("ref", ref), slog.String("commit", commit))
		return commit, nil
	}

	parent := res.VCS.ParentRef()
	slog.With(attr.Component("affected")).WarnContext(ctx, "no passing run recorded for this ref; diffing its parent commit instead",
		slog.String("ref", ref),
		slog.String("base", parent),
		slog.String("history_path", m.cfg.HistoryPath),
		slog.String("consequence", "anything merged by a run that did not pass is NOT in this diff"))
	return parent, nil
}

// AffectedFromPaths computes the affected set from an explicit file list. Undeclared
// seeding files ride [types.AffectedResult.UndeclaredBySeed], the same as [Magus.Affected];
// see it for who reports them.
func (m *Magus) AffectedFromPaths(ctx context.Context, paths []string) (*types.AffectedResult, error) {
	return project.AffectedFromPaths(ctx, m.ws, paths)
}

func (m *Magus) limiter() *budget.Limiter {
	m.limOnce.Do(func() {
		n := m.cfg.Concurrency
		if n <= 0 {
			n = cache.ProfileConcurrency(m.cfg.ConcurrencyProfile)
		}
		// Announced, never silent: a run quietly narrower than asked for is as hard to
		// attribute as one that thrashes. Said once, at the moment it takes effect.
		if clamped, was := cache.ClampConcurrency(n); was {
			slog.With(attr.Component("magus")).WarnContext(context.Background(), "concurrency capped to this machine",
				slog.Int("requested", n), slog.Int("running_with", clamped),
				slog.Int("cpus", cache.MachineCeiling()))
			n = clamped
		}
		m.lim = cache.NewLimiter(n, budget.WithPoolEvents(m.poolEvents))
	})
	return m.lim
}

// recordPoolEvent records one change to the limiter's slots into telemetry and the
// slot-wait meter, once Open has finished: the limiter exists before m.tel does, and a
// slot taken while the magusfile loads is not a run's.
func (m *Magus) recordPoolEvent(ctx context.Context, ev budget.PoolEvent) {
	if !m.poolTelemetry.Load() {
		return
	}
	if ev.Queued != 0 {
		m.tel.RecordPoolSlots(ctx, observability.PoolQueued, int64(ev.Queued))
		m.slotWaits.Add(ev.Queued)
	}
	if ev.Running > 0 {
		m.tel.RecordPoolWait(ctx, ev.Wait.Seconds())
	}
	if ev.Running != 0 {
		m.tel.RecordPoolSlots(ctx, observability.PoolRunning, int64(ev.Running))
	}
}

// buzzPoolRegistry returns the shared Buzz session pool registry.
// The semaphore is derived from context at execution time (the workspace
// limiter is stored in ctx by the RunAll scheduler), so individual pools
// in the registry do not hold their own semaphore.
func (m *Magus) buzzPoolRegistry() *buzz.PoolRegistry {
	m.buzzPoolOnce.Do(func() {
		lim := m.limiter()
		getSem := func(ctx context.Context) buzz.Semaphore {
			l := cache.LimiterFromContext(ctx)
			if l == nil {
				return nil
			}
			return poolSlots{l}
		}
		m.buzzPoolReg = buzz.NewPoolRegistry(getSem, lim.Capacity())
	})
	return m.buzzPoolReg
}

// poolSlots is the Buzz pool's view of the workspace limiter. A pooled target's body runs
// under the same slot mark a cache step's does, so an install or a child magus it starts
// sees the slot the body holds and yields it rather than queueing behind it.
type poolSlots struct{ lim *budget.Limiter }

func (s poolSlots) Acquire(ctx context.Context, name string) (context.Context, func(), error) {
	return s.lim.Admit(ctx, name)
}

func (s poolSlots) Yield(ctx context.Context, fn func(context.Context) error) error {
	if !budget.SlotHeld(ctx) {
		return fn(ctx)
	}
	return s.lim.Yield(ctx, func() error { return fn(budget.WithoutSlotHeld(ctx)) })
}

// Close releases workspace resources (VM pools, the sessions the guard's function
// rules run on, telemetry); cache and limiter are caller-owned. A provider built by Open is shut down here so its spans/metrics
// flush rather than being lost on exit. An injected provider (workspace.WithTelemetryProvider) is
// left running: it is shared across every workspace the server holds (and the
// bridge Magus), so one workspace's eviction must not stop telemetry for the
// rest; the server itself owns and shuts down that provider.
func (m *Magus) Close() error {
	var errs []error
	if m.tel != nil && m.injectedTel == nil {
		if err := m.tel.Shutdown(context.Background()); err != nil {
			errs = append(errs, fmt.Errorf("magus: shut down telemetry provider: %w", err))
		}
	}
	if m.buzzPoolReg != nil {
		if err := m.buzzPoolReg.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if m.wsReg != nil {
		workspace.UnbindRegistry(m)
		if err := m.wsReg.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if err := m.closeBroker(); err != nil {
		errs = append(errs, fmt.Errorf("hang up the broker: %w", err))
	}
	return errors.Join(errs...)
}

func (m *Magus) volatilityConfig() volatility.Config {
	return volatility.Config{
		Enabled:          m.cfg.Volatility.Enabled,
		BootstrapSamples: m.cfg.Volatility.BootstrapSamples,
		MinSamples:       m.cfg.Volatility.MinSamples,
		Threshold:        m.cfg.Volatility.Threshold,
		Annotate:         m.cfg.Volatility.AnnotateGHA,
	}
}

// baseStep returns the cache.Step for p; always includes magusfiles so edits produce a miss.
func (m *Magus) baseStep(p *types.Project) cache.Step {
	sources := make([]types.Glob, 0, len(p.Sources))
	for _, glob := range p.Sources {
		sources = append(sources, glob.Root(p.Path))
	}
	sources = append(sources, magusfileGlobs(p.Path)...)
	if p.Path != "." {
		sources = append(sources, magusfileGlobs(".")...)
	}

	// Union the non-source dirs every resolved spell declares (vendor, node_modules,
	// __pycache__, ...) so the source walk prunes them per-project instead of the cache
	// hardcoding language-specific names. Unioning ALL the project's spells (not just
	// one target's) keeps a polyglot project from descending into a sibling ecosystem's
	// build tree. A name project.IgnoreDirs already covers adds nothing here; the union
	// earns its keep for spells beyond the core defaults, including local ones.
	var ignoreDirs []string
	for _, sp := range p.ResolvedSpells {
		for _, d := range sp.IgnoreDirs() {
			if !slices.Contains(ignoreDirs, d) {
				ignoreDirs = append(ignoreDirs, d)
			}
		}
	}
	return cache.Step{
		ProjectPath:     p.Path,
		Sources:         sources,
		IgnoreDirs:      ignoreDirs,
		Outputs:         baselineOutputs(p),
		WorkspaceRoot:   m.ws.Root,
		SpellDefVersion: spell.BuiltinsHash(),
		Label:           types.ProjectDisplayName(p.Path, p.Name, p.Dir),
	}
}

// baselineOutputs are the output globs p's config and bound spells declare, rooted at p.
func baselineOutputs(p *types.Project) []types.Glob {
	rooted := make([]types.Glob, 0, len(p.Outputs))
	for _, glob := range p.Outputs {
		rooted = append(rooted, glob.Root(p.Path))
	}
	return rooted
}

func magusfileGlobs(projectPath string) []types.Glob {
	names := []string{
		"magusfile.buzz",
		"magusfiles/**/*.buzz",
	}
	out := make([]types.Glob, len(names))
	for i, n := range names {
		out[i] = types.Glob{Pattern: n}.Root(projectPath)
	}
	return out
}

// ExpandPath resolves the target pattern to concrete per-project targets; empty or "/" fans out to all.
func (m *Magus) ExpandPath(t types.Target) ([]types.Target, error) {
	path := t.Path
	if path == "" || path == "/" {
		all := m.All()
		out := make([]types.Target, len(all))
		for i, p := range all {
			out[i] = types.Target{Path: p.Path, Name: t.Name}
		}
		return out, nil
	}
	if strings.HasPrefix(path, "ws:") {
		return nil, fmt.Errorf("magus: expand: unknown project %q: use \":\" for all projects", path)
	}
	if m.Get(path) == nil {
		if hint := m.suggestProjectPath(path); hint != "" {
			return nil, fmt.Errorf("magus: expand: %q, did you mean %q: %w", path, hint, types.ErrUnknownProject)
		}
		return nil, fmt.Errorf("magus: expand: %q: %w", path, types.ErrUnknownProject)
	}
	return []types.Target{{Path: path, Name: t.Name}}, nil
}

// suggestProjectPath returns the workspace project path closest to a typo'd path,
// or "" when nothing is near. It mirrors the did-you-mean the CLI gives for
// unknown subcommands and describe nouns, so a fat-fingered `magus run test aip`
// points at "api" instead of a bare "unknown project".
func (m *Magus) suggestProjectPath(path string) string {
	all := m.All()
	candidates := make([]string, 0, len(all))
	for _, p := range all {
		candidates = append(candidates, p.Path)
	}
	return hint.Nearest(path, candidates)
}

// ExpandAffected resolves targets for VCS-affected projects; falls back to all
// projects on VCS failure. fellBack is true precisely when the VCS couldn't compute
// a definitive set and every project was selected as a safety net — a typed signal
// callers can act on (e.g. annotate the plan) rather than parsing the free-text
// source string, which on the fallback path carries the underlying error message.
func (m *Magus) ExpandAffected(ctx context.Context, target string, baseRef string) (targets []types.Target, source string, fellBack bool, err error) {
	targets, source, fellBack, _, err = m.ExpandAffectedSet(ctx, target, baseRef)
	return targets, source, fellBack, err
}

// ExpandAffectedSet is [Magus.ExpandAffected] plus the result the expansion was derived
// from, for a caller that reports on the derivation as well as running it: MGS1028 rides
// [types.AffectedResult.UndeclaredBySeed], and recovering it afterwards costs a second
// VCS diff and dependency build. res is nil on the fallback path, where no set exists.
func (m *Magus) ExpandAffectedSet(ctx context.Context, target string, baseRef string) (targets []types.Target, source string, fellBack bool, res *types.AffectedResult, err error) {
	r, err := m.Affected(ctx, baseRef)
	if errors.Is(err, types.ErrAffectedFallback) {
		all, allErr := m.ExpandPath(types.Target{Name: target})
		if allErr != nil {
			return nil, "", false, nil, allErr
		}
		return all, err.Error(), true, nil, nil
	}
	if err != nil {
		return nil, "", false, nil, err
	}

	v, err := vcs.Resolve(ctx, m.ws.Root, r.Base, m.ws.VCSOptions)
	if err != nil {
		return nil, "", false, nil, err
	}
	source = fmt.Sprintf("%s diff vs %s", v.Name, r.Base)
	if v.Source == types.VCSSourceDisabled {
		source = "vcs disabled vs " + r.Base
	}

	out := make([]types.Target, len(r.Affected))
	for i, path := range r.Affected {
		out[i] = types.Target{
			Path:       path,
			Name:       target,
			Files:      r.FilesBySeed[path],
			Undeclared: r.UndeclaredBySeed[path],
		}
	}
	return out, source, false, r, nil
}

// TargetLabel returns a one-line summary of a target slice suitable for log headers.
func TargetLabel(targets []types.Target, source string) string {
	if len(targets) == 0 {
		label := "no projects"
		if source != "" {
			label += fmt.Sprintf(" (%s)", source)
		}
		return label
	}

	switch len(targets) {
	case 1:
		label := targets[0].Path
		if source != "" {
			label += fmt.Sprintf(" (%s)", source)
		}
		return label
	default:
		label := fmt.Sprintf("%d projects", len(targets))
		if source != "" {
			label += fmt.Sprintf(" (%s)", source)
		}
		return label
	}
}

// magusfileOverride returns the index of the magusfile spell when this project's
// magusfile exports target AND some other spell also provides it, else -1. Only a
// genuine collision overrides: a magusfile target no spell claims needs no precedence,
// and neither does a spell op the magusfile never mentions.
func magusfileOverride(p *types.Project, resolved []*spells.Spell, target string) int {
	if !slices.Contains(p.MagusfileTargets, target) {
		return -1
	}
	idx, contested := -1, false
	for i, s := range resolved {
		if s.Name() == types.MagusfileSpellName {
			idx = i
			continue
		}
		if slices.Contains(s.Targets(), target) {
			contested = true
		}
	}
	if idx >= 0 && contested {
		return idx
	}
	return -1
}

// forEachSpell runs fn against every spell on p. Spells run in parallel, and all run to
// completion so one failure does not mask others. When the context carries a
// [budget.Limiter] and the caller holds a slot, the fan-out yields the slot and each spell
// acquires its own, keeping total concurrent spells bounded by the workspace cap.
func forEachSpell(ctx context.Context, p *types.Project, target string, fn func(context.Context, *spells.Spell) error) error {
	resolved := p.ResolvedSpells
	if len(resolved) == 0 {
		return nil
	}
	// A magusfile target SHADOWS a spell op of the same name and runs alone. Without
	// this both ran: this repo exports go_build while the go spell provides an op
	// normalizing to the same name, so `magus run go-build` compiled the module twice
	// (once bare from the spell, once stamped from the magusfile), and the bare one was
	// waste, built with no -o, no ldflags, no trimpath. The magusfile is the workspace's
	// own definition, so it decides what the name means there.
	if only := magusfileOverride(p, resolved, target); only >= 0 {
		if err := fn(ctx, resolved[only]); err != nil {
			return spellError(p, target, types.SpellFailure{Spell: resolved[only].Name(), Err: err})
		}
		return nil
	}
	if len(resolved) == 1 {
		if err := fn(ctx, resolved[0]); err != nil {
			return spellError(p, target, types.SpellFailure{Spell: resolved[0].Name(), Err: err})
		}
		return nil
	}
	lim := cache.LimiterFromContext(ctx)
	slotHeld := lim != nil && budget.SlotHeld(ctx)
	bounded := lim != nil

	type result struct {
		name string
		err  error
	}
	results := make([]result, len(resolved))
	var wg sync.WaitGroup

	fanOut := func() {
		for i, s := range resolved {
			wg.Add(1)
			go func(i int, s *spells.Spell) {
				defer wg.Done()
				spellContext := ctx
				if bounded {
					held, release, err := lim.Admit(ctx, s.Name()+" spell")
					if err != nil {
						results[i] = result{name: s.Name(), err: err}
						return
					}
					spellContext = held
					defer release()
				}
				results[i] = result{name: s.Name(), err: fn(spellContext, s)}
			}(i, s)
		}
		wg.Wait()
	}

	if slotHeld {
		// Yield our held slot so per-spell acquisitions cannot deadlock at low budgets.
		_ = lim.Yield(ctx, func() error { fanOut(); return nil })
	} else {
		fanOut()
	}

	var failed []types.SpellFailure
	for _, r := range results {
		if r.err != nil {
			failed = append(failed, types.SpellFailure{Spell: r.name, Err: r.err})
		}
	}
	if len(failed) == 0 {
		return nil
	}
	return spellError(p, target, failed...)
}

// spellError builds the aggregate error for a target's spell failures. It exists so
// every construction site carries the project's DISPLAY label alongside its path:
// the path of a root project is ".", and a message built from it read "magus lint
// .:", where the dot lands as punctuation rather than as the project it names.
func spellError(p *types.Project, target string, failed ...types.SpellFailure) *types.SpellErrors {
	return &types.SpellErrors{
		Project:      p.Path,
		ProjectLabel: types.ProjectDisplayName(p.Path, p.Name, p.Dir),
		Target:       target,
		Failed:       failed,
	}
}

// forSpellNamed is like forEachSpell but targets only the spell whose Name
// equals name. If no matching spell is registered the call is a no-op.
func forSpellNamed(ctx context.Context, p *types.Project, target, name string, fn func(context.Context, *spells.Spell) error) error {
	for _, s := range p.ResolvedSpells {
		if s.Name() != name {
			continue
		}
		if err := fn(ctx, s); err != nil {
			return spellError(p, target, types.SpellFailure{Spell: s.Name(), Err: err})
		}
		return nil
	}
	return nil
}

// ContextWithSecrets installs this workspace's secret resolver on ctx. A run, a magusfile
// load and every facade method that reaches the remote tier install it through here: a
// backend spell reads its credential with magus\secret.read, which errors without one.
// A caller outside those paths uses it to redact against the credentials resolved so far.
//
// It hands out a CONTEXT, not the resolver. The server needs redaction on its serving
// paths (internal/trail writes MCP request and response payloads verbatim, and those are
// the largest credential-shaped thing magus persists), but nothing outside this package
// needs to read or mutate the resolver to get it.
//
// The resolver is per workspace Open, so this is only meaningful for a caller already
// bound to one workspace. A server-wide action has no workspace and therefore nothing to
// redact against, which is the honest answer rather than a gap.
//
// After load it reads through the provider the magusfiles chose; during load, through
// the built-in environment provider.
func (m *Magus) ContextWithSecrets(ctx context.Context) context.Context {
	if m == nil || m.resolver == nil {
		return ctx
	}
	return secrets.WithResolver(ctx, m.resolver)
}
