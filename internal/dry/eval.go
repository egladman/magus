package dry

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"

	"github.com/egladman/magus/libs/diagram"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/ast"
	buzzstd "github.com/egladman/magus/libs/gopherbuzz/std"
	"github.com/egladman/magus/libs/gopherbuzz/vm"

	"github.com/egladman/magus/internal/interp/bindings/ffi"
	"github.com/egladman/magus/internal/interp/bindings/gen/bridge"
	"github.com/egladman/magus/internal/spell"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/result"
	"github.com/egladman/magus/std"
)

// SpellCatalog yields the built-in spell ops (import name -> op names) the
// dry-run tracer needs to build spell stubs. It is the single seam between the tracer
// and the built-in registry: production wires the real registry (builtinCatalog), and
// a test injects a controlled set via WithCatalog. It replaces the old hand-written
// manifest + drift-gate test, so the tracer's built-in ops cannot drift from the
// registry.
type SpellCatalog interface {
	BuiltinOps() map[string][]string
}

// builtinCatalog is the production SpellCatalog, backed by the real internal/spell
// registry. spell.BuiltinOps() derives its result from Builtins(), so there is one
// source of truth.
type builtinCatalog struct{}

func (builtinCatalog) BuiltinOps() map[string][]string { return spell.BuiltinOps() }

// WASMCompatibleMagusModules is the allowlist of magus modules the browser
// playground registers: the WASMCompatible entries of the one host-module registry
// (hostreg.Modules), each pure computation with no filesystem, network, process,
// or randomness access under WASM. IO modules (fs / os / http / vcs / archive) and
// uuid stay out; their examples render as reference-only code blocks in the docs.
//
// Derived from the registry rather than hand-listed, so a new pure module is
// covered automatically. The docs generator (cmd/magus-docs) reads this map so the
// runnable-marker and actually-runs-in-browser decisions use the same source.
var WASMCompatibleMagusModules = wasmCompatibleMagusModules()

func wasmCompatibleMagusModules() map[string]func(context.Context, *buzz.Session) vm.Value {
	out := make(map[string]func(context.Context, *buzz.Session) vm.Value)
	for name, reg := range bridge.Modules {
		if !reg.Capabilities.Has(ffi.WASM) {
			continue
		}
		// Keyed by IMPORT PATH, not by the registry key: a nested module resolves
		// as `encoding/json` and only binds as `json` once an import names it.
		// Keying by the bare name here left the playground unable to import one at
		// all, while the same module worked everywhere else.
		key := name
		if reg.Path != "" {
			key = reg.Path
		}
		out[key] = reg.Register
	}
	return out
}

// registerWASMCompatibleMagusModules installs every module in WASMCompatibleMagusModules
// on sess, so `import "strings"; strings.camelCase("hi")` etc. run in-browser.
func registerWASMCompatibleMagusModules(ctx context.Context, sess *buzz.Session) {
	for name, reg := range bridge.Modules {
		if !reg.Capabilities.Has(ffi.WASM) {
			continue
		}
		mod := reg.Register(ctx, sess)
		// Hand-bound, so Register holds no sink: declared alone it would check
		// and then call nothing.
		if name == "log" {
			ffi.RegisterLogSink(mod)
		}
		installHostModule(sess, name, reg, mod)
	}
}

// installHostModule binds one registry module as the engine's hostModuleBinds does:
// the generated declarations appended under its import path, and mod merged onto a
// stdlib module at that path or installed fresh. Without the declarations every call
// through the module is untyped here, so a body the engine refuses would pass.
func installHostModule(sess *buzz.Session, name string, reg ffi.Registration, mod vm.Value) {
	importPath := cmp.Or(reg.Path, name)
	if src, ok := spell.ModuleDecls(name); ok {
		sess.SetModuleDecls(importPath, src)
	}
	base, ok := sess.NativeModule(importPath)
	if !ok {
		sess.SetNativeModule(importPath, mod)
		return
	}
	for _, k := range mod.MapKeys() {
		if v, ok := mod.MapGet(k); ok {
			base.MapSet(k, v)
		}
	}
}

