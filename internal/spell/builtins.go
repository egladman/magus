package spell

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/internal/parsecache"
	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/result"
	spells "github.com/egladman/magus/libs/spell"
)

//go:generate go run ../../cmd/magus-utils types -type Path -out gen/types/path.buzz
//go:generate go run ../../cmd/magus-utils types -type Install -out gen/types/install.buzz
//go:generate go run ../../cmd/magus-utils types -type Manifest -out gen/types/manifest.buzz
//go:generate go run ../../cmd/magus-utils types -type Target -out gen/types/target.buzz
//go:generate go run ../../cmd/magus-utils types -type PatchOp -out gen/types/patchop.buzz
//go:generate go run ../../cmd/magus-utils types -type Charm -out gen/types/charm.buzz
//go:generate go run ../../cmd/magus-utils types -type VersionKey -out gen/types/versionkey.buzz
//go:generate go run ../../cmd/magus-utils types -type VersionBounds -out gen/types/versionbounds.buzz
//go:generate go run ../../cmd/magus-utils types -type Tool -out gen/types/tool.buzz
//go:generate go run ../../cmd/magus-utils types -type SandboxAllow -out gen/types/sandboxallow.buzz
//go:generate go run ../../cmd/magus-utils types -type SandboxEnv -out gen/types/sandboxenv.buzz
//go:generate go run ../../cmd/magus-utils types -type SandboxCache -out gen/types/sandboxcache.buzz
//go:generate go run ../../cmd/magus-utils types -type Sandbox -out gen/types/sandbox.buzz
//go:generate go run ../../cmd/magus-utils types -type CommentBlock -out gen/types/commentblock.buzz
//go:generate go run ../../cmd/magus-utils types -type Quote -out gen/types/quote.buzz
//go:generate go run ../../cmd/magus-utils types -type CommentSyntax -out gen/types/commentsyntax.buzz
//go:generate go run ../../cmd/magus-utils types -type Language -out gen/types/language.buzz
//go:generate go run ../../cmd/magus-utils types -type Secret -out gen/types/secret.buzz
//go:generate go run ../../cmd/magus-utils types -type Hint -out gen/types/hint.buzz
//go:generate go run ../../cmd/magus-utils types -type Command -out gen/types/command.buzz
//go:generate go run ../../cmd/magus-utils types -type Service -out gen/types/service.buzz
//go:generate go run ../../cmd/magus-utils types -type SymbolIndexer -out gen/types/symbolindexer.buzz
//go:generate go run ../../cmd/magus-utils types -type Project -out gen/types/project.buzz
//go:generate go run ../../cmd/magus-utils types -type DiscoveryFile -out gen/types/discoveryfile.buzz
//go:generate go run ../../cmd/magus-utils types -type DiscoveryQuery -out gen/types/discoveryquery.buzz
//go:generate go run ../../cmd/magus-utils types -type DiscoveryGap -out gen/types/discoverygap.buzz
//go:generate go run ../../cmd/magus-utils types -type DiscoveredProject -out gen/types/discoveredproject.buzz
//go:generate go run ../../cmd/magus-utils types -type ReleaseCycle -out gen/types/releasecycle.buzz
//go:generate go run ../../cmd/magus-utils types -type Lifecycle -out gen/types/lifecycle.buzz

// Builtins is the built-in spell registry, keyed by runtime spell name (spells.Descriptor.Name,
// e.g. "go"), loaded once. This is the registry callers use: users refer to a
// spell by its name, and registration is by name. The source directory a spell was
// authored in (e.g. "golang" for "go") has no runtime presence.
func Builtins() map[string]spells.Descriptor { return shipped().builtins }

// ShippedDir returns the directory of spells.Shipped() that holds the spell name. A
// built-in is found by its registered name (go is golang); a spell that ships only as
// source is found by its directory path under spells/ (endoflife-date, cursor/harness).
func ShippedDir(name string) (string, bool) {
	dirs := shipped().dirs
	if dir, ok := dirs[name]; ok {
		return dir, true
	}
	if slices.Contains(slices.Collect(maps.Values(dirs)), name) {
		return "", false // golang is the go built-in's directory, not a spell named golang
	}
	if _, ok := spells.EntryPath(name); !ok {
		return "", false
	}
	return name, true
}

