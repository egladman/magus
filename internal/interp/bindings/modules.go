package bindings

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/interp/bindings/ffi"
	"github.com/egladman/magus/internal/interp/bindings/gen/bridge"
	"github.com/egladman/magus/internal/proc/spawn"
	"github.com/egladman/magus/internal/spell"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	buzzstd "github.com/egladman/magus/libs/gopherbuzz/std"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/result"
	"github.com/egladman/magus/std"
)

// Module labels, continuing gopherbuzz's origin classification (see
// gopherbuzz/module.go, upstream/gopherbuzz) into magus's own third origin.
// labelMagus marks a module that originates in magus; labelWASM additionally
// marks one safe in the browser playground (pure compute, no
// filesystem/process/network/OS randomness).
const (
	labelMagus = "magus"
	labelWASM  = "wasm"
)

// magusModules expresses magus's own modules as buzz.Modules: each wraps its
// generated register trampoline in a Bind that builds the module map (plus any
// byte-level companions) and layers it onto the stdlib module of the same name,
// or installs it fresh when Buzz has no such module. Ordered by name so the bind
// sequence is deterministic.
func magusModules(modules ffi.Set) []buzz.Module {
	mods := hostModuleBinds(modules)
	// Buzz-implemented modules bind through the SAME list, so a session sees one
	// module list and nothing downstream can tell which language implemented what.
	// They need no trampoline and no native value: SetModuleDecls on a path with no
	// native module is executed by resolveImport, which is how magus/spell and
	// upstream's own assert/suite/testing already ship.
	for _, sm := range std.AllSource() {
		mods = append(mods, buzz.Module{
			Name: sm.ImportPath(),
			// No WASM label: a Buzz module may import any host module, and whether
			// its imports are browser-safe is not knowable from here. Marking one
			// WASM-capable is a decision for whoever can vouch for its imports.
			Labels: []string{labelMagus},
			Bind: func(s *buzz.Session, _ buzz.ModuleEnv) error {
				s.SetModuleDecls(sm.ImportPath(), sm.Source)
				return nil
			},
		})
	}
	return mods
}

// hostModuleBinds is the native half of magusModules: one buzz.Module per registry
// entry, ordered by name. The MCP client uses it alone, because the
// Buzz-implemented spell modules import the wider host and do not belong there.
func hostModuleBinds(modules ffi.Set) []buzz.Module {
	names := make([]string, 0, len(modules))
	for name := range modules {
		names = append(names, name)
	}
	slices.Sort(names)

	mods := make([]buzz.Module, 0, len(names))
	for _, name := range names {
		reg := modules[name]
		labels := []string{labelMagus}
		if reg.Capabilities.Has(ffi.WASM) {
			labels = append(labels, labelWASM)
		}
		// The registry key is the identifier the module BINDS as; reg.Path is what
		// an import line spells when the two differ (`json` bound from
		// `encoding/json`). Buzz resolves a native module by full path and defines
		// it under the basename, so registering at the path is what makes
		// `import "encoding/json"` resolve while call sites keep writing `json\parse`.
		importPath := name
		if reg.Path != "" {
			importPath = reg.Path
		}
		mods = append(mods, buzz.Module{
			Name:   importPath,
			Labels: labels,
			Bind: func(s *buzz.Session, env buzz.ModuleEnv) error {
				mod := reg.Register(env.Ctx, s)
				// http keeps two byte-level companions that no descriptor can yet
				// declare: byteSize and upload_chunked. crypto no longer needs any:
				// its HMAC and base64 methods became declared std.Module methods once
				// TypeByteSlice existed, and this hook shrank by one domain as a result.
				if name == "http" {
					registerHTTPBytes(mod)
				}
				// Layer this module's DECLARATIONS on as a source companion: the same
				// "native value + declaration source under one import path" mechanism
				// crypto/io already use for their own signatures (see
				// gopherbuzz/session.go's resolveImport). They carry the return-type
				// mirrors and an extern per method, so every call through this module
				// types against a real signature instead of Unknown.
				// Read the declarations by NAME (moduledecls writes one flat file per
				// module, gen/decls/json.buzz) but register them under the IMPORT
				// PATH, because resolveImport looks them up by the path the import
				// line spelled.
				if src, ok := spell.ModuleDecls(name); ok {
					s.SetModuleDecls(importPath, src)
				}
				// The declarations may import a nested namespace, magus/agent.
				if err := spell.SetNamespaceDecls(s); err != nil {
					return err
				}
				// Buzz's stdlib may already own this bare name (os, fs, crypto): take
				// its members onto the magus module so callers see the union (magus
				// wins on the few shared keys, e.g. os.exit/fs.exists, its forms
				// being sandbox- and context-aware). The magus map is the one
				// registered either way, so the session owns what it reads and the
				// stdlib map it no longer needs dies with the session.
				if base, ok := s.NativeModule(importPath); ok {
					mergeModuleMapMissing(mod, base)
				}
				s.SetNativeModule(importPath, mod)
				return nil
			},
		})
	}
	return mods
}

