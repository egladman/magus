package spells

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/egladman/magus/libs/codec/json/patch"
)

// PatchOp is one RFC 6902 operation over a target's argv array. Path/From are
// single-token JSON Pointers (RFC 6901) into the array — "/N" for an index, or
// "/-" (add only) for the append position. Value is the string element for
// add/replace/test; From is the source pointer for move/copy. magus-utils types
// mirrors it to the Buzz `object PatchOp`.
type PatchOp struct {
	Op    patch.OpKind `json:"op"`
	Path  string       `json:"path"`
	Value string       `json:"value,omitempty"`
	// From is the move/copy source JSON Pointer. The Buzz field is named fromPtr
	// because `from` is a reserved word in Buzz, so no mirror can declare it; the JSON
	// stays "from" (RFC 6902). Everything on the Buzz side of the boundary (the charm
	// constructors that emit it, the decoder that reads it back, and the mirror) uses
	// fromPtr. They did not always agree: the constructors emitted "from", which the
	// mirror said was called fromPtr, so an annotated charm would have read an empty
	// field. Nothing caught it because nothing referenced the Buzz name.
	From string `json:"from,omitempty" buzz:"fromPtr"`
}

// Charm declares how one active charm modifies a target's argv: an ordered RFC
// 6902 JSON Patch applied over the base. Charms are element-level — whole-document
// (root, empty-path) replacement is rejected by ValidatePatch — so multiple active
// charms compose without one wiping another. magus-utils types mirrors it to the Buzz
// `object Charm`, and the magus/charm constructors return it.
type Charm struct {
	Ops []PatchOp `json:"ops,omitempty"`
}

