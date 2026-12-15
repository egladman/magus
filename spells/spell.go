package spells

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"sort"
	"strings"
)

// Driver is implemented by both spells (*Spell) and MCP tools.
// Metadata (markers, claims, sources) is not part of this interface.
type Driver interface {
	// Name returns the stable identifier for this spell or tool.
	Name() string
	// Invoke runs the spell or tool with the given request.
	// Implementations ignore fields they don't use.
	Invoke(ctx context.Context, req InvokeRequest) (InvokeResponse, error)
}

// InvokeRequest is the unified invocation payload for Driver.
// Execution charms (including "rw") are carried on the context, not here.
type InvokeRequest struct {
	Target string         // build target or sub-action
	Dir    string         // project directory; empty for workspace-level MCP tools
	Params map[string]any // MCP tool parameters; ignored by *Spell
}

// InvokeResponse is the unified result payload for Driver.
type InvokeResponse struct {
	Text string // human-readable output
	Data any    // structured result for MCP tools; nil for *Spell
}

// Spell teaches magus how to build/test/lint/format projects of a given language.
// Spells are interned singletons registered at init() time; all fields are unexported.
type Spell struct {
	name                string
	sources             []string
	ignoreDirs          []string
	outputs             []string
	targets             []string
	language            string         // canonical source language the spell adapts; "" when it adapts none
	languageExtensions  []string       // file extensions that ARE the language, from the Language record
	syntax              *Syntax        // declared comment and stub syntax; nil when the spell declares neither
	symbolIndexer       *SymbolIndexer // declared symbol-indexing capability; nil when the spell declares none
	coverage            *Coverage      // declared coverage profile; nil when the spell declares none
	sandbox             *Sandbox       // declared host grants for its tools; nil when the spell declares none
	scopes              *Command       // what a relinked build reads; nil when the spell declares none
	suppliedEnv         map[string]Command
	slotPolicy          *SlotPolicySource
	serviceTargets      map[string]bool // target names backed by a service op (long-running; uncacheable)
	opaque              bool
	internal            bool
	targetSources       map[string][]string
	targetCharms        map[string][]string // target name → charm names it declares (for discovery)
	targetDocs          map[string]string   // target name → handler doc comment (for describe/doctor)
	docRequiredTargets  []string            // function-handler targets doctor requires a doc comment on (local Buzz spells)
	declarationFiles    []string
	declarationDirGlobs []string
	manifests           []Manifest
	scriptRunners       []Command

	invoke      func(ctx context.Context, req InvokeRequest) (any, error)
	assetFS     fs.FS
	funcSource  string // Buzz source whose exports a provider op calls; "" for a spell with none
	serviceView func(target string) (view *ServiceView, ok bool)
	dependsOn   func(dir string) []string
	// tools is every binary this spell drives, keyed by bin; see Descriptor.Tools.
	tools map[string]Tool
	// ops is the spell's resolved ops, keyed by op name; see Descriptor.Ops. Held
	// whole rather than projected into per-question maps: the closures below already
	// captured it, and every new question about an op (which binary, what relation to
	// the world) was arriving as another parallel map to keep in step.
	ops map[string]Op
	// probe runs one tool's version argv in a project dir. Injected so the engine
	// owns process execution and this package stays free of it.
	probe func(ctx context.Context, cmd Command, dir string) (string, error)
	ready func(ctx context.Context, tool string, t Tool, dir string) error
}

// Name implements Driver.
func (s *Spell) Name() string { return s.name }

// Invoke implements Driver. A nil invoke func is a no-op. Fork-target
// spells ignore req.Params and return no Data; function-op spells (Buzz ops
// declared with "fn") receive req.Params and return their result as Data, the
// channel the remote cache provider and other Go callers read. Charms (including
// the built-in "rw") ride on ctx; a target that cares reads them via HasCharm.
func (s *Spell) Invoke(ctx context.Context, req InvokeRequest) (InvokeResponse, error) {
	if s.invoke == nil {
		return InvokeResponse{}, nil
	}
	data, err := s.invoke(ctx, req)
	return InvokeResponse{Data: data}, err
}

var _ Driver = (*Spell)(nil)

// FuncSource is a Driver backed by Buzz source: magus calls a provider op by running that
// source and calling the function it exports under the op's name.
type FuncSource interface {
	Driver
	FuncSource() string
}

// FuncSource returns the Buzz source a provider op runs, "" when the spell was built
// without [WithFuncSource].
func (s *Spell) FuncSource() string { return s.funcSource }