// BuiltinsHash is the SHA-256 of a stable serialization of the built-in registry,
// hex-encoded; it changes when any built-in spell's spec changes (mixed into cache
// keys). Hashing the resolved registry rather than the source keeps it tied to spell
// semantics, not to a comment edit.
var BuiltinsHash = sync.OnceValue(func() string {
	b, err := codecjson.Marshal(Builtins())
	if err != nil {
		panic("magus/spell: marshal builtin spells: " + err.Error())
	}
	h := sha256.New()
	_, _ = h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
})

// BuiltinOps returns each built-in spell's op names keyed by runtime spell name. It is
// all the dry-run tracer needs to build spell stubs without depending on the
// full spells.Descriptor; derived from Builtins() so it cannot drift from the registry.
func BuiltinOps() map[string][]string {
	b := Builtins()
	out := make(map[string][]string, len(b))
	for name, spec := range b {
		out[name] = spec.OpNames()
	}
	return out
}

// shippedSpells is what loading spells.Shipped() found.
type shippedSpells struct {
	builtins   map[string]spells.Descriptor
	dirs       map[string]string // built-in name -> its directory
	sourceOnly map[string]string // directory -> why it is not a built-in
}

var shipped = sync.OnceValue(loadShipped)

// loadShipped compiles each built-in shipped spell into a spells.Descriptor. A spell
// importing a host module (endoflife-date imports http) or nested under a directory
// (cursor/harness) ships as source only. It panics on failure: a broken build.
func loadShipped() shippedSpells {
	entries, err := fs.ReadDir(spells.Shipped(), ".")
	if err != nil {
		panic("magus/spell: read shipped spells: " + err.Error())
	}
	// This runs once, lazily, off a process-init background ctx that carries no
	// telemetry provider, so the warm recording below is nil-gated to a no-op today;
	// withBuiltinResolve keeps the resolve "builtin" attribute correct should a
	// provider-carrying ctx ever drive this path.
	ctx := context.WithValue(context.Background(), builtinCtxKey{}, true)
	p := providerFromContext(ctx)
	out := shippedSpells{builtins: map[string]spells.Descriptor{}, dirs: map[string]string{}, sourceOnly: map[string]string{}}
	for _, e := range entries {
		dir := e.Name()
		entry, ok := spells.EntryPath(dir)
		if !ok {
			continue
		}
		src, err := fs.ReadFile(spells.Shipped(), entry)
		if err != nil {
			panic(fmt.Sprintf("magus/spell: read shipped spell %s: %s", dir, err.Error()))
		}
		local, err := shippedLocalModules(dir)
		if err != nil {
			panic(fmt.Sprintf("magus/spell: read shipped spell %s: %s", dir, err.Error()))
		}
		start := time.Now()
		spec, err := compileBuiltin(ctx, string(src), local)
		if hostErr := new(hostImportError); errors.As(err, hostErr) {
			out.sourceOnly[dir] = fmt.Sprintf("imports %q, a host module a built-in cannot", hostErr.module)
			continue
		}
		if err != nil {
			panic(fmt.Sprintf("magus/spell: load built-in %s: %s", dir, err.Error()))
		}
		if prev, dup := out.dirs[spec.Name]; dup {
			panic(fmt.Sprintf("magus/spell: spells/%s and spells/%s both register %q", prev, dir, spec.Name))
		}
		if p != nil {
			p.RecordBuzzSpellBuiltinsWarm(ctx, time.Since(start).Seconds(), spec.Name)
		}
		out.builtins[spec.Name] = spec
		out.dirs[spec.Name] = dir
	}
	return out
}

// hostImportError is a spell source importing a module the built-in session does not
// offer. It wraps the session's BZZ2001.
type hostImportError struct {
	module string
	err    error
}

func (e hostImportError) Error() string {
	return fmt.Sprintf("imports %q, a host module, so it is not a built-in: %v", e.module, e.err)
}

func (e hostImportError) Unwrap() error { return e.err }