// Command is the declarative description of what a command op runs: a program on
// PATH (Bin), its argument vector (Args), and charm modifiers keyed by charm name.
// It describes what would run, not the running of it — the static form is what lets
// the argv be charm-patched, hashed into the cache key, and previewed by
// `magus describe` without executing. It is the single source of truth shared two
// ways: magus-utils types mirrors it to the Buzz `object Command` a spell op
// returns, and the resolved spell Op embeds it. An empty Command (no Bin) is the
// no-op marker.
//
// Bin or any Args entry may be a bare $NAME token (e.g. "$MAGUS") referencing a value
// the RUNNER computes for this invocation, replacing a spell shelling out to `sh -c` to
// expand a variable magus itself set. See internal/interp/bindings' resolveRunnerRefs
// for the resolution rule and its scope: it is NOT the process environment.
type Command struct {
	// TestSelection names the dialect of forwarded test-selection arguments.
	// A wrapper may inherit it only when its dispatch proves those args reach the
	// op unchanged. Empty declares no selector; currently only "go" is supported.
	TestSelection string `json:"test_selection,omitempty"`
	// TestScope narrows a test op to the tests of one source file, through
	// ExpandTestScope. Empty runs the whole project.
	TestScope []string `json:"test_scope,omitempty"`
	// PathScope maps a forwarded file to the tool's operands for it, with
	// TestScope's placeholders. See [Command.ScopePath].
	PathScope []string `json:"path_scope,omitempty"`
	// PathScopeFiles are the globs PathScope maps, "!" exclusions included.
	PathScopeFiles []string `json:"path_scope_files,omitempty"`
	Bin            string   `json:"bin,omitempty"`
	Args           []string `json:"args,omitempty"`
	// DefaultArgs are trailing argv tokens the RUNNER appends only when the
	// invocation passes no explicit args of its own; explicit call-site args
	// replace them. `magus run <t> -- <extra>` forwarding is not explicit args:
	// the extras land after the defaults, so a bare `-run X` still scopes to the
	// default package list.
	//
	// This is what lets an op declare a whole-tree default (`go test ./...`)
	// that a magusfile can narrow (`go["go-test"](ctx, {"args": [...,
	// "./internal/compress/"]})`) without the default package list riding along
	// and recompiling the module. Charms patch Args only, never DefaultArgs;
	// defaults are appended after the patched base.
	DefaultArgs []string `json:"default_args,omitempty"`
	// TrailingArgs are argv tokens the RUNNER appends only on a fully bare
	// invocation: no explicit call-site args AND no `magus run <t> -- <extra>`
	// forwarding either. This is DefaultArgs' opposite, not just its mirror
	// position: DefaultArgs rides along even when extras are forwarded (a bare
	// `-run X` still scopes to the default package list), but TrailingArgs drops
	// out the moment ANY arg shows up, forwarded or explicit.
	//
	// It exists for an operand a tool refuses to combine with certain flags at
	// all, not merely in the wrong order: `go clean -cache ./...` fails with
	// "cannot be used with package arguments" regardless of where `./...` sits,
	// so the trailing package pattern can only be safe on the no-args invocation.
	// DefaultArgs cannot express this (it always applies over forwarding), and a
	// fixed Args entry cannot either (forwarded args land after Args too).
	TrailingArgs []string `json:"trailing_args,omitempty"`
	// NeedsArgs, when non-empty, marks a command that is meaningless without caller
	// args and holds the error naming the fix. The runner refuses to run it, before
	// anything spawns, when the invocation passes none: absent, an empty list, and
	// an empty `magus run <t> -- <extra>` all count as none. Args and DefaultArgs do
	// not satisfy it, since the point is the operand only the caller knows.
	NeedsArgs string           `json:"needs_args,omitempty"`
	Charms    map[string]Charm `json:"charms,omitempty"`
	// Sources, when non-empty, are doublestar globs (relative to the project
	// directory this command runs in) that the RUNNER expands into a file list
	// at EXECUTION time, via the same walk that builds the cache key
	// (cache.ExpandSources), so a Sources-declaring op inherits the workspace's
	// declared ignore dirs (the core project.IgnoreDirs plus the issuing spell's
	// own mgs_listIgnoreDirs) instead of hardcoding directory names.
	//
	// An op handler runs ONCE with a null Target and is reduced to a static
	// {bin, args} record, so it cannot walk a project directory itself, which is
	// why a spell used to shell out to `find | xargs`. Declaring Sources defers
	// that walk to the runner, per project, with no shell involved.
	//
	// Expanded files are appended to Args in one of two shapes, chosen by
	// SourcesEach: batched (the default, under an ARG_MAX-safe limit) or one
	// invocation per file. A glob set matching nothing runs the command ZERO times
	// and reports success, the equivalent of `xargs -r`.
	//
	// Empty (the default) leaves Args exactly as declared.
	Sources []string `json:"sources,omitempty"`
	// External declares this op's relation to the world outside the tree; see
	// [External]. It is the one fact a source glob can never carry, so a caller that
	// asks "may a replay of this stand in for a run" has to be told rather than
	// derive it. `magus doctor` reads it (MGS1033) and nothing else branches on it:
	// magus does not silently make a target uncacheable on an op's say-so, because
	// the target composing it is what knows whether the external part determines the
	// result.
	External External `json:"external,omitempty"`
	// SourcesEach runs Bin once PER file Sources matches (xargs -n1: one file,
	// one invocation), each invocation appending that single file to Args. False
	// (the default) batches every matched file across as few invocations as fit
	// under the runner's ARG_MAX-safe limit. Meaningless without Sources.
	SourcesEach bool `json:"sources_each,omitempty"`
	// Capture makes this command's spell method return its exec record.
	Capture bool `json:"capture,omitempty"`
	// Quiet keeps a captured command's output out of the step's log: it reaches the
	// caller as the return value and nowhere else. It is for an op whose output exists
	// only to be parsed, such as a JSON document, where streaming it buries the line a
	// person needs. A failure still writes the captured stderr into the log, so the
	// tool's own diagnosis is never lost. Quiet requires Capture (see [Command.Validate]).
	Quiet bool `json:"quiet,omitempty"`
	// Secrets declares the environment this command needs, as env var name -> provider
	// reference: {"NPM_TOKEN": "NPM_TOKEN"} sets $NPM_TOKEN in the child from whatever
	// the workspace's secret provider resolves that reference to.
	//
	// It is the declarative escape hatch for the two shapes that cannot reach a
	// magusfile body: a command op (static argv) and a provided project (no magusfile).
	// Refs resolve through the same secrets.Resolver at spawn and are injected into ONLY
	// this child's environment (never into Args, never logged, never returned by
	// `magus describe`), and Resolver.Read registers each value for redaction. Charms
	// patch Args only. Refs are static data, so the op stays hashable and describable
	// without ever holding a secret.
	Secrets map[string]string `json:"secrets,omitempty"`
	// EnvKeys names environment variables whose PROCESS value this command's result
	// depends on, the op's own counterpart to a magusfile's ctx.envInputs: a target that
	// composes the op inherits these into its cache key whether or not its body declares
	// ctx.envInputs itself. It exists because a value like GOOS never touches argv (Go
	// reads it from the environment), so nothing else names it, and an author composing
	// the op has no way to know it needs declaring at all.
	EnvKeys []string `json:"env_keys,omitempty"`
	// SlotsEnv names environment variables the runner sets, in this child only, to the
	// slots the step's seat grants. It serves a tool that reads its width from its own
	// variable and has no flag for it. A command run outside a seat is refused rather
	// than given a width nobody granted.
	SlotsEnv []string `json:"slots_env,omitempty"`
	// Edits are the globs, relative to the project directory, of the existing files
	// this command may rewrite in place: gofmt -w over **/*.go, go mod tidy over go.mod
	// and go.sum. Declare them unconditionally, even when only a charm makes the tool
	// write: the declaration says what the op may touch, a charm decides whether it does.
	// A "!" entry excludes.
	//
	// They apply only when the op is the step, as `magus run go-fmt:rw` or
	// `go::go-fmt:rw`: there they key the step and exempt the files from MGS4007, as
	// ctx.writesFiles(..., editsExistingSource: true) does for a target. A magusfile
	// target that composes the op does not inherit them; it declares its own writes.
	// A glob that matches no file is allowed: go.sum may not exist yet.
	Edits []string `json:"edits,omitempty"`
	// Hints classify a FAILURE of this command into a next step. Each entry pairs a
	// substring of the tool's output with the advice magus prints when the command
	// exits non-zero and that substring appeared. The first declared match wins; a
	// command that succeeds never consults them.
	//
	// This lets a tool's own error teach its fix: "authentication required" from
	// `docker buildx build --push` is a complete diagnosis to anyone who knows docker
	// and an exit code to everyone else.
	//
	// `json:"-"` is LOAD-BEARING. BuiltinsHash marshals the resolved registry into
	// every project's SpellDefVersion, so a serialized field puts its contents in every
	// cache key; rewording a sentence of advice would invalidate every target in every
	// project. Doc is excluded for the same reason. JSON is not used to transport an
	// Op; the only marshal of the registry is the hash itself.
	Hints []Hint `json:"-"`
	// Joins maps each flag this tool keeps only the last of to the separator that joins
	// its values. The runner folds every occurrence into one, after charm patches and
	// the caller's args. A charm's value and the caller's then both reach the tool.
	Joins map[string]string `json:"joins,omitempty"`
	// Groups names the Joins flags that take an expression. Each value is
	// parenthesized when two or more are joined, so `a or b` keeps its meaning.
	Groups []string `json:"groups,omitempty"`
}