var _ FuncSource = (*Spell)(nil)

func (s *Spell) Sources() []string { return slices.Clone(s.sources) }
func (s *Spell) Outputs() []string { return slices.Clone(s.outputs) }
func (s *Spell) Targets() []string { return slices.Clone(s.targets) }

// IgnoreDirs returns the non-source directory names this spell's ecosystem
// generates (vendor, node_modules, target, ...), declared by mgs_listIgnoreDirs.
// The input-hashing walk prunes them for a project this spell resolves, so the
// engine holds no language-specific directory names. Dot-directories are skipped
// structurally and never appear here.
func (s *Spell) IgnoreDirs() []string { return slices.Clone(s.ignoreDirs) }

// Language returns the canonical source language the spell adapts (e.g. "go",
// "typescript"), or "" when it adapts no single language. It tags the spell node so a
// `language:` query groups the adapter with that language's files and symbols.
func (s *Spell) Language() string { return s.language }

// LanguageExtensions returns the file extensions that are the language, from
// the Language record's extensions field.
func (s *Spell) LanguageExtensions() []string { return slices.Clone(s.languageExtensions) }

// Syntax returns the declared comment and stub syntax, or nil.
func (s *Spell) Syntax() *Syntax { return s.syntax }

// SymbolIndexer returns the spell's declared symbol-indexing capability, or nil when
// it declares none. A non-nil result is what makes a project bound to this spell
// symbol-capable; nothing else answers that question.
func (s *Spell) SymbolIndexer() *SymbolIndexer { return s.symbolIndexer }

// Coverage returns where the spell's projects leave a coverage profile,
// or nil when it declares none, so its functions cannot be scored.
func (s *Spell) Coverage() *Coverage { return s.coverage }

// Sandbox returns what the spell's tools need from the host under the sandbox, or nil
// when it declares nothing.
func (s *Spell) Sandbox() *Sandbox { return s.sandbox }

// Scopes returns the command that prints the globs a build of a package reads,
// the package appended to its args, or nil when the spell declares none.
func (s *Spell) Scopes() *Command { return s.scopes }

// SuppliedEnv returns each variable magus sets for this spell's ops, keyed by name, with
// the command whose output is the value. Reading it runs nothing.
func (s *Spell) SuppliedEnv() map[string]Command { return maps.Clone(s.suppliedEnv) }

// CheckSuppliedEnv refuses two spells in bound that supply one variable, since one
// project would then hold two answers for it.
func CheckSuppliedEnv(bound []*Spell) error {
	owner := map[string]string{}
	for _, s := range bound {
		for _, name := range slices.Sorted(maps.Keys(s.suppliedEnv)) {
			if other, ok := owner[name]; ok && other != s.name {
				return fmt.Errorf("spells %q and %q both supply %s, bind only one", other, s.name, name)
			}
			owner[name] = s.name
		}
	}
	return nil
}

// SlotPolicy locates the slot policy the spell's mgs_getSlotPolicy returns; nil when the
// spell declares none, so slot resolution asks the next layer.
func (s *Spell) SlotPolicy() *SlotPolicySource { return s.slotPolicy }

// IsServiceTarget reports whether target name is backed by a service op (a
// long-running process). The runner forces such targets uncacheable.
func (s *Spell) IsServiceTarget(name string) bool { return s.serviceTargets[name] }
func (s *Spell) Opaque() bool                     { return s.opaque }

// Internal reports whether this registration is dispatch plumbing rather than a
// spell a user binds. See [WithInternal].
func (s *Spell) Internal() bool { return s.internal }
func (s *Spell) TargetSources() map[string][]string {
	out := maps.Clone(s.targetSources)
	for target, sources := range out {
		out[target] = slices.Clone(sources)
	}
	return out
}
func (s *Spell) Charms(target string) []string { return s.targetCharms[target] }

// RenderCommand previews a static command without running it. A missing
// target or a target without a binary has no preview.
func (s *Spell) RenderCommand(target string, charms []string) (cmd string, args []string, ok bool, err error) {
	op := s.ops[target]
	if op.Bin == "" {
		return "", nil, false, nil
	}
	args, err = op.PreviewArgs(charms)
	if err != nil {
		return "", nil, false, err
	}
	return op.Bin, args, true, nil
}

// Command returns an independent copy of a target's static command.
func (s *Spell) Command(target string) (Command, bool) {
	op := s.ops[target]
	if op.Bin == "" {
		return Command{}, false
	}
	return op.Command.clone(), true
}