// builtinParseModules are the host modules a built-in spell may import, by import path to
// registry name: the ones its discover_projects parses the go.mod, package.json or
// Cargo.toml it is handed with. Each computes over its arguments alone.
var builtinParseModules = map[string]string{
	"path":          "path",
	"encoding/json": "json",
	"encoding/yaml": "yaml",
	"encoding/toml": "toml",
}

// declareParseModules types builtinParseModules for the checker and binds each as an
// empty module. Loading a built-in calls only its mgs_ functions, which use none of them;
// discover_projects runs in a session that binds the real modules. internal/spell cannot
// bind those itself: the registry imports std, whose tests import this package.
func declareParseModules(sess *buzz.Session) {
	for importPath, name := range builtinParseModules {
		if decls, ok := ModuleDecls(name); ok {
			sess.SetModuleDecls(importPath, decls)
		}
		if _, ok := sess.NativeModule(importPath); !ok {
			sess.SetNativeModule(importPath, vm.NewMap())
		}
	}
}

// compileBuiltin runs src in a session offering the spell type modules,
// builtinParseModules and local, and resolves it. Any other import is a hostImportError.
// The session reads no file, so local holds each module beside src by import path.
func compileBuiltin(ctx context.Context, src string, local map[string]string) (spells.Descriptor, error) {
	prelude, err := result.Prelude()
	if err != nil {
		return spells.Descriptor{}, err
	}
	sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithoutFileImports(), buzz.WithParseCache(parsecache.Shared()), buzz.WithPrelude(prelude))
	defer func() { _ = sess.Close() }()
	sess.SetModuleDecls(SpellModulePath, SpellModuleSource)
	sess.SetModuleDecls(CharmModulePath, CharmModuleSource)
	sess.SetModuleDecls(HarnessModulePath, HarnessModuleSource)
	sess.SetModuleDecls(LintModulePath, LintModuleSource)
	sess.SetModuleDecls(result.ModulePath, result.Source)
	for importPath, module := range local {
		sess.SetModuleDecls(importPath, module)
	}
	declareParseModules(sess)
	var unresolved string
	sess.SetModuleResolver(func(importPath string) (vm.Value, bool) {
		if unresolved == "" {
			unresolved = importPath
		}
		return vm.Null, false
	})
	if err := sess.Exec(ctx, src); err != nil {
		if unresolved != "" && errors.Is(err, buzz.UnresolvedImport) {
			return spells.Descriptor{}, hostImportError{module: unresolved, err: err}
		}
		return spells.Descriptor{}, err
	}
	r, err := Resolve(ctx, sess, src)
	if err != nil {
		return spells.Descriptor{}, err
	}
	// A built-in carries no asset filesystem to read its policy's module from at claim
	// time, so the descriptor carries that module's source.
	if p := r.SlotPolicy; p != nil && p.Module != "" {
		if module, ok := local[p.Module]; ok {
			r.SlotPolicy = &spells.SlotPolicySource{Func: p.Func, Source: module}
		}
	}
	return r.Descriptor()
}