// Validate rejects a Command whose fields contradict each other. Quiet without
// Capture is an error: the output would stream nowhere and return nowhere.
func (c Command) Validate() error {
	for _, check := range []func() error{c.validateSelection, c.validateQuiet, c.validateSourcesEach, c.validateTestScope, c.validatePathScope, c.validateEdits, c.validateJoins} {
		if err := check(); err != nil {
			return err
		}
	}
	return nil
}

func (c Command) validateSelection() error {
	if c.TestSelection != "" && c.TestSelection != "go" {
		return fmt.Errorf("unsupported test_selection %q: supported dialect is go", c.TestSelection)
	}
	return nil
}

func (c Command) validateQuiet() error {
	if c.Quiet && !c.Capture {
		return errors.New("quiet without capture discards the output, set capture = true or drop quiet")
	}
	return nil
}

func (c Command) validateSourcesEach() error {
	if c.SourcesEach && len(c.Sources) == 0 {
		return errors.New("sources_each without sources has no files to run per, set sources or drop sources_each")
	}
	return nil
}

var testScopePlaceholder = regexp.MustCompile(`\{[^{}]*\}`)

func (c Command) validateTestScope() error {
	return validateScope("test_scope", c.TestScope)
}

func validateScope(field string, entries []string) error {
	for i, entry := range entries {
		if entry == "" {
			return fmt.Errorf("%s[%d] is empty", field, i)
		}
		for _, p := range testScopePlaceholder.FindAllString(entry, -1) {
			if !slices.Contains([]string{"{dir}", "{file}", "{stem}"}, p) {
				return fmt.Errorf("%s %q: placeholder %s, want {dir}, {file} or {stem}", field, entry, p)
			}
		}
	}
	return nil
}