// pureStdlib names the Buzz stdlib modules both MCP Buzz tools provide: pure
// compute, with no filesystem, process, reflection, FFI or test harness.
var pureStdlib = []string{"std", "math", "crypto", "serializecore", "serialize", "buffer"}

// PureStdlib splits the Buzz stdlib for the MCP Buzz tools. provide is what both
// install. withheld is every other stdlib module name, which each tool refuses
// with its own reason rather than letting it read as a missing file import.
func PureStdlib() (provide []buzz.Module, withheld []string) {
	for _, module := range buzzstd.Modules {
		if slices.Contains(pureStdlib, module.Name) {
			provide = append(provide, module)
		} else {
			withheld = append(withheld, module.Name)
		}
	}
	return provide, withheld
}

// clientWithheld are the magus\ members the MCP client does not offer: cmd runs an
// arbitrary magus command line, and pry reads stdin and writes stdout, which in the
// worker are the request and response channels.
var clientWithheld = []string{"cmd", "pry"}

// clientHostModules is the host-module set the MCP client tool provides: every
// module marked WASM (pure compute) except env, which reads the process environment.
func clientHostModules() ffi.Set {
	out := make(ffi.Set, len(bridge.Modules))
	for name, reg := range bridge.Modules {
		if name == "env" || !reg.Capabilities.Has(ffi.WASM) {
			continue
		}
		out[name] = reg
	}
	return out
}

// ClientDeniedImportPaths are the import paths the MCP client tool refuses, with
// a reason, rather than leaving them to read as a missing file import: every host
// and stdlib module outside magus\, PureStdlib and clientHostModules.
func ClientDeniedImportPaths() []string {
	allowed := map[string]bool{"magus": true}
	provide, withheld := PureStdlib()
	for _, module := range provide {
		allowed[module.Name] = true
	}
	for name, reg := range clientHostModules() {
		allowed[cmp.Or(reg.Path, name)] = true
	}
	var denied []string
	for name, reg := range bridge.Modules {
		if path := cmp.Or(reg.Path, name); !allowed[path] {
			denied = append(denied, path)
		}
	}
	for _, name := range withheld {
		if !allowed[name] {
			denied = append(denied, name)
		}
	}
	slices.Sort(denied)
	return slices.Compact(denied)
}