// shippedLocalModules is the source of each module beside dir's spell.buzz in
// spells.Shipped(), keyed by the local import path that reaches it.
func shippedLocalModules(dir string) (map[string]string, error) {
	entries, err := fs.ReadDir(spells.Shipped(), dir)
	if err != nil {
		return nil, err
	}
	local := map[string]string{}
	for _, e := range entries {
		name, isBuzz := strings.CutSuffix(e.Name(), ".buzz")
		if e.IsDir() || !isBuzz || name == "spell" || strings.HasSuffix(name, "_test") {
			continue
		}
		data, err := fs.ReadFile(spells.Shipped(), path.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		local["./"+name] = string(data)
	}
	return local, nil
}

// MagusContextSource mirrors the two maps a target receives: magus\Context, and the
// magus\Exec its withEnv and withCwd return. A variadic member is `any`, since a Buzz fun
// has no variadic parameter; the file footprint takes a list for that reason. Exec
// carries no declaration members, so `ctx.withEnv({...}).readsFiles([...])` fails the
// check rather than at run time.
const MagusContextSource = `export object Exec {
    env: {str: str}? = null,
    cwd: str? = null,

    extern fun withEnv(env: {str: str}) > Exec;
    extern fun withCwd(dir: str) > Exec;
}

export object Context {
    needs: any = null,
    glob: any = null,
    envInputs: any = null,
    observes: any = null,

    // Declares the files this target reads: each is part of its cache key. Paths are
    // globs relative to the project; "!" excludes, and <alias>.file("x") names a file of
    // an imported project. Calls accumulate.
    extern fun readsFiles(paths: [str]) > void;
    // Declares the files this target writes. By default it produces them: magus owns
    // them, keeps them out of the source hash, replays them on a cache hit and deletes
    // them in magus clean. With editsExistingSource: true the target edits files it does
    // not own: they must already exist, are part of its source hash, are never replayed
    // on a cache hit and never deleted by magus clean. Calls accumulate, and one path
    // declared in both modes is an error (MGS1053).
    extern fun writesFiles(paths: [str], editsExistingSource: bool = false) > void;
    extern fun uses(resource: any, body: fun () > void) > void;
    extern fun hasCharm(name: str) > bool;
    extern fun narrowed() > bool;
    // The slots the step's seat grants. Raises outside a seat.
    extern fun slots() > int;
    // A deviation ledger let this target pass with count findings. The run
    // result reads permitted rather than pass, and it is never cached.
    extern fun permitted(count: int) > void;
    extern fun withEnv(env: {str: str}) > Exec;
    extern fun withCwd(dir: str) > Exec;
}
`

// MagusDeclSource is the whole magus\ declaration text: the generated mirrors and
// externs, then the shapes no method signature reaches. TargetRun and Run are
// annotate-only, and TargetRun precedes Run, which lists it. Context and Exec are built
// by the host for each target rather than returned.
func MagusDeclSource() string {
	decls, ok := ModuleDecls("magus")
	if !ok {
		panic("spell: generated magus declarations are missing; run `magus run generate`")
	}
	return strings.Join([]string{decls, TargetRunSource, RunSource, MagusContextSource}, "\n")
}

// DeclareMagusTypes declares every magus\ type into sess and binds the runtime
// definition of each record and enum, so `magus\T{...}` constructs.
//
// implements reports whether the magus module provides a member; the extern of one it does
// not is dropped, so the check refuses the call instead of the run failing. nil keeps
// every extern. Register the magus module first, or its enums miss it.
//
// The declarations are eager rather than collected at `import "magus"`: collection
// order is precedence order, and mirrors with generic names (Node, Path, Graph) must
// stay beneath a program's own type of the same name.
//
// A record that cannot be defined is an error naming the record and
// its BZZ code, never a silent fall back to annotate-only records.
func DeclareMagusTypes(sess *buzz.Session, implements func(member string) bool) error {
	decls := MagusDeclSource()
	if implements != nil {
		decls = filterMagusDecls(decls, implements)
	}
	if err := SetNamespaceDecls(sess); err != nil {
		return err
	}
	namespaces, err := magusNamespaces(decls)
	if err != nil {
		return err
	}
	// A default such as magus\vcs\Checkpoint{} compiles at the literal, which
	// fills its fields only from a type declared under its namespace.
	for _, ns := range namespaces {
		if err := sess.DeclareNamespaceTypes(ns.name, ns.src); err != nil {
			return err
		}
	}
	sess.DeclareModuleTypes("magus", decls)
	return bindMagusRecords(sess, decls)
}

// filterMagusDecls removes unavailable native forwards and the generated record
// methods that call them. Generated forwards contain one call and a closing brace
// on its own indented line; keeping the record's fields still lets pure hosts use it.
func filterMagusDecls(decls string, implements func(string) bool) string {
	var out strings.Builder
	var object string
	var dropping bool
	for line := range strings.SplitSeq(decls, "\n") {
		if rest, ok := strings.CutPrefix(line, "export object "); ok {
			object, _, _ = strings.Cut(rest, " ")
		}
		if dropping {
			if line == "    }" {
				dropping = false
			}
			continue
		}
		if rest, ok := strings.CutPrefix(line, "    fun "); ok {
			name, _, _ := strings.Cut(rest, "(")
			if !implements(fmt.Sprintf("magus__%s__%s", object, name)) {
				dropping = true
				continue
			}
		}
		rest, extern := strings.CutPrefix(line, "export extern fun ")
		if !extern {
			rest, extern = strings.CutPrefix(line, "extern fun ")
		}
		if extern {
			if name, _, _ := strings.Cut(rest, "("); !implements(name) {
				continue
			}
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.String()
}

// IsMagusEnum reports whether name is an enum the magus declarations define.
// DeclareMagusTypes sets each one on the magus module, where it is a type, not a member.
func IsMagusEnum(name string) bool {
	records, _ := magusRecords()
	return slices.ContainsFunc(records, func(r magusRecord) bool { return r.enum && r.name == name })
}

type magusRecord struct {
	name   string
	value  vm.Value
	enum   bool
	extern bool   // a private extern an object method calls
	src    string // the declaration's own text
	// namespace is the nested namespace declaring it, "" for magus.
	namespace string
}

// magusRecords holds a runtime definition for every plain record and enum the magus
// declarations define. The module is native, so no import executes its declarations, and
// `magus\DirsOptions{...}` would otherwise type-check and then fail with "unknown object
// type". Sessions with no magus module share it.
// Each extern is a dispatchExtern.
var magusRecords = sync.OnceValues(func() ([]magusRecord, error) {
	return compileRecords(MagusDeclSource())
})

func compileRecords(decls string) ([]magusRecord, error) {
	body, out, err := recordDecls(decls)
	if err != nil {
		return nil, err
	}
	// Never closed: every later session reads these values, and Close would
	// release their heap slots out from under it.
	sess := buzz.NewSession(context.Background(), buzz.WithEmbedded())
	if err := SetNamespaceDecls(sess); err != nil {
		return nil, err
	}
	if !sess.HasModuleDecls(result.ModulePath) {
		sess.SetModuleDecls(result.ModulePath, result.Source)
	}
	for _, r := range out {
		if r.extern {
			sess.SetGlobal(r.name, dispatchExtern(r.name))
		}
	}
	if err := sess.Exec(context.Background(), body); err != nil {
		return nil, failingRecord(out, err)
	}
	nested, err := namespaceRecords(decls)
	if err != nil {
		return nil, err
	}
	out = append(out, nested...)
	if err := readRecordValues(sess, out); err != nil {
		return nil, err
	}
	return out, nil
}

// magusNamespace is a nested namespace the magus declarations import.
type magusNamespace struct {
	name string // as a script spells it, such as magus\vcs
	src  string // its declarations
}

// magusNamespaces are the nested namespaces decls imports, in import order.
func magusNamespaces(decls string) ([]magusNamespace, error) {
	prog, err := parsecache.Shared().ParseEmbedded(decls)
	if err != nil {
		return nil, err
	}
	var out []magusNamespace
	for _, stmt := range prog.Stmts {
		imp, ok := stmt.(*ast.ImportStmt)
		if !ok || !strings.HasPrefix(imp.Path, "magus/") {
			continue
		}
		src, ok := ModuleDecls(imp.Path)
		if !ok {
			return nil, fmt.Errorf("magus declarations import %s, which has none", imp.Path)
		}
		out = append(out, magusNamespace{name: strings.ReplaceAll(imp.Path, "/", `\`), src: src})
	}
	return out, nil
}

// namespaceRecords are the objects of each nested namespace decls imports,
// with no value yet. A magus record's default such as magus\vcs\Checkpoint{}
// builds one in the session that constructs the record.
func namespaceRecords(decls string) ([]magusRecord, error) {
	namespaces, err := magusNamespaces(decls)
	if err != nil {
		return nil, err
	}
	var out []magusRecord
	for _, ns := range namespaces {
		_, records, err := recordDecls(ns.src)
		if err != nil {
			return nil, fmt.Errorf("magus declarations of %s: %w", ns.name, err)
		}
		for _, r := range records {
			if !r.extern && !r.enum {
				out = append(out, magusRecord{name: r.name, namespace: ns.name})
			}
		}
	}
	return out, nil
}

// readRecordValues fills each record's value from the session that ran it.
// A nested namespace's object is read under the qualified key its import bound.
func readRecordValues(sess *buzz.Session, records []magusRecord) error {
	for i := range records {
		if records[i].extern {
			continue
		}
		key := records[i].name
		if records[i].namespace != "" {
			key = buzz.QualifiedTypeKey(records[i].namespace, records[i].name)
		}
		records[i].value = sess.GetGlobal(key)
		if records[i].value.IsNull() {
			return fmt.Errorf("magus declaration %s defined no runtime value", key)
		}
	}
	return nil
}

// failingRecord names the record each type error of the records falls in.
// It checks them whole, in one session: a record run without the ones below
// it fails on any type they declare. A failure the check does not place
// keeps whole.
func failingRecord(records []magusRecord, whole error) error {
	var body strings.Builder
	for _, r := range records {
		body.WriteString(r.src)
	}
	sess := buzz.NewSession(context.Background(), buzz.WithEmbedded())
	defer func() { _ = sess.Close() }()
	if err := SetNamespaceDecls(sess); err != nil {
		return err
	}
	if !sess.HasModuleDecls(result.ModulePath) {
		sess.SetModuleDecls(result.ModulePath, result.Source)
	}
	var problems []error
	for _, d := range sess.Diagnostics(body.String()) {
		if d.Severity != buzz.SeverityError {
			continue
		}
		if name, ok := recordAtLine(records, d.Line); ok {
			problems = append(problems, fmt.Errorf("magus record %s cannot be defined: %s", name, d))
		}
	}
	if len(problems) == 0 {
		return fmt.Errorf("magus records cannot be defined: %w", whole)
	}
	return errors.Join(problems...)
}

// recordAtLine is the record declared at line of the source records make up
// in order, counted from 1.
func recordAtLine(records []magusRecord, line int) (string, bool) {
	end := 0
	for _, r := range records {
		end += strings.Count(r.src, "\n")
		if line <= end {
			return r.name, line > 0
		}
	}
	return "", false
}

// RecordSource returns the part of a declaration source a session can run.
// That is its exported records and enums, first declaration of each name only,
// so several modules' declarations concatenated run as one.
// It keeps the private externs an object's methods call.
func RecordSource(decls string) (string, error) {
	body, _, err := recordDecls(decls)
	return body, err
}

func recordDecls(src string) (string, []magusRecord, error) {
	prog, err := parsecache.Shared().ParseEmbedded(src)
	if err != nil {
		return "", nil, err
	}
	lines := strings.Split(src, "\n")
	var body strings.Builder
	var out []magusRecord
	seen := map[string]bool{}
	// A record names a nested namespace's type only through the import, so
	// the first record carries every import with it.
	var imports strings.Builder
	for _, stmt := range prog.Stmts {
		if imp, ok := stmt.(*ast.ImportStmt); ok && !seen["import "+imp.Path] {
			seen["import "+imp.Path] = true
			fmt.Fprintf(&imports, "import %q;\n", imp.Path)
		}
	}
	for i, stmt := range prog.Stmts {
		r, ok := declRecord(stmt)
		if !ok || seen[r.name] {
			continue
		}
		seen[r.name] = true
		end := len(lines)
		if i+1 < len(prog.Stmts) {
			end = ast.NodePos(prog.Stmts[i+1]).Line - 1
		}
		r.src = strings.Join(lines[ast.NodePos(stmt).Line-1:end], "\n") + "\n"
		if len(out) == 0 {
			r.src = imports.String() + r.src
		}
		body.WriteString(r.src)
		out = append(out, r)
	}
	return body.String(), out, nil
}

// declRecord is the record stmt declares, and false for one no session runs.
func declRecord(stmt ast.Node) (magusRecord, bool) {
	switch d := stmt.(type) {
	case *ast.ObjectDecl:
		return magusRecord{name: d.Name}, d.IsExported && !d.IsProtocol && len(d.StaticFields) == 0 &&
			!slices.ContainsFunc(d.Methods, func(m *ast.FunDecl) bool { return m.IsStatic || m.IsExtern })
	case *ast.EnumDecl:
		return magusRecord{name: d.Name, enum: true}, d.IsExported
	case *ast.FunDecl:
		return magusRecord{name: d.Name, extern: true}, d.IsExtern && !d.IsExported
	}
	return magusRecord{}, false
}

// bindMagusRecords binds every magus record and enum under its bare name, which is
// what `magus\T{...}` constructs at run time, and sets each enum on the magus module so
// `magus\E.case` and an inferred `.case` argument resolve. A name the session already
// binds keeps its binding, as a program's own type outranks a mirror in the checker.
//
// A declaration that does not run is an error. Annotate-only records
// surfaced later as "has no definition to construct".
//
// The full declarations run once per process. Their methods find the calling
// session's magus module at call time (dispatchExtern); a filtered set runs
// again in each session.
func bindMagusRecords(sess *buzz.Session, decls string) error {
	mod, hasModule := sess.NativeModule("magus")
	if decls == MagusDeclSource() {
		records, err := magusRecords()
		if err != nil {
			return err
		}
		bindRecords(sess, mod, hasModule, records)
		return nil
	}
	_, records, err := recordDecls(decls)
	if err != nil {
		return err
	}
	nested, err := namespaceRecords(decls)
	if err != nil {
		return err
	}
	if records, err = sessionRecords(sess, mod, append(records, nested...)); err != nil {
		return err
	}
	bindRecords(sess, mod, hasModule, records)
	return nil
}

// dispatchExtern is the private extern a shared record method calls. It runs
// the member of the magus module held by the session making the call.
func dispatchExtern(name string) vm.Value {
	return vm.DirectValue(name, func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		sess, err := buzz.SessionFromContext(ctx)
		if err != nil {
			return vm.Null, fmt.Errorf("magus record method %s: %w", name, err)
		}
		mod, ok := sess.NativeModule("magus")
		if !ok {
			return vm.Null, fmt.Errorf("magus record method %s: the session has no magus module", name)
		}
		member, ok := mod.MapGet(name)
		if !ok {
			return vm.Null, fmt.Errorf("magus record method %s: the magus module has no member %q", name, name)
		}
		return vm.CallDirect(ctx, member, args)
	})
}

// sessionRecords runs the records again in a child of sess, so a method's
// private extern calls the member of the module sess holds. Enums come from
// the same run: a field's default case is the one the session compares to.
func sessionRecords(sess *buzz.Session, mod vm.Value, shared []magusRecord) ([]magusRecord, error) {
	child := sess.NewChild()
	// Close only ends its context: sess owns what it defined.
	defer func() { _ = child.Close() }()
	if err := SetNamespaceDecls(child); err != nil {
		return nil, err
	}
	// A caller may declare result after this runs.
	if !child.HasModuleDecls(result.ModulePath) {
		child.SetModuleDecls(result.ModulePath, result.Source)
	}
	var body strings.Builder
	out := slices.Clone(shared)
	for _, r := range out {
		body.WriteString(r.src)
		if !r.extern {
			continue
		}
		member, ok := mod.MapGet(r.name)
		if !ok {
			return nil, fmt.Errorf("magus record methods: the magus module has no member %q", r.name)
		}
		child.SetGlobal(r.name, member)
	}
	if err := child.Exec(context.Background(), body.String()); err != nil {
		return nil, fmt.Errorf("magus record methods cannot be defined: %w", err)
	}
	if err := readRecordValues(child, out); err != nil {
		return nil, err
	}
	return out, nil
}

func bindRecords(sess *buzz.Session, mod vm.Value, hasModule bool, records []magusRecord) {
	globals := sess.Globals()
	for _, r := range records {
		if r.extern {
			continue
		}
		if r.namespace != "" {
			sess.SetGlobal(buzz.QualifiedTypeKey(r.namespace, r.name), r.value)
			continue
		}
		if _, bound := globals[r.name]; !bound {
			sess.SetGlobal(r.name, r.value)
		}
		if !r.enum {
			sess.SetGlobal(buzz.QualifiedTypeKey("magus", r.name), r.value)
		}
		if hasModule && r.enum {
			if _, taken := mod.MapGet(r.name); !taken {
				mod.MapSet(r.name, r.value)
			}
		}
	}
}