func (c Command) validatePathScope() error {
	if err := validateScope("path_scope", c.PathScope); err != nil {
		return err
	}
	if len(c.PathScope) > 0 && len(c.PathScopeFiles) == 0 {
		return errors.New("path_scope without path_scope_files maps no file, set the globs of the files it maps")
	}
	if len(c.PathScope) == 0 && len(c.PathScopeFiles) > 0 {
		return errors.New("path_scope_files without path_scope maps its files to nothing, set path_scope or drop path_scope_files")
	}
	positive := false
	for i, raw := range c.PathScopeFiles {
		pattern, excluded := strings.CutPrefix(raw, "!")
		if pattern == "" {
			return fmt.Errorf("path_scope_files[%d] %q names no pattern", i, raw)
		}
		if !doublestar.ValidatePattern(pattern) {
			return fmt.Errorf("path_scope_files[%d] %q is not a valid glob", i, raw)
		}
		positive = positive || !excluded
	}
	if len(c.PathScopeFiles) > 0 && !positive {
		return errors.New("path_scope_files holds only exclusions, so it maps no file")
	}
	return nil
}

func (c Command) validateEdits() error {
	positive := false
	for i, raw := range c.Edits {
		pattern, excluded := strings.CutPrefix(raw, "!")
		if pattern == "" {
			return fmt.Errorf("edits[%d] %q names no pattern", i, raw)
		}
		if !doublestar.ValidatePattern(pattern) {
			return fmt.Errorf("edits[%d] %q is not a valid glob", i, raw)
		}
		positive = positive || !excluded
	}
	if len(c.Edits) > 0 && !positive {
		return errors.New("edits holds only exclusions, so it names no file")
	}
	return nil
}

func (c Command) validateJoins() error {
	for flag, sep := range c.Joins {
		if flag == "" || sep == "" {
			return fmt.Errorf("joins %q: %q needs both a flag and a separator", flag, sep)
		}
	}
	for _, flag := range c.Groups {
		if _, ok := c.Joins[flag]; !ok {
			return fmt.Errorf("groups %q names no flag in joins", flag)
		}
	}
	return nil
}

// ExpandTestScope returns TestScope for one project-relative source file:
// {dir} is its directory, {file} its path and {stem} its base name without
// extension. It checks no path; a caller drops entries naming none.
func (c Command) ExpandTestScope(file string) []string {
	return expandScope(c.TestScope, file)
}

// ScopePath maps file, a slash-separated path relative to the command's
// working directory, through PathScope as ExpandTestScope maps TestScope.
// keep is false when PathScopeFiles leaves file out: it names no operand of
// this tool. It checks no path; the runner calls it only for existing files.
func (c Command) ScopePath(file string) (operands []string, keep bool) {
	matched := false
	for _, raw := range c.PathScopeFiles {
		pattern, excluded := strings.CutPrefix(raw, "!")
		if ok, _ := doublestar.Match(pattern, file); ok {
			if excluded {
				return nil, false
			}
			matched = true
		}
	}
	if !matched {
		return nil, false
	}
	return expandScope(c.PathScope, file), true
}

func expandScope(entries []string, file string) []string {
	r := strings.NewReplacer("{dir}", path.Dir(file), "{file}", file,
		"{stem}", strings.TrimSuffix(path.Base(file), path.Ext(file)))
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, r.Replace(entry))
	}
	return out
}

// SourcesPlaceholder renders Sources as a single human-readable argv token, for a
// renderer that cannot execute the runner's real expansion: `magus describe` and
// the dry-run preview both render a Command outside any project directory, so
// neither can walk Sources into real files the way runCommand does at execution
// time. nil when Sources is unset, so an ordinary Command's rendered argv is
// completely unchanged.
func (c Command) SourcesPlaceholder() []string {
	if len(c.Sources) == 0 {
		return nil
	}
	mode := "batch"
	if c.SourcesEach {
		mode = "each"
	}
	return []string{fmt.Sprintf("<sources:%s %s>", mode, strings.Join(c.Sources, ","))}
}