// InstallClient binds the MCP client's modules into sess: magus\ without the
// clientWithheld members, PureStdlib, and clientHostModules. Nothing that touches
// the filesystem, process, network or environment is installed. out receives
// std.print.
func InstallClient(ctx context.Context, sess *buzz.Session, out io.Writer) error {
	env := buzz.ModuleEnv{Ctx: ctx, Out: out}
	stdlib, _ := PureStdlib()
	if err := sess.Provide(env, stdlib...); err != nil {
		return err
	}
	if err := sess.Provide(env, hostModuleBinds(clientHostModules())...); err != nil {
		return err
	}
	sess.SetModuleDecls(result.ModulePath, result.Source)
	sess.SetNativeModule("magus", assembleMagus(ctx, sess, interp.NewHostCallObserver(ctx), false, scriptMode, clientWithheld...))
	return spell.DeclareMagusTypes(sess, func(member string) bool { return !slices.Contains(clientWithheld, member) })
}

// PreludeOption is preludeOption for a caller outside this package.
func PreludeOption() (buzz.Option, error) { return preludeOption() }

// preludeOption names Result and Diagnostic bare in the session it is given to.
func preludeOption() (buzz.Option, error) {
	p, err := result.Prelude()
	if err != nil {
		return nil, fmt.Errorf("result prelude: %w", err)
	}
	return buzz.WithPrelude(p), nil
}

// mergeModuleMapMissing copies into dst every key of src that dst lacks, so dst
// keeps winning where the two overlap.
func mergeModuleMapMissing(dst, src vm.Value) {
	for _, k := range src.MapKeys() {
		if _, taken := dst.MapGet(k); taken {
			continue
		}
		if v, ok := src.MapGet(k); ok {
			dst.MapSet(k, v)
		}
	}
}

// moduleConfig is the resolved options for one RegisterModules call.
type moduleConfig struct {
	modules ffi.Set
	// scriptOut is where std.print goes. Defaults to STDERR: under `magus run` a
	// magusfile's print is human output like every other thing magus says, and
	// stdout carries the structured answer (-o json|yaml|jsonl|template) alone. A
	// magusfile with a print in it would otherwise emit a document no parser
	// accepts. `magus buzz` overrides it: there the script IS the program, so its
	// output is the command's output.
	scriptOut io.Writer
}

// ModuleOption configures one registration of the host modules.
type ModuleOption func(*moduleConfig)

// WithModules replaces the default host-module set for one session. It is the
// test seam for a fake fs/http/vcs module; callers use registry.Modules.With to
// replace only the capability they need without mutating global state.
func WithModules(modules ffi.Set) ModuleOption {
	return func(c *moduleConfig) { c.modules = modules }
}

// WithScriptOutput sends std.print to w instead of the default stderr. `magus buzz`
// passes stdout: it runs a script as a program, so the script's output is the
// command's output rather than commentary alongside one.
func WithScriptOutput(w io.Writer) ModuleOption {
	return func(c *moduleConfig) { c.scriptOut = w }
}

// RegisterModules installs the shared Buzz modules: Buzz's own stdlib, the magus
// testing extensions (assert/suite), and every magus module (hostreg.Modules)
// layered on top of the same bare names. It is the full module set a standalone
// script sees, shared by the magusfile engine (which then adds the magus.*
// namespace and the Target/Charm source types on top) and the `magus buzz`
// runner, so the two never drift.
func RegisterModules(ctx context.Context, sess *buzz.Session, opts ...ModuleOption) {
	cfg := moduleConfig{modules: bridge.Modules, scriptOut: os.Stderr}
	for _, opt := range opts {
		opt(&cfg)
	}
	// Buzz's stdlib provides the base modules; the magus modules then layer onto
	// the same bare names (their Bind reads back and merges) or install fresh. One
	// registration path: gopherbuzz's stdlib and magus's own modules are both
	// buzz.Modules applied through Session.Provide.
	//
	// A print goes to the captured stdout on ctx when there is one: a target's print is
	// its output, withheld, streamed and stored under its ref like a subprocess's.
	env := buzz.ModuleEnv{Ctx: ctx, OutFunc: func(ctx context.Context) io.Writer {
		if stdout, _, ok := spawn.CapturedOutput(ctx); ok {
			return stdout
		}
		return cfg.scriptOut
	}}
	_ = sess.Provide(env, buzzstd.Modules...)
	// The guard evaluates source, which reads the prelude's import of result.
	sess.SetModuleDecls(result.ModulePath, result.Source)
	guardUpstreamStdlib(sess)
	_ = sess.Provide(env, magusModules(cfg.modules)...)
}