// Explain shows the base command followed by each active charm's edits.
func (cmd Command) Explain(charms []string) ([]CharmTraceStep, error) {
	steps, err := ExplainCharms(cmd.Args, cmd.Charms, cmd.activeCharms(charms))
	if err != nil {
		return nil, err
	}
	full := func(args []string) []string {
		return append(append([]string{cmd.Bin}, cmd.BareArgs(args)...), cmd.SourcesPlaceholder()...)
	}
	trace := make([]CharmTraceStep, 1, len(steps)+1)
	trace[0].Command = full(cmd.Args)
	for _, step := range steps {
		trace = append(trace, CharmTraceStep{Charm: step.Charm, Command: full(step.Command)})
	}
	return trace, nil
}

// Conflicts reports active charms whose changes another charm overrides.
func (cmd Command) Conflicts(charms []string) ([]CharmConflict, error) {
	return CharmConflicts(cmd.Args, cmd.Charms, cmd.activeCharms(charms))
}

// ServiceView returns the static, pre-run description of a service target (its
// readiness probe, stop command, idle override, distinct reason, and fingerprint).
// ok is false when the target is not a service or the spell carries no service data.
// It executes nothing.
func (s *Spell) ServiceView(target string) (view *ServiceView, ok bool) {
	if s.serviceView == nil {
		return nil, false
	}
	return s.serviceView(target)
}

func (s *Spell) DeclarationFiles() []string    { return slices.Clone(s.declarationFiles) }
func (s *Spell) DeclarationDirGlobs() []string { return slices.Clone(s.declarationDirGlobs) }

// Manifests returns the ordered candidate manifests this spell's ecosystem declares
// (go.mod, package.json, Cargo.toml, pyproject.toml), each with the lockfiles that
// ecosystem might resolve it into, as declared by mgs_listManifests. Ordered because
// a language can have genuine alternatives (Python's pyproject.toml / setup.py /
// setup.cfg): the first candidate present in a project directory is that project's
// manifest, not all of them at once.
//
// A manifest answers two questions that happen to share a file. It carries the
// project's own VERSION, which is what this was originally for, and it declares the
// project's DEPENDENCIES, which is what its lock candidates lead to. Go is the case
// that makes them look like one question (go.mod holds both) and npm is the case
// that separates them, since package.json pins neither its own resolved dependency
// versions nor, in a workspace, the lockfile's location.
//
// Do not confuse this with three adjacent but distinct facts: Sources
// (mgs_listRequiredGlobs) answers "what feeds my targets" and often already lists
// a manifest AND its lockfiles as cache/affected inputs (package.json and
// pnpm-lock.yaml among **/*.ts and friends); that is a different question from
// "what declares this project". DeclarationFiles answers "a directory holding this
// file IS a project of mine" (discovery), used today only by the magusfile spell.
// VersionProbe is the TOOLCHAIN's version (`go version`), which feeds cache keys,
// not the project's own version.
func (s *Spell) Manifests() []Manifest { return slices.Clone(s.manifests) }

// ScriptRunners returns the argv prefixes that run a script this spell's manifests
// define, as declared by mgs_listScriptRunners; nil when the spell declares none.
// Match an argv against them with MatchScriptRunner.
func (s *Spell) ScriptRunners() []Command { return slices.Clone(s.scriptRunners) }

// TargetDoc returns the documentation comment of the named target's handler, or
// "" when undocumented or unknown.
func (s *Spell) TargetDoc(target string) string { return s.targetDocs[target] }

// DocRequiredTargets returns the function-handler targets `magus doctor` requires
// a doc comment on. Non-empty only for workspace-local Buzz spells (record-style
// {cmd,args} ops and Teal spells, whose comments aren't captured, are excluded).
func (s *Spell) DocRequiredTargets() []string { return slices.Clone(s.docRequiredTargets) }

// DependsOn returns in-workspace dependency paths for the project at dir.
func (s *Spell) DependsOn(dir string) []string {
	if s.dependsOn == nil {
		return nil
	}
	return s.dependsOn(dir)
}