// Hint is one failure classification: when a command fails and Contains appears in its
// output, magus prints Advise.
//
// The field names are the spell API. A spell writes these in Buzz, so they are
// the same words in Go, in the generated mirror, and in a spell file:
//
//	Hint{contains = "authentication required", advise = "run `docker login <registry>`"}
//
// Contains rather than "match": it names the actual operation (strings.Contains, not a
// pattern), and `match` is RESERVED in Buzz, so such a field could only ever be written
// `@"match" = ...`. PatchOp.From hit the same wall and solved it with a differing Buzz
// name, which then drifted from the Go name and silently produced empty fields.
type Hint struct {
	// Contains is matched against the failed command's stdout and stderr SEPARATELY,
	// never against the two joined: a substring spanning the seam of two independent
	// streams would fire on output that appeared in neither.
	Contains string `json:"contains"`
	// Advise is the text magus prints. Write the command to run rather than the
	// diagnosis; it is printed after the tool's own error, which already said what
	// went wrong.
	Advise string `json:"advise"`
}

// Op kinds. A kind lives on the op, not the spell: one spell freely mixes command
// ops and service ops under one name. The kind is inferred from what the op handler
// returns, a [Command] (OpKindCommand) or a [Service] (OpKindService), so
// authoring stays a single mgs_listTargets. Both are declarative data differing only
// in lifecycle (run-to-completion vs long-running), not the imperative handler split
// magus removed. An empty Op.Kind means OpKindCommand.
const (
	OpKindCommand = "command"
	OpKindService = "service"
	// OpKindSymbolIndex tags the op magus synthesizes from mgs_getSymbolIndexer. It is
	// the only kind a spell does not author directly, and the tag is what lets the
	// runner recognize an index run without matching the op's NAME.
	OpKindSymbolIndex = "symbol-index"
	// OpKindInstall tags an op magus synthesizes from the Installs a spell's manifests
	// declare. A spell may synthesize several (one per Install.Name: typescript
	// registers both pnpm-install and npm-ci), each scoped to its own lock candidates,
	// so the runner still resolves the live one from the project's lockfile at run time
	// within that op's scope.
	OpKindInstall = "install"
)

// InstallSpec is what an install op carries so it can run from the op alone, as a
// magusfile's spell-handle call does.
type InstallSpec struct {
	// Spell is the declaring spell's name, which keys its install apart from another
	// spell's on the same project.
	Spell     string     `json:"spell"`
	Manifests []Manifest `json:"manifests"`
}

// Service is the declarative description of a long-running process a service op
// manages. It declares exactly one of Command or Start (see [Service.Validate]).
//
// Command is a foreground process. Run directly (`magus run <target>`) it is forked
// in the foreground and blocked on (Ctrl-C signals the child); reached as a dependency
// it is supervised in the background (see internal/service). Readiness and Stop are
// optional: Readiness is a probe polled until it exits 0 (how the supervisor learns
// the process is up and gates dependents on it), and Stop is a graceful-shutdown
// command run instead of signaling the process (also replayed by the broker's crash
// reaper).
//
// Start is for a service that outlives the command that starts it, such as a VM or a
// system unit: Start must exit 0, and Readiness and Stop are required, because magus
// holds no process to watch or signal. A Start service already passing Readiness is
// adopted and never stopped by magus; one magus started is stopped with Stop.
//
// Like [Command] each is static data: inspectable, cache-keyable, charm-patchable. It
// is a distinct return type (vs [Command]) so an op's kind is inferred from what it
// returns. magus-utils types mirrors it to the Buzz `object Service` a service op returns.
type Service struct {
	Command   Command `json:"command,omitempty"`
	Start     Command `json:"start,omitempty"`
	Readiness Command `json:"readiness,omitempty"`
	Stop      Command `json:"stop,omitempty"`
	// Distinct, when non-empty, opts this service out of shared-instance dedup and
	// silences its near-duplicate (MGS5001) warning. It is a required reason string
	// (the golangci-lint nolintlint model): being distinct without a reason is
	// meaningless, so the reason IS the value. Recorded so `magus doctor` can audit
	// every deliberate divergence and flag reasons that no longer apply (a distinct
	// service with no remaining near-duplicate is a stale suppression).
	Distinct string `json:"distinct,omitempty"`
	// Idle overrides the per-service idle timeout (a duration like "30m") after which
	// the broker reaps this shared service once its last dependent releases. Empty
	// uses the broker's global default. Consumed by the service supervisor.
	Idle string `json:"idle,omitempty"`
}