// registerMagusModules installs the magus modules a Buzz session sees. Buzz's
// own stdlib sits under bare names (so a magusfile or spell may `import "std"` /
// `import "serialize"` / `import "io"`). The magus modules layer on top
// of those same bare names: `import "os"` carries Buzz's os plus proc.exec/which/…,
// and modules Buzz's stdlib lacks (http, vcs, archive, env, time, …) become new
// bare imports. The result is one superset, no separate `magus/extra`
// aggregate. Shared by the magusfile binding path (registerAllBuzz) and the spell
// function path (execSpellSource), so both paths stay in lock-step.
func registerMagusModules(ctx context.Context, sess *buzz.Session) error {
	RegisterModules(ctx, sess)
	return registerSpellSourceModules(sess)
}

// registerSpellSourceModules installs every source-only Buzz module a spell (or
// magusfile) imports for its value types:
//
//   - magus/spell (spell.SpellModulePath): the canonical Target/Command/Service/
//     Charm/PatchOp types a spell op WRITES. Kept separate from the base host
//     modules because a plain script needs none of these until it imports a spell
//     module.
//   - magus/charm: the pure-Buzz patch constructors.
//   - magus/harness: the quoting and hook-command builders a harness spell renders with.
//   - magus/lint: the Finding a Buzz lint rule returns.
//   - magus: spell.MagusDeclSource, the declarations for the magus namespace itself. The
//     namespace VALUE is a native module registered elsewhere (registerAllBuzz,
//     RegisterMagusNamespace); only its types are declared here.
//
// It is layered on top of RegisterModules by the magusfile runtime and,
// deliberately, by `magus buzz` so a spell file and its `test "..." {}` blocks run
// under `magus buzz -t` with the same modules the engine loads them with.
func registerSpellSourceModules(sess *buzz.Session) error {
	RegisterSpellDecls(sess)
	return DeclareMagusTypes(sess)
}

// RegisterSpellDecls stores the spell, charm, harness and lint declaration source.
// Storing it does not parse it: a declaration module is parsed when something
// imports it. DeclareMagusTypes is the parse, and it is separate because a
// closed script (a guard hook) never imports magus and should not pay for the
// mirrors on every tool call.
func RegisterSpellDecls(sess *buzz.Session) {
	sess.SetModuleDecls(spell.SpellModulePath, spell.SpellModuleSource)
	sess.SetModuleDecls(spell.CharmModulePath, spell.CharmModuleSource)
	sess.SetModuleDecls(spell.HarnessModulePath, spell.HarnessModuleSource)
	sess.SetModuleDecls(spell.LintModulePath, spell.LintModuleSource)
}

// buzzLogFunction builds the Buzz trampoline for magus.<level>(msg, fields?). It routes
// through the shared emitMagusLog so every host log path formats identically.
func buzzLogFunction(level slog.Level) func(context.Context, []vm.Value) (vm.Value, error) {
	return func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		emitMagusLog(ctx, level, argString(args, 0), argStringMap(args, 1))
		return vm.Null, nil
	}
}

// MagusModuleKeys returns the member names of the magus.* module as the real
// Buzz bindings register them. It exists so the wasm playground
// (internal/playground), which keeps a SEPARATE recording implementation of
// this same module, can diff against the source of truth in a guard test —
// the two host implementations must not silently drift.
func MagusModuleKeys() ([]string, error) {
	sess, err := keysSession()
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(magusNativeModule(sess).MapKeys(), spell.IsMagusEnum), nil
}