// PlaygroundHostModules names every magus host module the browser playground makes
// available: the WASM-compatible bare imports (registered above) plus "magus", which
// installHost registers as a native module like the rest, so the playground is a
// blank slate and every module it offers is reached by an explicit import, the same
// import a magusfile writes. With PlaygroundSourceModules it is the single truth for what
// runs in the playground, and the langservice manifest diffs against both to decide which
// modules are reference-only there. Because magus is listed here (it is
// genuinely wired), it is never reported as excluded: no special-casing downstream.
func PlaygroundHostModules() []string {
	out := make([]string, 0, len(WASMCompatibleMagusModules)+1)
	for name := range WASMCompatibleMagusModules {
		out = append(out, name)
	}
	out = append(out, "magus")
	return out
}

// Diag is a structured evaluation error: the message plus a 1-based source
// position when one could be recovered from it (0 when not).
type Diag struct {
	Msg  string `json:"msg"`
	Line int    `json:"line"`
	Col  int    `json:"col"`
}

// EvalResult is the outcome of an evaluation: the value of a trailing `return`
// (Result), anything the program printed (Output), and a Diag on failure. Trace
// is populated only in tracer mode (Eval with WithTracer): the ordered host-op
// trace a spell example's targets would perform (empty otherwise).
type EvalResult struct {
	OK     bool   `json:"ok"`
	Result string `json:"result"`
	Output string `json:"output"`
	Diag   *Diag  `json:"diag"`
	Trace  []Op   `json:"trace,omitempty"`
}

// evalConfig is the resolved configuration for an Eval call. The zero value is
// the plain language playground: Buzz stdlib plus the WASM-compatible host modules,
// evaluated once for its Result. Options layer on the tracing magusfile host.
type evalConfig struct {
	// tracer switches from the eval-once path (return a Result) to the dry-run
	// path: install the tracing magus/spell host, probe every target, and return
	// the host-op Trace instead.
	tracer bool
	// catalog supplies the built-in spell ops; nil means the real registry
	// (builtinCatalog). Set by WithCatalog for tests that drive a controlled set.
	catalog SpellCatalog
}

// builtinOps asks the configured catalog, defaulting to the real registry.
func (c *evalConfig) builtinOps() map[string][]string {
	if c.catalog != nil {
		return c.catalog.BuiltinOps()
	}
	return builtinCatalog{}.BuiltinOps()
}

// EvalOption configures Eval. Options are additive: each turns on a capability
// over the plain-language base, so a caller opts into exactly the host modules its
// snippet needs.
type EvalOption func(*evalConfig)

// WithTracer runs src as a magusfile dry run rather than a plain expression: it
// installs the tracing magus/spell host, probes every target body once, and
// returns the ordered host-op Trace those bodies would perform (nothing is
// forked). This is the runnable path for the spell docs.
func WithTracer() EvalOption {
	return func(c *evalConfig) { c.tracer = true }
}

// WithCatalog overrides the built-in spell catalog the tracer stubs, so a test can
// drive the tracer with a controlled built-in set (e.g. a mock) instead of the real
// registry. Implies tracer mode. Production callers omit it and get the registry.
func WithCatalog(c SpellCatalog) EvalOption {
	return func(cfg *evalConfig) {
		cfg.tracer = true
		cfg.catalog = c
	}
}