// ToolNames returns the binaries this spell drives, sorted, so a caller iterates them
// deterministically and the cache key they produce is stable.
func (s *Spell) ToolNames() []string {
	if len(s.tools) == 0 {
		return nil
	}
	names := make([]string, 0, len(s.tools))
	for name := range s.tools {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Tool returns what this spell declares about one binary, and whether it declares it.
func (s *Spell) Tool(name string) (Tool, bool) {
	t, ok := s.tools[name]
	return t, ok
}

// HasVersionProbe reports whether ANY tool can report a version, so a caller can skip
// the probe pass entirely for a spell that declares none.
func (s *Spell) HasVersionProbe() bool {
	for _, t := range s.tools {
		if t.HasProbe() {
			return true
		}
	}
	return false
}

// Op returns one resolved op and whether the spell declares it.
func (s *Spell) Op(name string) (Op, bool) {
	o, ok := s.ops[name]
	return o, ok
}

// HasObservationProbe reports whether ANY tool can report which copy of its external
// data it holds, so a caller can skip the observation pass for a spell that declares none.
func (s *Spell) HasObservationProbe() bool {
	for _, t := range s.tools {
		if t.HasObservationProbe() {
			return true
		}
	}
	return false
}

// ProbeObservation runs one tool's observation argv in dir and returns its raw output,
// empty for a tool that declares none. It shares the version prober, so an observation
// meets the same sandbox exec check and the same hang reaping as every other
// spell-declared command.
func (s *Spell) ProbeObservation(ctx context.Context, tool, dir string) (string, error) {
	t, ok := s.tools[tool]
	if !ok || t.Observe.Bin == "" || s.probe == nil {
		return "", nil
	}
	return s.probe(ctx, t.Observe, dir)
}

// ProbeVersion runs one tool's version argv in dir and returns its raw output. It
// returns "" for a tool that declares no argv, including one whose version is a
// constant, where the caller reads Tool.Key.Const instead of spawning anything.
func (s *Spell) ProbeVersion(ctx context.Context, tool, dir string) (string, error) {
	t, ok := s.tools[tool]
	if !ok || t.Probe.Bin == "" || s.probe == nil {
		return "", nil
	}
	return s.probe(ctx, t.Probe, dir)
}

// Option configures NewSpell.
type Option interface {
	apply(*Spell)
}

type OptionFunc func(*Spell)

func (f OptionFunc) apply(s *Spell) { f(s) }

func WithIgnoreDirs(dirs ...string) OptionFunc {
	return OptionFunc(func(s *Spell) { s.ignoreDirs = append(s.ignoreDirs, dirs...) })
}

func WithOutputs(outputs ...string) OptionFunc {
	return OptionFunc(func(s *Spell) { s.outputs = append(s.outputs, outputs...) })
}

func WithTargets(targets ...string) OptionFunc {
	return OptionFunc(func(s *Spell) { s.targets = append(s.targets, targets...) })
}

// WithServiceTargets records which of the spell's targets are backed by a service
// op (long-running). The runner forces such targets uncacheable so a re-run
// restarts the process instead of replaying a completed-target result.
func WithServiceTargets(names ...string) OptionFunc {
	return OptionFunc(func(s *Spell) {
		if len(names) == 0 {
			return
		}
		if s.serviceTargets == nil {
			s.serviceTargets = make(map[string]bool, len(names))
		}
		for _, n := range names {
			s.serviceTargets[n] = true
		}
	})
}

// WithLanguage sets the canonical source language the spell adapts, used to tag the
// spell node so a `language:` query reaches the adapter alongside that language's code.
func WithLanguage(language string) OptionFunc {
	return OptionFunc(func(s *Spell) { s.language = language })
}

// WithLanguageExtensions sets the file extensions that are the spell's
// language, from the Language record.
func WithLanguageExtensions(exts []string) OptionFunc {
	return OptionFunc(func(s *Spell) { s.languageExtensions = exts })
}

// WithSymbolIndexer sets the spell's declared symbol-indexing capability. A spell
// registered without it is not symbol-capable.
func WithSymbolIndexer(si *SymbolIndexer) OptionFunc {
	return OptionFunc(func(s *Spell) { s.symbolIndexer = si })
}

// WithCoverage sets where the spell's projects leave a coverage profile.
func WithCoverage(c *Coverage) OptionFunc {
	return OptionFunc(func(s *Spell) { s.coverage = c })
}

// WithSandbox sets the host grants the spell's tools need under the sandbox.
func WithSandbox(sb *Sandbox) OptionFunc {
	return OptionFunc(func(s *Spell) { s.sandbox = sb })
}

// WithScopes sets the command that prints what a relinked build reads.
func WithScopes(c *Command) OptionFunc {
	return OptionFunc(func(s *Spell) { s.scopes = c })
}

// WithSuppliedEnv sets the variables magus supplies to the spell's ops.
func WithSuppliedEnv(env map[string]Command) OptionFunc {
	return OptionFunc(func(s *Spell) { s.suppliedEnv = env })
}

// WithSlotPolicy sets where the spell's slot policy is defined.
func WithSlotPolicy(p *SlotPolicySource) OptionFunc {
	return OptionFunc(func(s *Spell) { s.slotPolicy = p })
}

// WithSyntax sets the comment and stub syntax the spell declares for its
// language, read by the risk classifier's comment-only check and by the
// branch splitter.
func WithSyntax(syn *Syntax) OptionFunc {
	return OptionFunc(func(s *Spell) { s.syntax = syn })
}

// WithOpaque marks the spell as opaque: it delegates to a foreign process that
// manages its own dependency graph, so magus treats the project as a black box
// rather than tracking per-file inputs. Informational only.
func WithOpaque() OptionFunc {
	return OptionFunc(func(s *Spell) { s.opaque = true })
}

// WithInternal marks a registration as dispatch plumbing rather than a spell a
// user binds, keeping it out of every listing of spells.
//
// It exists for exactly one registration: `magusfile`. A spell is defined as a
// library of tool-native ops for ONE TOOLCHAIN (go-build, cargo-clippy, eslint);
// see docs/concepts/spells.md, whose built-in table has never listed magusfile.
// The magusfile registration adapts no toolchain and contributes no ops; it reuses
// the driver interface so a magusfile's own targets dispatch through the same
// path. Registering it plainly made the code contradict the docs: `magus describe
// spells` listed a spell the reference says does not exist, and because every
// project is DISCOVERED by having a magusfile, `magus ls` stamped
// "spell: magusfile" on all of them, a field that told a reader nothing, since it
// was true by construction.
func WithInternal() OptionFunc {
	return OptionFunc(func(s *Spell) { s.internal = true })
}

// WithInvoker sets the function that runs a target; a spell with none is a no-op.
// The invoker receives the full request (so function-ops can read Params) and
// returns structured Data (nil for fork targets), surfaced via InvokeResponse.
func WithInvoker(fn func(ctx context.Context, req InvokeRequest) (any, error)) OptionFunc {
	return OptionFunc(func(s *Spell) { s.invoke = fn })
}

// WithFuncSource sets the Buzz source a provider op runs. See [FuncSource].
func WithFuncSource(src string) OptionFunc {
	return OptionFunc(func(s *Spell) { s.funcSource = src })
}

// WithServiceView sets the static service-facts accessor used by `magus describe
// target` to describe a service op before it runs.
func WithServiceView(fn func(target string) (view *ServiceView, ok bool)) OptionFunc {
	return OptionFunc(func(s *Spell) { s.serviceView = fn })
}

func WithDependsOn(fn func(dir string) []string) OptionFunc {
	return OptionFunc(func(s *Spell) { s.dependsOn = fn })
}

func WithDeclarationFiles(files ...string) OptionFunc {
	return OptionFunc(func(s *Spell) { s.declarationFiles = append(s.declarationFiles, files...) })
}

func WithDeclarationDirGlobs(globs ...string) OptionFunc {
	return OptionFunc(func(s *Spell) { s.declarationDirGlobs = append(s.declarationDirGlobs, globs...) })
}

// WithManifests sets the ordered candidate manifests this spell's ecosystem
// declares. See Spell.Manifests for the ordering contract and how this differs from
// WithSources, WithDeclarationFiles, and WithVersionProbe.
func WithManifests(manifests ...Manifest) OptionFunc {
	return OptionFunc(func(s *Spell) { s.manifests = append(s.manifests, manifests...) })
}

// WithScriptRunners sets the argv prefixes that run a manifest-defined script. See
// Spell.ScriptRunners.
func WithScriptRunners(runners ...Command) OptionFunc {
	return OptionFunc(func(s *Spell) { s.scriptRunners = append(s.scriptRunners, runners...) })
}

// WithTargetSources attaches workspace-root globs for the cache key per target.
// The map is cloned to prevent caller mutation.
func WithTargetSources(sources map[string][]string) OptionFunc {
	return OptionFunc(func(s *Spell) { s.targetSources = maps.Clone(sources) })
}

// WithTargetCharms records the charm names each target declares, for discovery
// (e.g. `magus describe`). The map is cloned to prevent caller mutation.
func WithTargetCharms(charms map[string][]string) OptionFunc {
	return OptionFunc(func(s *Spell) { s.targetCharms = maps.Clone(charms) })
}

// WithTargetDocs records each target handler's doc comment, surfaced by
// `magus describe`. The map is cloned to prevent caller mutation.
func WithTargetDocs(docs map[string]string) OptionFunc {
	return OptionFunc(func(s *Spell) { s.targetDocs = maps.Clone(docs) })
}

// WithDocRequiredTargets records the function-handler targets `magus doctor`
// requires a doc comment on (workspace-local Buzz spells).
func WithDocRequiredTargets(targets ...string) OptionFunc {
	return OptionFunc(func(s *Spell) { s.docRequiredTargets = append(s.docRequiredTargets, targets...) })
}

// New constructs a spell. Later options replace operations with the same name.
func New(name string, opts ...Option) *Spell {
	s := &Spell{name: name}
	for _, o := range opts {
		o.apply(s)
	}
	return s
}

// ModulePrefix is the import namespace every spell is reachable under.
const ModulePrefix = "magus/spell/"

// IsRemoteImport reports whether importPath names a spell published to a registry,
// imported by its repository path: `import "ghcr.io/team/spells/lint"`. The first
// path element decides, as in Go's module rule: a registry host carries a dot or a
// port (ghcr.io, localhost:5000), and a workspace directory is written with neither.
// It does not validate the rest of the path; the magus.yaml declaration does.
// No host starts with a dot, so `.magus/workspaces/<name>/...` stays local.
func IsRemoteImport(importPath string) bool {
	host, rest, ok := strings.Cut(importPath, "/")
	if !ok || rest == "" || strings.HasPrefix(host, ".") || strings.HasPrefix(rest, "/") || strings.Contains(rest, "//") {
		return false
	}
	if strings.Contains(host, ".") {
		return true
	}
	name, port, ok := strings.Cut(host, ":")
	return ok && name != "" && port != "" && strings.Trim(port, "0123456789") == ""
}

// IsEmbeddedImport reports whether importPath names a spell compiled into magus. The
// prefix is a namespace magus owns, so a built-in added in a release can never collide
// with a workspace module named first.
func IsEmbeddedImport(importPath string) bool {
	return strings.HasPrefix(importPath, ModulePrefix)
}

// ModulePath is the literal a magusfile writes to bind this spell's handle:
// ModulePath("go") is "magus/spell/go", for `import "magus/spell/go"`.
//
// Reported as a STRING on the spell descriptor record rather than resolved to a handle.
// A handle can only come from a literal import, because internal/describe reads
// spell imports statically to build the target graph, so a dynamically resolved
// spell would drop the target-uses-spell edge and under-report the graph without
// failing. Handing back the path keeps discovery dynamic and the import static:
// you look the spell up, then write the import yourself.
func ModulePath(name string) string { return ModulePrefix + name }

// WithTools declares every binary this spell drives, keyed by bin name.
func WithTools(tools map[string]Tool) OptionFunc {
	return OptionFunc(func(s *Spell) { s.tools = tools })
}

// WithVersionProber injects how a tool's version argv is run. The engine owns process
// execution, so this package never spawns anything itself.
func WithVersionProber(fn func(ctx context.Context, cmd Command, dir string) (string, error)) OptionFunc {
	return OptionFunc(func(s *Spell) { s.probe = fn })
}

// WithReadyChecker injects how a tool's readiness probe is run.
func WithReadyChecker(fn func(ctx context.Context, tool string, t Tool, dir string) error) OptionFunc {
	return OptionFunc(func(s *Spell) { s.ready = fn })
}

// ProbesReady reports whether this spell declares a readiness probe for tool.
func (s *Spell) ProbesReady(tool string) bool {
	t, ok := s.tools[tool]
	return ok && t.Ready.Bin != ""
}

// CheckReady runs tool's readiness probe in dir. A tool this spell cannot probe
// is an error: a caller asked for a check nothing here can make.
func (s *Spell) CheckReady(ctx context.Context, tool, dir string) error {
	if !s.ProbesReady(tool) || s.ready == nil {
		return fmt.Errorf("spell %s declares no readiness probe for %s", s.name, tool)
	}
	return s.ready(ctx, tool, s.tools[tool], dir)
}

// WithAssets associates spell-relative runtime assets with a registered spell.
func WithAssets(files fs.FS) OptionFunc { return OptionFunc(func(s *Spell) { s.assetFS = files }) }

// ReadAsset reads one runtime file beside the spell's source.
func (s *Spell) ReadAsset(name string) ([]byte, error) {
	if s.assetFS == nil {
		return nil, fmt.Errorf("spell %s has no asset filesystem", s.name)
	}
	return fs.ReadFile(s.assetFS, name)
}