// Validate reports a Service whose shape the supervisor cannot run: neither or both of
// Command and Start, or a Start service missing Readiness or Stop.
func (s Service) Validate() error {
	switch {
	case s.Command.Bin == "" && s.Start.Bin == "":
		return errors.New("service declares neither command nor start, set exactly one")
	case s.Command.Bin != "" && s.Start.Bin != "":
		return errors.New("service declares both command and start, set exactly one")
	case s.Start.Bin == "":
		return nil
	case s.Readiness.Bin == "":
		return errors.New("a start service needs readiness: it is how magus learns the service is up without holding its process")
	case s.Stop.Bin == "":
		return errors.New("a start service needs stop: magus holds no process to signal")
	}
	return nil
}

// Op is a single dispatchable unit of a spell — one tool-native Operation
// (see docs/operations.md). An op is one of two declarative shapes, tagged by Kind:
// a command op (OpKindCommand, the default) whose embedded [Command] Bin/Args run
// via PATH with no script VM; or a service op (OpKindService) whose [Service]
// describes a long-running process `magus run` blocks on. Either way the form is declarative,
// so the argv is charm-patched and rendered by `magus describe` without executing.
//
// For a service op the embedded Command mirrors Service.Command, or Service.Start for
// a start service, so every fork/render/cache path reads the op uniformly. Command.Bin may be empty, for a no-op
// marker op.
//
// In-VM spell logic is not an op kind: a remote cache provider is a separate contract
// magus invokes by name, and other custom logic belongs in a magusfile target body.
type Op struct {
	// Kind is the op's lifecycle kind (OpKind*); empty means OpKindCommand.
	Kind string `json:"kind,omitempty"`
	Command
	// Service is set only for a service op (Kind == OpKindService); nil otherwise.
	Service *Service `json:"service,omitempty"`
	// Install is set only for an install op (Kind == OpKindInstall). The embedded
	// Command is the first declared install's, for describe and charm discovery; the
	// runner resolves the real one against the project's lockfile.
	Install *InstallSpec `json:"install,omitempty"`
	// ModeArgs are the args, from the spell's mgs_getModeArgs, that tell this op apart
	// from the other uses of a program with no subcommand: node runs scripts and evals
	// too, and only --test is node-test. Nil means every use of the program is this op.
	ModeArgs []string `json:"mode_args,omitempty"`
	// Doc is the handler function's documentation comment (see buzz Chunk.Doc),
	// surfaced by `magus describe` and enforced by `magus doctor` for local Buzz
	// spells. Empty for command built-ins (their Doc is not serialized in bytecode).
	// omitempty keeps it out of BuiltinsHash so the cache key is unaffected.
	Doc string `json:"doc,omitempty"`
}

// OpKind returns the op's kind, resolving the empty default to OpKindCommand so
// callers dispatch on one canonical value.
func (o Op) OpKind() string {
	if o.Kind == "" {
		return OpKindCommand
	}
	return o.Kind
}

// IsService reports whether the op is a service op (a long-running process) rather
// than a command op (run to completion).
func (o Op) IsService() bool { return o.Kind == OpKindService }

// Key returns the lines identifying this op's work for the cache: the command it runs, which is
// the honest answer to "what work is this" and what lets two entry points onto the same
// op share an entry.
//
// A service op contributes nothing, and that is correct rather than a gap: a
// service-backed target is forced NoCache at run.go's step construction, so it is never
// replayed and has no key to protect. A function-op computes its argv in-VM, so an empty
// Bin likewise has nothing to say.
func (o Op) Key() []string {
	// IsService first: decode mirrors a service op's command onto the embedded
	// Command, so Bin is non-empty for one and the Bin check alone would hand back a
	// key the doc above promises does not exist.
	if o.IsService() || o.Bin == "" {
		return nil
	}
	key := make([]string, 0, len(o.Args)+len(o.DefaultArgs)+1)
	key = append(key, "bin:"+o.Bin)
	for _, a := range o.Args {
		key = append(key, "arg:"+a)
	}
	// A distinct prefix: an op whose "./..." is a replaceable default is not the
	// same work as one that always runs it, and moving a token between the two
	// lists must change the key.
	for _, a := range o.DefaultArgs {
		key = append(key, "default_arg:"+a)
	}
	return key
}