// Eval evaluates Buzz source in a fresh sandboxed session. With no options it
// is the language playground: Buzz stdlib plus the WASM-compatible host modules
// (strings / json / crypto / ...), evaluated once, returning the trailing value's
// Result and any print Output. This runs the stdlib-module doc examples.
//
// With WithTracer, it instead runs src as a magusfile dry run:
// the tracing magus/spell host is layered on, every target is probed once, and
// the ordered host-op Trace those targets would perform is returned, so a spell
// example like `import "magus/spell/go"; go["go-build"]()` reports a `go build` op
// instead of forking anything. A parse/compile failure returns a Diag; a target
// that panics mid-probe still yields the ops traced up to the panic.
func Eval(ctx context.Context, src string, opts ...EvalOption) EvalResult {
	var cfg evalConfig
	for _, opt := range opts {
		opt(&cfg)
	}

	// Tracer mode (WithTracer): probe every target under the tracing host
	// and flatten their ops into one Trace, in discovery (sorted-key) order so a
	// multi-target example reads top to bottom. Unlike Run it does not walk a single
	// target's dependency closure: an example is self-contained, so every op it wires
	// is worth showing.
	if cfg.tracer {
		tr, targets, ops, isSpellBuf, diag := evalAndProbe(ctx, src, nil, cfg.builtinOps())
		if diag != nil {
			return EvalResult{Output: tr.out.String(), Diag: diag}
		}
		var trace []Op
		if isSpellBuf {
			// A SPELL buffer traces one op per discovered op (with any ward), rather
			// than per-target host ops, so its example reads top to bottom like a
			// magusfile's.
			for _, o := range ops {
				// Charms are off in the docs tracer, so renderCommand cannot fail on a
				// patch; a decode error would mean a malformed docs spell (constructor-built
				// patches never are), rendering an empty command, fine for the preview.
				detail, _ := o.renderCommand(nil)
				trace = append(trace, Op{Target: o.name, Kind: o.kind, Name: o.name, Detail: detail})
				for _, w := range o.wards {
					trace = append(trace, Op{Target: o.name, Kind: "ward", Name: string(w.Code), Detail: fmt.Sprintf("[%s] %s", string(w.Code), w.Msg)})
				}
			}
		} else {
			for _, t := range targets {
				trace = append(trace, tr.opsByTarget[t.key]...)
			}
		}
		return EvalResult{OK: true, Output: tr.out.String(), Trace: trace}
	}
	return evalPlain(ctx, src)
}

// evalPlain evaluates src once for its trailing value and output.
func evalPlain(ctx context.Context, src string) EvalResult {
	var out bytes.Buffer
	sess, err := plainSession(ctx, &out)
	if err != nil {
		return EvalResult{Diag: toDiag(err)}
	}
	defer sess.Close()

	v, err := sess.Eval(ctx, src)
	if err != nil {
		return EvalResult{Output: out.String(), Diag: toDiag(err)}
	}
	return EvalResult{OK: true, Result: v.String(), Output: testBlockNote(src) + out.String()}
}

// plainSession is the language playground's session: Buzz stdlib, the WASM-compatible host
// modules, the pure magus API and the vetted Buzz-implemented modules. The caller closes it.
func plainSession(ctx context.Context, out io.Writer) (*buzz.Session, error) {
	prelude, err := result.Prelude()
	if err != nil {
		return nil, err
	}
	sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithPrelude(prelude))
	buzzstd.RegisterWithOutput(sess, out)
	registerWASMCompatibleMagusModules(ctx, sess)
	// The pure-compute half of the magus API, registered as a MODULE so plain
	// mode resolves `import "magus"` the way a magusfile does. It was previously a
	// global, which made the import optional here and only here: a snippet that ran
	// under the Run button then failed when pasted into a magusfile, so the page
	// taught a form the language rejects.
	magus := pureMagus()
	sess.SetNativeModule("magus", magus)
	// Only the externs pureMagus implements: any other would type-check a call that
	// then fails at run time.
	if err := spell.DeclareMagusTypes(sess, func(member string) bool {
		_, ok := magus.MapGet(member)
		return ok
	}); err != nil {
		return nil, err
	}
	for _, name := range playgroundSourceModules {
		sm, ok := std.GetSource(name)
		if !ok {
			panic(fmt.Sprintf("dry: the playground lists source module %s, which std does not register", name))
		}
		sess.SetModuleDecls(sm.ImportPath(), sm.Source)
	}
	return sess, nil
}

// playgroundSourceModules are the Buzz-implemented std modules the playground resolves,
// each vetted by hand: diagram imports magus only for its record types and calls no host function.
// result imports nothing, and diagram imports it.
var playgroundSourceModules = []string{"diagram", "result"}

// PlaygroundSourceModules names the Buzz-implemented modules the playground resolves, beside
// the host modules PlaygroundHostModules names.
func PlaygroundSourceModules() []string { return slices.Clone(playgroundSourceModules) }

// DrawResult is one diagram the playground drew: SVG when OK, else the Findings
// magus/diagram raised, or a Diag when the record or the runtime failed.
type DrawResult struct {
	OK       bool   `json:"ok"`
	SVG      string `json:"svg"`
	Findings string `json:"findings"`
	Diag     *Diag  `json:"diag"`
}