// keysSession is the session whose registered magus module the key readers list.
func keysSession() (*buzz.Session, error) {
	prelude, err := preludeOption()
	if err != nil {
		return nil, err
	}
	sess := buzz.NewSession(context.Background(), buzz.WithEmbedded(), prelude)
	if err := registerAllBuzz(context.Background(), sess, map[string]vm.Callable{}, map[string]vm.Value{}, true); err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("bindings: %w", err)
	}
	return sess, nil
}

// magusNativeModule is the registered magus module value, and a missing one is a
// panic rather than a zero value: both readers below exist to catch drift, and a zero
// map would report an empty member list as agreement.
func magusNativeModule(sess *buzz.Session) vm.Value {
	mod, ok := sess.NativeModule("magus")
	if !ok {
		panic("bindings: the magus module is not registered; registerAllBuzz must run first")
	}
	return mod
}

// MagusNamespaceKeys returns the member names bound inside one of magus's nested
// namespaces (`magus\\cache`, `magus\\secret`), or nil when no such member exists or
// it is not a map.
//
// Same role as MagusModuleKeys one level down: std declares these as a Namespace
// rendering to an object with static extern methods, and nothing but a test connects
// that declaration to the map buildMagus actually assembles.
func MagusNamespaceKeys(name string) ([]string, error) {
	sess, err := keysSession()
	if err != nil {
		return nil, err
	}
	nested, ok := magusNativeModule(sess).MapGet(name)
	if !ok || !nested.IsMap() {
		return nil, nil
	}
	return nested.MapKeys(), nil
}

// RunScriptMain evaluates file in dir in-process and calls its main, returning what it
// printed, the warnings its compilation raised, and the error that ended it. Nothing here
// writes or exits: all three are the caller's to report. A main that returns a non-zero
// int is an error, as it is an exit status under `magus buzz`.
//
// The session is built as `magus buzz <file>` builds one (same modules, same strict parse
// mode, warnings drained after Exec and before main, `fun main() > int` read rather than
// discarded), so a script cannot behave one way there and another way here. Two
// differences remain, both deliberate:
//
//   - std.print goes to a buffer, not stdout. That is the transport for a caller such as
//     magus diff's advisors, which reads sections back out of the lines a script printed.
//   - the include path is set on the session rather than through BUZZ_INCLUDE_PATH, so
//     the script's view of the filesystem stays out of the process environment.
//
// Not safe for concurrent use with anything that reads the process environment the
// script's caller set up for it.
func RunScriptMain(ctx context.Context, dir, file string) (string, []string, error) {
	src, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		return "", nil, err
	}
	prelude, err := preludeOption()
	if err != nil {
		return "", nil, err
	}
	sess := buzz.NewSession(ctx, prelude)
	defer func() { _ = sess.Close() }()
	sess.SetIncludeDirs([]string{dir})

	var out bytes.Buffer
	RegisterModules(ctx, sess, WithScriptOutput(&out))
	RegisterMagusNamespace(ctx, sess)
	if err := registerSpellSourceModules(sess); err != nil {
		return "", nil, err
	}

	if err := sess.Exec(ctx, string(src)); err != nil {
		return out.String(), nil, err
	}
	// Exec never fails on a parse or check diagnostic (BZZ3001 unused import, and the
	// rest), so they are collected here rather than trusted to a green run.
	var warnings []string
	for _, w := range sess.Warnings() {
		w.File = file
		warnings = append(warnings, w.String())
	}

	mainFn := sess.GetGlobal("main")
	if !mainFn.IsFun() {
		return out.String(), warnings, fmt.Errorf("no main() to run (define `fun main() > void` or `fun main() > int`)")
	}
	ret, err := sess.CallValue(ctx, mainFn, []vm.Value{vm.ListValue(nil)})
	if err != nil {
		return out.String(), warnings, err
	}
	if ret.IsInt() && ret.AsInt() != 0 {
		return out.String(), warnings, fmt.Errorf("main() returned %d (non-zero means the script failed)", ret.AsInt())
	}
	return out.String(), warnings, nil
}