// DrawDiagram draws figJSON, a diagram\Diagram record as JSON, with diagram\draw in a plain
// session. A member the record does not declare is refused, so a caller's record cannot
// drift from the module's unnoticed.
func DrawDiagram(ctx context.Context, figJSON, anchorHref string) DrawResult {
	var fig diagram.Diagram
	if err := json.UnmarshalStrict([]byte(figJSON), &fig); err != nil {
		return DrawResult{Diag: &Diag{Msg: "diagram record: " + err.Error()}}
	}
	var out bytes.Buffer
	sess, err := plainSession(ctx, &out)
	if err != nil {
		return DrawResult{Diag: toDiag(err)}
	}
	defer sess.Close()
	svg, err := diagram.Draw(ctx, sess, fig, anchorHref)
	var refused *diagram.Findings
	switch {
	case errors.As(err, &refused):
		return DrawResult{Findings: refused.Text}
	case err != nil:
		return DrawResult{Diag: toDiag(err)}
	}
	return DrawResult{OK: true, SVG: svg}
}

// EvalInContext evaluates expr in a session that has first executed magusfileSrc,
// so the file's top-level functions, objects, enums, and consts are in scope,
// like a REPL with the magusfile autoloaded. It uses the same tracing host as
// magusfile mode, so magus/spell imports resolve. Only top-level runs (targets
// are defined, not invoked). A magusfile that fails to compile binds nothing, so
// a self-contained expr still evaluates; one referencing the file's defs reports
// the undefined name.
func EvalInContext(ctx context.Context, magusfileSrc, expr string) EvalResult {
	tr := newTracer()
	prelude, err := result.Prelude()
	if err != nil {
		return EvalResult{Diag: toDiag(err)}
	}
	sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithPrelude(prelude))
	defer sess.Close()
	if err := installHost(ctx, sess, tr, builtinCatalog{}.BuiltinOps()); err != nil {
		return EvalResult{Diag: toDiag(err)}
	}

	_ = sess.Exec(ctx, magusfileSrc) // best effort: bind whatever compiles

	// Compile the expression form first so a bare expression prints its value
	// (ldflags(VERSION) -> a string), falling back to the statement form
	// (var x = 1;). Mirrors the real Buzz REPL driver and avoids running side
	// effects twice.
	chunk, err := sess.Compile("return " + expr)
	if err != nil {
		chunk, err = sess.Compile(expr)
		if err != nil {
			return EvalResult{Output: tr.out.String(), Diag: toDiag(err)}
		}
	}
	v, err := sess.EvalChunk(ctx, chunk)
	if err != nil {
		return EvalResult{Output: tr.out.String(), Diag: toDiag(err)}
	}
	return EvalResult{OK: true, Result: v.String(), Output: tr.out.String()}
}

// posRe matches the "buzz: line L:C:" prefix the parser and checker emit, so the
// editor can mark the offending line.
var posRe = regexp.MustCompile(`line (\d+):(\d+)`)

func toDiag(err error) *Diag {
	d := &Diag{Msg: err.Error()}
	if m := posRe.FindStringSubmatch(d.Msg); m != nil {
		d.Line, _ = strconv.Atoi(m[1])
		d.Col, _ = strconv.Atoi(m[2])
	}
	return d
}

// testBlockNote reports the warning a snippet declaring `test "..." {}` deserves,
// or "" when it declares none.
//
// Buzz test bodies run only under the test runner (ast.TestDecl: "never during a
// normal run"), so evaluating a snippet full of assertions here is a silent no-op:
// OK is true, Output is empty, and a DELIBERATELY FAILING assertion looks exactly
// like a passing one. A docs page nearly shipped with a Run button over such a
// block; it would have rendered nothing while teaching that the assertions held.
//
// Skipping them is correct; being quiet about it is not. The note goes in Output so
// the playground shows it where the results would have been, and a docs author sees
// it the first time they press Run rather than never.
func testBlockNote(src string) string {
	prog, err := buzz.ParseEmbedded(src)
	if err != nil || prog == nil {
		return "" // a parse failure is reported on its own; do not double up
	}
	n := 0
	for _, stmt := range prog.Stmts {
		if _, ok := stmt.(*ast.TestDecl); ok {
			n++
		}
	}
	if n == 0 {
		return ""
	}
	blocks := "test block"
	if n > 1 {
		blocks = "test blocks"
	}
	return fmt.Sprintf("note: %d %s declared but not run here; `test` bodies execute under `magus buzz -t <file>`, not in the playground.\n", n, blocks)
}
