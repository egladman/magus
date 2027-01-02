package buzz

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egladman/magus/libs/diagnostics"
	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/token"
	"github.com/egladman/magus/libs/gopherbuzz/types"
	vmpackage "github.com/egladman/magus/libs/gopherbuzz/vm"
)

// Session is a single Buzz execution context.
// Not safe for concurrent use; ensure one goroutine owns it at a time.
type Session struct {
	ctx    context.Context
	cancel context.CancelFunc
	env    *vmpackage.Env
	// owner holds every heap slot this session's values occupy. releaseOnClose
	// is off when someone else releases them: a parent session (withOwner) or
	// a caller that took the release (Keep).
	owner          *vmpackage.Owner
	releaseOnClose bool
	// released is set by the one release. Its slots may be reused afterwards, so a second
	// pass would free another holder's values and a call would run on dangling ones.
	released atomic.Bool
	targets  map[string]vmpackage.Callable
	tests    []TestEntry
	// unroot removes heldValues from the owner's roots. kept says a caller took
	// the release, so the session's values outlive Close.
	unroot func()
	kept   bool
	// exportedNames is every name any chunk exported, imports included. It answers
	// VISIBILITY: a name a flat import made private stays visible if another module
	// exported it.
	exportedNames map[string]bool
	// chunkDefined is the names the chunk runChunk last ran defined: its exports
	// and its private globals. An aliased import keeps these in its map even when
	// the parent already bound the name. The host-global snapshot copied into the
	// sub-session would otherwise hide that export and the alias would answer null.
	chunkDefined []string
	// rootExportedNames is the subset from chunks run outside an import. Exports()
	// answers with this, because its callers ask what a file OWNS: conflated, an
	// `import "lcov"` turned lcov's exports into the importer's targets (MGS1008).
	rootExportedNames map[string]bool
	// embedded relaxes the script-conformance rules upstream Buzz enforces (no
	// top-level control flow, labeled args). Default false (strict, like upstream);
	// the embedding hosts — REPL, magus eval, magusfile loading, the eval test
	// harness — set it via WithEmbedded because top-level statements are their whole
	// purpose. It is the explicit, named deviation from upstream.
	embedded bool
	// repl marks this session as an interactive REPL: one statement evaluated at a
	// time, each parsed independently. It suppresses the BZZ3001 unused-import
	// warning in Diagnostics (see checkShared), matching upstream Buzz, which gates
	// the same warning on `self.flavor != .Repl` (Parser.zig), because a binding
	// "unused so far" in one line may be used by a line not typed yet.
	// Default false; set via WithREPL. Distinct from embedded: magus eval and
	// magusfile loading are also embedded but are NOT a REPL (a whole file is known
	// up front, so "unused" there is a real finding).
	repl bool
	// curVM is the VM currently executing a chunk in this session, or nil between
	// runs. The debugger (debug.go) reads it for stack introspection, and the run
	// helpers set/restore it (save-and-restore so a pry() eval doesn't clobber the
	// paused outer VM). stepHook/stepMask carry a pending step hook onto each VM.
	curVM    *vmpackage.VM
	stepHook func(vmpackage.StepEvent, vmpackage.DebugFrame)
	stepMask vmpackage.StepMask
	// sourceFile is stamped onto Chunk.SourceFile by compileShared. Set by the
	// host (magus buzz -t --coverprofile) to the entry file under test. Cleared
	// for the duration of execImport so imported modules do not dilute an
	// entry-file coverprofile — they are measured when THEY are the -t subject.
	sourceFile string
	// lineCover, when set, observes every compiled chunk and receives line hits
	// via the step hook EnableLineCoverage installs. nil in normal runs.
	lineCover *LineCoverage
	// compileObserver, if set, is notified of this session's compile phase timings
	// (parse/check/compile) and import resolutions. nil in normal runs; the
	// per-phase fire is guarded by a nil check, so an unobserved session compiles
	// unchanged. See SetCompileObserver.
	compileObserver CompileObserver
	// entryFilter edits the entry program before its imports resolve, and
	// entryFilterID names it in bytecode keys. Cleared while an import loads, so
	// a module is never filtered. See SetEntryFilter.
	entryFilter   func(*ast.Program, ImportLookup)
	entryFilterID string
	// bytecodeStore, when set, keeps a compiled chunk for source this session
	// has already compiled. A later exec of the same source runs the chunk
	// instead of parsing and compiling it again. Nil compiles every time.
	bytecodeStore BytecodeStore
	// precompiling has exec compile and store a chunk without running it; see
	// Precompile. precompiled then refuses Exec, whose globals would be the
	// placeholders a precompile binds.
	precompiling bool
	precompiled  bool
	// importFrames is a stack of what the compiles currently in progress
	// depend on, innermost last. Empty unless a bytecode store is recording.
	importFrames []bytecodeFrame
	// lastClosure is the files the most recent exec imported, including the
	// files those imports imported. The caller folds it into its own record.
	lastClosure []bytecodeFile
	// replaying is set while a cached chunk's imports are bound, so they are
	// not noted a second time onto the frame of whatever is compiling.
	replaying bool
	// faultHook, if set, is applied to each VM this session runs (via enter), so a
	// recovered VM panic or a host-callable error raised as a throw is reported.
	// nil in normal runs; gated exactly like stepHook. See SetFaultHook.
	faultHook func(vmpackage.FaultKind)
	// interceptor sees every call this session's VMs make. within puts it on
	// the ctx each VM is built from, which is how fiber and callback VMs inherit
	// it. nil in normal runs. See WithCallInterceptor.
	interceptor vmpackage.CallInterceptor
	// importSums hashes every file an import reads. Child and alias sessions share it,
	// so it holds the whole closure. nil unless WithImportDigests asked for it.
	importSums *importDigests
	// importsCompiled is WithImportDigests's callback. Exec moves it to entryCompiled
	// on the first run, so it fires once.
	importsCompiled func(digests map[string]string) error
	// entryCompiled runs after the entry chunk compiles and before it runs. exec takes
	// it before compiling, so an import compiled inside never sees it.
	entryCompiled func() error
	// searchPaths is the ordered list of path templates searched when an import
	// statement names a module not yet bound in the session. Each template holds
	// `?` (replaced with the import path) and may reference environment variables
	// (e.g. $BUZZ_PATH). NewSession seeds it from DefaultSearchPaths; the host may
	// override it at construction via WithSearchPaths. See findIncludeFile.
	searchPaths []string
	// fileImportsDisabled prevents unresolved imports from searching the filesystem.
	fileImportsDisabled bool
	// ffi makes zdef available to this session; see WithFFI.
	ffi bool
	// includeDirs is an additional ordered list of plain directories searched
	// after searchPaths, for the `-L` CLI flag and BUZZ_INCLUDE_PATH. NewSession
	// populates it from BUZZ_INCLUDE_PATH; the host may override via SetIncludeDirs.
	includeDirs []string
	// importingDirs is the stack of directories of the files currently being
	// imported, innermost last. See findIncludeFile.
	importingDirs []string
	// loadedPaths tracks absolute paths already loaded to prevent re-execution
	// and break import cycles.
	loadedPaths map[string]bool
	// importCache holds what each loaded module bound, keyed like loadedPaths and
	// shared with it across sub-sessions. loadedPaths only says a module ran; a
	// session importing it after another session did binds it from here.
	importCache map[string]*cachedImport
	// nativeModules maps an import path (e.g. "magus/extra") to a host-built
	// module value. An `import "<path>"` binds it under the path's basename
	// (or alias) without touching the filesystem; see loadFileImports. The host
	// registers these via SetNativeModule.
	nativeModules map[string]vmpackage.Value
	// privateNatives holds, per source module, the natives its own non-exported
	// `extern fun` declarations bind to. See SetPrivateNatives.
	privateNatives map[string]map[string]vmpackage.Value
	// rejectedImports lets an embedding host give a specific error for an
	// import it does not offer, before the ordinary module/file lookup.
	rejectedImports map[string]error
	// moduleResolver, if set, is consulted for an import path that is neither
	// already bound nor a native module, before the includeDirs file search.
	// It lets the host resolve a path-style import to a prebuilt module value
	// on demand (e.g. a magus spell handle for `import "spells/hello"`). A false
	// return falls through to the file search. Set via SetModuleResolver.
	moduleResolver func(importPath string) (vmpackage.Value, bool)
	// importFile, if set, names the file an import path loads, ahead of the module
	// resolver and the file search. Given by WithImportFile.
	importFile func(importPath string) (path string, ok bool)
	// resolverBound holds the names moduleResolver bound. Its values are spell
	// handles read with a dot, so the checker must not treat them as modules.
	resolverBound map[string]bool
	// sourceReader, if set, reads an imported .buzz file in place of os.ReadFile.
	// The file search still decides WHICH path an import names; this decides only
	// what bytes that path holds. Set via SetSourceReader.
	sourceReader func(path string) ([]byte, error)
	importExists func(string) bool
	// parseCache is shared with other sessions by the host; nil lexes every source
	// afresh. Set via WithParseCache.
	parseCache *ParseCache
	// prelude is applied while preludeDepth, the prelude imports being resolved, is 0.
	prelude      Prelude
	preludeDepth int
	// scanner lexes every source the session reads; nil scans upstream Buzz.
	scanner *token.Scanner
	// importedTypes accumulates the exported object/enum declarations of flat
	// imported .buzz modules, so compileShared can hand them to the checker and
	// the importing file can name those types in annotations and literals. The
	// runtime values already merge via flat Exec; this carries the *types* the
	// checker would otherwise never see. Populated in loadFileImports.
	importedTypes []ast.Node
	// importedModuleFuncs maps each flat-imported module's bound name (basename
	// or alias) to its exported function declarations. collectTopLevel uses
	// this to build a typed namespace object for each import instead of `any`,
	// so qualified access like `state\wm()` resolves to its declared return type
	// and field access on module-returned values is type-checked correctly.
	importedModuleFuncs map[string][]*ast.FunDecl
	// importedModuleTypes maps the same bound name to the module's exported object
	// and enum declarations. importedTypes above is a flat list (every flat import's
	// types, registered under their bare names); this keeps the per-module grouping a
	// namespace object needs, so `io\File` resolves as well as a bare `File`.
	importedModuleTypes map[string][]ast.Node
	// importedModuleVars maps the same bound name to the module's exported
	// `final`/`var` declarations. See collectImportedModule.
	importedModuleVars map[string][]*ast.DeclStmt
	// checkPrelude is what the last check registered from the four fields above,
	// extended by the next check rather than rebuilt. See checkPrelude.sync.
	checkPrelude *checkPrelude
	// hostTypes is every DeclareModuleTypes call made on this session or any session
	// made from it (NewChild, an aliased import), shared by all: a host often declares
	// lazily, after a sub-session copied the imported declarations. hostTypesSeen
	// counts the entries this session has collected.
	hostTypes     *[]hostTypeDecl
	hostTypesSeen int
	// collectedDecls names the native modules whose declaration source this
	// session has collected; see resolveImport.
	collectedDecls map[string]bool
	// nativeBound maps a name to the import path of the native module bound under
	// it. An import of another path under that name binds again: it is not the
	// module already there.
	nativeBound map[string]string
	// declImports maps a module's namespace key to its declarations' imports, by
	// qualifier; declDeps and declLoading track collection. See collectDeclImports.
	declImports map[string]map[string]string
	// declHomes says which module each collected object or protocol declaration
	// came from, so a protocol is matched by its module and not its bare name.
	declHomes map[*ast.ObjectDecl]*declHome
	// conformance is each loaded module's conformance lists as its own compile
	// resolved them; see declHome.resolved. An isolated import's sub-session
	// shares it.
	conformance map[string][]string
	// module marks the sub-session an isolated import runs in: what it compiles
	// is that module, never an entry program.
	module bool
	// importing is the import path a host registered the declaration module being
	// loaded under; "" while loading a file, and for the entry.
	importing string
	// importNamespaces maps an unaliased file import's path to the namespace its
	// module declares; see noteDeclaredNamespace.
	importNamespaces map[string]string
	// closedEnums holds the enumKey of each exported enum a file module declares.
	closedEnums map[string]bool
	declDeps    map[string]bool
	declLoading []string
	// moduleDecls maps an import path to embedded .buzz source. Unlike a
	// native module (a host Value carrying functions), a declaration module is
	// real Buzz source, so its exported object/enum *types* are visible to the
	// importer's checker. It flat-merges like a file import. Set via
	// SetModuleDecls; used for shipped Buzz library modules (e.g. canonical
	// magus types) that have no .buzz file on the include path.
	moduleDecls map[string]string
	// moduleTypeExports maps an import path to the type names its module exports
	// (SetModuleTypes); importedTypeExports holds those the imports so far made
	// nameable.
	moduleTypeExports   map[string]map[string]types.Type
	importedTypeExports map[string]types.Type
	// promoteTopLevel opts this session's compiles into top-level slot promotion
	// (CompileOptions.PromoteTopLevel). The magusfile execution path enables it for
	// faster top-level hot code; the REPL leaves it off, since a later prompt line
	// must still resolve earlier top-level names by name. Under it a non-exported,
	// non-captured top-level var becomes chunk-private, so cross-file/import code
	// referencing it must go through `export`. See SetPromoteTopLevel.
	promoteTopLevel bool
	// importPrivate is the set of non-exported top-level names introduced by flat
	// `import`ed modules (each module chunk's Chunk.Private). They remain live in
	// the runtime Env — the module's own functions read them — but compileShared
	// hides them from a later compile's checker, so a flat importer sees only a
	// module's `export`ed names (exports-only visibility). collectImportPrivate is
	// set while executing an import so Exec knows to accumulate them; same-project
	// files (executed directly, not via import) are unaffected.
	importPrivate        map[string]bool
	collectImportPrivate bool
	// entryImports and moduleImports name the namespaces imports bound in env: by
	// an entry chunk, and by a module it imported (or a parent session). A flat
	// import executes in this env, so without them every module would see every
	// namespace any other module imported. Upstream parses each import with its own
	// globals (Parser.zig importScript), so a module names only what it imports.
	entryImports  map[string]bool
	moduleImports map[string]bool
	// entryQualified are the names namespace-less chunks bound under a per-module
	// key because an import exports the same name (CompileOptions.EntryQualified).
	// Later chunks and GetGlobal reach those names through it.
	entryQualified map[string]bool
	// entryTypes and entryTypeDecls are the object and enum types namespace-less
	// chunks declared under the entry's key, for later chunks: by name for the
	// compiler (CompileOptions.EntryTypes), in order for the checker (checkShared).
	entryTypes     map[string]*ast.ObjectDecl
	entryTypeDecls []ast.Node
	testSibling    *ast.Program
	// declaredNamespaces maps a flat-imported module's full `namespace a\b\c`
	// path to the import path that first claimed it. Upstream Buzz exposes a
	// no-alias import's exports under this declared path and rejects two imports
	// sharing one namespace; gopherbuzz mirrors both (see bindNamespacePath),
	// on top of its own basename/splat access conveniences.
	declaredNamespaces map[string]string
	// namespacePrefixes are names bound only to hold a nested namespace, a for
	// a\b. Importing the module a merges into that map.
	namespacePrefixes map[string]bool
	// entryNested are the nested namespaces the entry's own imports bound.
	entryNested map[string]bool
	// ownNamespace is the ENTRY program's declared namespace, split on the
	// separator. Imports bind relative to it; see bindNamespaceRelative.
	ownNamespace []string
	// lastWarnings holds the non-fatal diagnostics (currently just BZZ3001 unused
	// imports) compileShared computed for the most recent Exec/Compile call: last
	// compile, not accumulated. A Session is reused across many compiles (a session
	// pool, NewChild sub-sessions, the REPL evaluating one line at a time), so
	// accumulating here would grow this slice unbounded across a long-lived
	// session's life. Read it via Warnings() right after the Exec/Compile you care
	// about. Unguarded like every other field: Session is documented single-
	// goroutine-owner, not safe for concurrent use.
	lastWarnings []typeError
}

// SetNativeModule registers v as the module imported by `import "<importPath>"`.
// The import binds v under the path's basename (e.g. "util" for "magus/extra"),
// or under an explicit alias. Host-provided modules resolve before any file
// search, so they need no .buzz file on disk.
func (s *Session) SetNativeModule(importPath string, v vmpackage.Value) {
	if s.nativeModules == nil {
		s.nativeModules = map[string]vmpackage.Value{}
	}
	s.nativeModules[importPath] = v
	s.owner.Claim(v)
}

// SetPrivateNatives registers the natives a source module declares as
// non-exported `extern fun`s. They bind at the module's first import and stay
// hidden from the importer's checker. An extern the table lacks fails that
// import. Private externs share one global scope: name them after their
// module (UiMount).
func (s *Session) SetPrivateNatives(importPath string, natives map[string]vmpackage.Value) {
	if s.privateNatives == nil {
		s.privateNatives = map[string]map[string]vmpackage.Value{}
	}
	s.privateNatives[importPath] = natives
	for _, v := range natives {
		s.owner.Claim(v)
	}
}

// bindPrivateNatives binds each private extern src declares to importPath's
// registered native. A module with no registered table binds nothing.
func (s *Session) bindPrivateNatives(importPath, src string) error {
	natives, ok := s.privateNatives[importPath]
	if !ok {
		return nil
	}
	prog, err := s.parse(src)
	if err != nil {
		return nil // the import's own parse reports it
	}
	for _, stmt := range prog.Stmts {
		d, ok := stmt.(*ast.FunDecl)
		if !ok || !d.IsExtern || d.IsExported {
			continue
		}
		member, has := natives[d.Name]
		if !has {
			return bzz.Errorf(UnresolvedImport, "buzz: module %s: extern %q has no native member", importPath, d.Name)
		}
		s.bindPrivateExtern(d.Name, member)
	}
	return nil
}

// RejectImport gives importPath a host-specific error instead of resolving it.
// The name is matched with or without the optional buzz: prefix.
func (s *Session) RejectImport(importPath string, err error) {
	if s.rejectedImports == nil {
		s.rejectedImports = make(map[string]error)
	}
	s.rejectedImports[strings.TrimPrefix(importPath, "buzz:")] = err
}

// NativeModule returns the value registered for importPath via
// SetNativeModule, or ok=false if none is registered. It lets a host that
// layers its own methods onto a stdlib module under a shared name (e.g. magus
// merging host methods onto Buzz's bare "os"/"fs"/"crypto") read the registered
// module back so it can be extended in place rather than replaced.
func (s *Session) NativeModule(importPath string) (vmpackage.Value, bool) {
	v, ok := s.nativeModules[importPath]
	return v, ok
}

// SetModuleDecls registers src as the embedded Buzz source imported by
// `import "<importPath>"`. It resolves before the includeDirs file search and
// flat-merges (its exported object/enum types become visible to the importer's
// checker, which a native value module cannot provide). Use it for shipped
// Buzz library modules that have no file on the include path.
func (s *Session) SetModuleDecls(importPath, src string) {
	if s.moduleDecls == nil {
		s.moduleDecls = map[string]string{}
	}
	// APPEND rather than replace. A module can be declared by more than one owner:
	// `crypto` is half Buzz's own stdlib (hash, HashAlgorithm, in std/crypto.buzz) and
	// half the host's (sha256Hex, hmacSha256, from magus's descriptors), and the two
	// register independently. Assigning here meant last-writer-wins, so one half's
	// declarations were silently dropped and its members read as untyped, which is
	// how `crypto\hash` had no signature despite being declared in this very package.
	if prev := s.moduleDecls[importPath]; prev != "" {
		s.moduleDecls[importPath] = fmt.Sprintf(`%s
%s`, prev, src)
		return
	}
	s.moduleDecls[importPath] = src
}

// SetModuleTypes names checker types, such as types.Int64, that `import
// "<importPath>"` exports. Until the import runs no name is taken.
func (s *Session) SetModuleTypes(importPath string, exports map[string]types.Type) {
	if s.moduleTypeExports == nil {
		s.moduleTypeExports = map[string]map[string]types.Type{}
	}
	s.moduleTypeExports[importPath] = exports
}

// collectTypeExports makes exports nameable, or only those in only when the
// import is selective.
func (s *Session) collectTypeExports(exports map[string]types.Type, only []string) {
	if s.importedTypeExports == nil {
		s.importedTypeExports = map[string]types.Type{}
	}
	for name, t := range exports {
		if len(only) == 0 || slices.Contains(only, name) {
			s.importedTypeExports[name] = t
		}
	}
}

// HasModuleDecls reports whether SetModuleDecls registered importPath.
func (s *Session) HasModuleDecls(importPath string) bool {
	_, ok := s.moduleDecls[importPath]
	return ok
}

// DeclareModuleTypes parses src and registers its exported object/enum types under
// boundName's namespace immediately, without waiting for a matching `import`
// statement to trigger it (contrast SetModuleDecls, whose src is only collected
// lazily, when resolveImport processes a real `import "<importPath>";`).
//
// Collection order is precedence order: a type collected later shadows an earlier
// one of the same name. So a host whose declarations mirror large return shapes
// under generic names declares them HERE, before any file import runs, and a
// program's own object of that name still wins. Registering the same source with
// SetModuleDecls instead would collect it at the import point, which for an import
// partway down a chain outranks types the chain already declared.
func (s *Session) DeclareModuleTypes(boundName, src string) {
	if err := s.declareHostTypes(boundName, src, true); err != nil {
		panic(fmt.Sprintf("gopherbuzz: DeclareModuleTypes(%q): %v", boundName, err))
	}
}

// declareHostTypes collects src's types under boundName, and bare as well
// when bare is set. Nothing re-parses a host's source, so a parse error is
// an error, never an empty declaration.
func (s *Session) declareHostTypes(boundName, src string, bare bool) error {
	s.syncHostTypes()
	prog, err := s.parse(src)
	if err != nil {
		return fmt.Errorf("declarations do not parse: %w", err)
	}
	if err := s.collectDeclImports(boundName, "", prog); err != nil {
		return err
	}
	s.collectDecls(boundName, "", src, prog, bare)
	if err := s.checkDeclTypeNames(boundName, boundName, prog); err != nil {
		return err
	}
	*s.hostTypes = append(*s.hostTypes, hostTypeDecl{boundName: boundName, src: src, prog: prog, bare: bare})
	s.hostTypesSeen = len(*s.hostTypes)
	return nil
}

// hostTypeDecl is one host declaration, parsed once for every session that
// shares it. bare is false for DeclareNamespaceTypes.
type hostTypeDecl struct {
	boundName string
	src       string
	prog      *ast.Program
	bare      bool
}

// syncHostTypes collects the host declarations another session in this tree made
// since this one last looked. They go BENEATH everything already collected: a
// host declaration is the lowest precedence a type can have (see
// DeclareModuleTypes), and a later one must not shadow a program's own type.
func (s *Session) syncHostTypes() {
	unseen := (*s.hostTypes)[s.hostTypesSeen:]
	if len(unseen) == 0 {
		return
	}
	s.hostTypesSeen = len(*s.hostTypes)
	decls, funcs, mtypes, vars := s.importedTypes, s.importedModuleFuncs, s.importedModuleTypes, s.importedModuleVars
	s.importedTypes, s.importedModuleFuncs, s.importedModuleTypes, s.importedModuleVars = nil, nil, nil, nil
	for _, d := range unseen {
		// DeclareModuleTypes already refused a source whose imports fail.
		_ = s.collectDeclImports(d.boundName, "", d.prog)
		s.collectDecls(d.boundName, "", d.src, d.prog, d.bare)
	}
	s.importedTypes = append(s.importedTypes, decls...)
	s.importedModuleFuncs = prependEach(s.importedModuleFuncs, funcs)
	s.importedModuleTypes = prependEach(s.importedModuleTypes, mtypes)
	s.importedModuleVars = prependEach(s.importedModuleVars, vars)
}

// prependEach appends each of later's lists to first's list under the same key
// and returns first. later's slices are only read: a sub-session's maps are
// shallow clones whose lists the parent still holds.
func prependEach[T any](first, later map[string][]T) map[string][]T {
	if first == nil {
		return later
	}
	for k, v := range later {
		first[k] = append(first[k], v...)
	}
	return first
}

// SetModuleResolver installs fn as the on-demand resolver for path-style imports
// (see the moduleResolver field). fn is called with the import path and binds its
// returned value under the path's basename (or alias) when it reports ok; a false
// return leaves the import for the includeDirs file search.
func (s *Session) SetModuleResolver(fn func(importPath string) (vmpackage.Value, bool)) {
	s.moduleResolver = fn
}

// hostImportFile is the file WithImportFile's fn names for importPath, or "".
func (s *Session) hostImportFile(importPath string) string {
	if s.importFile == nil {
		return ""
	}
	if p, ok := s.importFile(importPath); ok {
		return p
	}
	return ""
}

// locateImport is the file importPath loads: the one the host names, else the file
// search's answer, else "".
func (s *Session) locateImport(importPath string) string {
	if p := s.hostImportFile(importPath); p != "" {
		return p
	}
	return s.findIncludeFile(importPath)
}

// SetSourceReader installs fn to read the content of every file import this session and
// its alias sub-sessions load, in place of os.ReadFile. A host uses it to evaluate
// sources as a revision holds them without writing that revision to disk. nil restores
// os.ReadFile. It changes no import semantics: resolution, binding and caching are the
// same whichever reader supplies the bytes.
func (s *Session) SetSourceReader(fn func(path string) ([]byte, error)) {
	s.sourceReader = fn
}

// readImportSource reads one resolved import through the host's reader, if any.
func (s *Session) readImportSource(path string) ([]byte, error) {
	read := os.ReadFile
	if s.sourceReader != nil {
		read = s.sourceReader
	}
	data, err := read(path)
	if err == nil && s.importSums != nil {
		s.importSums.note(path, data)
	}
	return data, err
}

// importDigests is the sha256 of each file a session's imports read, by absolute path.
type importDigests struct {
	mu   sync.Mutex
	sums map[string]string
}

func (d *importDigests) note(path string, data []byte) {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	sum := sha256.Sum256(data)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sums[path] = hex.EncodeToString(sum[:])
}

func (d *importDigests) snapshot() map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return maps.Clone(d.sums)
}

// newSession is the raw embedding primitive: it defaults to embedded parsing
// because its internal users — the session pool, child/sub sessions, the REPL,
// and the test harness — are all embedding contexts where top-level statements
// are expected. The public NewSession resets to strict (upstream parity) and
// re-enables leniency only via WithEmbedded.
//
// withOwner puts the session's values under a parent's owner, so it never
// releases them itself: what a sub-session defines ends up bound in the parent.
func withOwner(o *vmpackage.Owner) Option {
	return func(s *Session) {
		s.owner = o
		s.releaseOnClose = false
	}
}

func newSession(ctx context.Context, opts ...Option) *Session {
	ctx2, cancel := context.WithCancel(ctx)
	env := vmpackage.NewEnv()
	vmpackage.RegisterStdlib(env)
	s := &Session{
		ctx:                ctx2,
		cancel:             cancel,
		env:                env,
		owner:              new(vmpackage.Owner),
		releaseOnClose:     true,
		embedded:           true,
		targets:            make(map[string]vmpackage.Callable),
		exportedNames:      make(map[string]bool),
		rootExportedNames:  make(map[string]bool),
		loadedPaths:        make(map[string]bool),
		importCache:        make(map[string]*cachedImport),
		declaredNamespaces: make(map[string]string),
		hostTypes:          new([]hostTypeDecl),
	}
	// resume/resolve are session-bound so they can swap curVM to the fiber's VM
	// for the duration of Exec(), making Frames()/CallDepth()/step hooks reflect
	// the fiber's stack. They are registered under their keyword names (which the
	// user cannot shadow since resume/resolve are lexer keywords).
	env.Define("resume", vmpackage.BuiltinValue("resume", s.builtinResume))
	env.Define("resolve", vmpackage.BuiltinValue("resolve", s.builtinResolve))
	// The test-block registrar (see compiler.compileTestDecl). Bound under a name
	// no user identifier can spell, so `test "x" {…}` blocks register their bodies
	// without any reserved-name collision.
	env.Define(testRegistrarName, vmpackage.BuiltinValue(testRegistrarName, s.registerTest))
	// An option can replace the owner, so nothing registers with it before this.
	for _, opt := range opts {
		opt(s)
	}
	s.owner.Claim(env.Slots()...)
	s.owner.RootEnv(env)
	s.unroot = s.owner.Roots(s.heldValues)
	return s
}

// heldValues reports the values the session keeps in Go fields, where no
// interpreter's stack or environment names them.
func (s *Session) heldValues(mark func(vmpackage.Value)) {
	for _, t := range s.tests {
		mark(t.Fn)
	}
	for _, c := range s.importCache {
		mark(c.values)
		mark(c.aliasValues)
	}
	for _, v := range s.nativeModules {
		mark(v)
	}
	for _, natives := range s.privateNatives {
		for _, v := range natives {
			mark(v)
		}
	}
}

// testRegistrarName is the session-env name the compiler lowers a test block to a
// call of. The leading '$' makes it unspellable as a Buzz identifier.
const testRegistrarName = "$buzz_test"

// TestEntry is one registered `test "Name" { … }` block: its name and the
// zero-argument closure that runs its body.
type TestEntry struct {
	Name string
	Fn   vmpackage.Value
}

// registerTest is the session-bound implementation of the test-block registrar.
// The compiler calls it once per test block with (name, bodyClosure).
func (s *Session) registerTest(_ context.Context, args []vmpackage.Value) (vmpackage.Value, error) {
	if len(args) != 2 || !args[0].IsString() {
		return vmpackage.Null, fmt.Errorf("buzz: internal: malformed test registration")
	}
	s.tests = append(s.tests, TestEntry{Name: args[0].AsString(), Fn: args[1]})
	return vmpackage.Null, nil
}

// Tests returns the test blocks registered while executing this session's code,
// in source order. A normal run never executes their bodies; a test runner calls
// each Fn (e.g. via CallValue) and treats a returned error as a failure.
func (s *Session) Tests() []TestEntry { return s.tests }

// errFiberOver is uncoded: a catch binds its message, and upstream's is
// exactly this string.
var errFiberOver = errors.New("Fiber is over")

// builtinResume is the session-aware implementation of `resume fiber`. It swaps
// curVM to the fiber's VM via enter() so debug introspection (Frames,
// CallDepth, step hooks) sees the fiber's stack for the duration of Exec().
//
// Returns the yielded value, or null when the fiber completes. Resuming a
// fiber that is over raises "Fiber is over", as upstream does.
func (s *Session) builtinResume(ctx context.Context, args []vmpackage.Value) (vmpackage.Value, error) {
	if len(args) < 1 {
		return vmpackage.Null, bzz.Errorf(FiberMisuse, "buzz: resume requires a fiber argument")
	}
	fib, ok := vmpackage.AsFiber(args[0])
	if !ok {
		return vmpackage.Null, bzz.Errorf(FiberMisuse, "buzz: resume requires a fiber, got %s", args[0].Kind())
	}
	switch fib.Status() {
	case vmpackage.FiberDone:
		// Upstream panics resuming a fiber that ended in an error or was
		// cancelled. Here that fiber is over too.
		return vmpackage.Null, errFiberOver
	case vmpackage.FiberRunning:
		return vmpackage.Null, bzz.Errorf(FiberMisuse, "buzz: cannot resume a running fiber (recursive resume)")
	case vmpackage.FiberSuspended:
		// runs below
	}
	fibVM := fib.VM()
	fibVM.SetContext(s.within(ctx))
	fib.SetStatus(vmpackage.FiberRunning)
	defer s.enter(fibVM)()
	result, err := fibVM.Exec()
	if err != nil {
		var ys *vmpackage.YieldSignal
		if errors.As(err, &ys) {
			fib.SetStatus(vmpackage.FiberSuspended)
			return vmpackage.YieldValue(ys), nil
		}
		fib.SetStatus(vmpackage.FiberDone)
		fib.SetError(err) // cache so a later resume/resolve re-surfaces it
		return vmpackage.Null, err
	}
	fib.SetStatus(vmpackage.FiberDone)
	fib.SetReturn(result)      // cache for resolve
	return vmpackage.Null, nil // upstream: resume returns null on normal completion
}

// builtinResolve is the session-aware implementation of `resolve fiber`. It
// runs the fiber to completion, ignoring all yield points, and returns the
// fiber function's return value. Calling resolve on an already-done fiber
// returns the cached return value (upstream: resolve is idempotent after done).
func (s *Session) builtinResolve(ctx context.Context, args []vmpackage.Value) (vmpackage.Value, error) {
	if len(args) < 1 {
		return vmpackage.Null, bzz.Errorf(FiberMisuse, "buzz: resolve requires a fiber argument")
	}
	fib, ok := vmpackage.AsFiber(args[0])
	if !ok {
		return vmpackage.Null, bzz.Errorf(FiberMisuse, "buzz: resolve requires a fiber, got %s", args[0].Kind())
	}
	switch fib.Status() {
	case vmpackage.FiberDone:
		// idempotent: return the cached return value, re-surfacing a cached error
		// (Err is nil for a clean completion).
		return fib.Return(), fib.Error()
	case vmpackage.FiberRunning:
		return vmpackage.Null, bzz.Errorf(FiberMisuse, "buzz: cannot resolve a running fiber (recursive resolve)")
	case vmpackage.FiberSuspended:
		// runs below
	}
	fibVM := fib.VM()
	fibVM.SetContext(s.within(ctx))
	fib.SetStatus(vmpackage.FiberRunning)
	defer s.enter(fibVM)()
	for {
		// resolve dismisses every yield, so poll cancellation here too: Exec's own
		// check only fires every 256 back-edges, which a yield-dense fiber may not
		// reach between suspends, leaving cancellation latency otherwise unbounded.
		if err := ctx.Err(); err != nil {
			fib.SetStatus(vmpackage.FiberDone)
			fib.SetError(err)
			return vmpackage.Null, err
		}
		result, err := fibVM.Exec()
		if err == nil {
			fib.SetStatus(vmpackage.FiberDone)
			fib.SetReturn(result)
			return result, nil
		}
		var ys *vmpackage.YieldSignal
		if errors.As(err, &ys) {
			// dismiss this yield and continue running toward completion
			continue
		}
		fib.SetStatus(vmpackage.FiberDone)
		fib.SetError(err)
		return vmpackage.Null, err
	}
}

// DefaultSearchPaths is the ordered list of path templates an unconfigured
// Session searches to resolve `import "<name>"` to a file. In each template `?`
// is replaced with the import path and environment variables are expanded (a
// template referencing an unset variable is skipped, so an unset $BUZZ_PATH
// drops its entries rather than searching the filesystem root).
//
// It mirrors the upstream Buzz search order (https://buzz-lang.dev); module files
// use the `.buzz` extension. Override per-session with WithSearchPaths.
var DefaultSearchPaths = []string{
	"./?.buzz",
	"./?/main.buzz",
	"./?/src/main.buzz",
	"./?/src/?.buzz",
	"/usr/share/buzz/?.buzz",
	"/usr/share/buzz/?/main.buzz",
	"/usr/share/buzz/?/src/main.buzz",
	"/usr/share/buzz/?/src/?.buzz",
	"/usr/local/share/buzz/?.buzz",
	"/usr/local/share/buzz/?/main.buzz",
	"/usr/local/share/buzz/?/src/main.buzz",
	"/usr/local/share/buzz/?/src/?.buzz",
	"$BUZZ_PATH/?.buzz",
	"$BUZZ_PATH/?/main.buzz",
	"$BUZZ_PATH/?/src/main.buzz",
	"$BUZZ_PATH/?/src/?.buzz",
}

// Option configures a Session at construction. See NewSession.
type Option func(*Session)

// WithSearchPaths replaces the session's import search path templates (see
// DefaultSearchPaths for the syntax). Passing no paths is a no-op, leaving the
// session on DefaultSearchPaths. A host that wants to confine imports to its own
// layout passes its own templates here (e.g. magus restricts resolution to
// `magusfiles/?.buzz` under the project and workspace roots).
func WithSearchPaths(paths ...string) Option {
	return func(s *Session) {
		if len(paths) > 0 {
			s.searchPaths = paths
		}
	}
}

// WithEmbedded relaxes the upstream-Buzz script-conformance rules (top-level
// statements and labeled args) for this session. Embedding hosts (REPL, magus
// eval, magusfile loading) must set it; without it a session parses strictly,
// matching upstream.
func WithEmbedded() Option {
	return func(s *Session) { s.embedded = true }
}

// WithCollection frees values nothing reaches while the session runs, not only
// at Close. The host pins what it keeps across calls. A call's result stays
// valid until the next call.
func WithCollection() Option {
	return func(s *Session) { s.owner = vmpackage.NewCollectingOwner() }
}

// WithoutFileImports prevents imports from falling back to .buzz files on disk.
// Registered native and declaration modules remain importable.
func WithoutFileImports() Option {
	return func(s *Session) { s.fileImportsDisabled = true }
}

// WithFFI enables zdef, which calls arbitrary C outside every host check.
// Without it zdef fails with FFIDisabled, in child and import sessions too.
func WithFFI() Option {
	return func(s *Session) { s.ffi = true }
}

// WithREPL marks this session as an interactive REPL, suppressing the BZZ3001
// unused-import warning (see Session.repl). A REPL host should pass this alongside
// WithEmbedded.
func WithREPL() Option {
	return func(s *Session) { s.repl = true }
}

// WithParseCache has the session, and the child and import sessions it creates, lex
// through c. Pass one cache to every session that should share it. A nil c, like
// omitting the option, lexes every source afresh.
func WithParseCache(c *ParseCache) Option {
	return func(s *Session) { s.parseCache = c }
}

// WithScanner has the session and every session it creates lex with sc. A nil
// sc, like omitting the option, scans upstream Buzz.
func WithScanner(sc *token.Scanner) Option {
	return func(s *Session) { s.scanner = sc }
}

// WithImportFile has fn name the file an import path loads, ahead of the module
// resolver and the file search. A false return falls through. Child and alias
// sub-sessions inherit fn.
func WithImportFile(fn func(importPath string) (path string, ok bool)) Option {
	return func(s *Session) { s.importFile = fn }
}

// WithImportExists probes candidate files in the same tree as the source reader.
func WithImportExists(exists func(path string) bool) Option {
	return func(s *Session) { s.importExists = exists }
}

// WithCallInterceptor routes each call Buzz makes into a Go native through
// obs, in fibers, callbacks and import sessions too. A nil obs runs them directly.
func WithCallInterceptor(obs vmpackage.CallInterceptor) Option {
	return func(s *Session) { s.interceptor = obs }
}

// WithImportDigests calls fn once with the sha256 hex of each imported file by
// absolute path, after the entry compiles and before it runs. An error from fn
// fails Exec.
func WithImportDigests(fn func(digests map[string]string) error) Option {
	return func(s *Session) {
		s.importSums = &importDigests{sums: map[string]string{}}
		s.importsCompiled = fn
	}
}

// NewSession creates a Buzz execution context. Inject globals with SetGlobal
// and register target callbacks via Targets. Close releases the context.
//
// Imports resolve against DefaultSearchPaths unless WithSearchPaths overrides it.
// BUZZ_INCLUDE_PATH (colon-separated on Unix, semicolon-separated on Windows) is
// read to populate the additional include directory list, searched after the
// templates; the host may override it with SetIncludeDirs.
func NewSession(ctx context.Context, opts ...Option) *Session {
	// Public API default is strict (upstream Buzz parity); embedding hosts opt back
	// into leniency with WithEmbedded. (The raw newSession defaults embedded for its
	// internal embedding users.)
	strict := func(s *Session) {
		s.embedded = false
		s.searchPaths = DefaultSearchPaths
		if v := os.Getenv("BUZZ_INCLUDE_PATH"); v != "" {
			s.includeDirs = filepath.SplitList(v)
		}
	}
	s := newSession(ctx, append([]Option{strict}, opts...)...)
	if !s.ffi {
		s.disableFFI()
	}
	return s
}

func (s *Session) disableFFI() {
	s.SetGlobal("zdef", vmpackage.DirectValue("zdef", func(context.Context, []vmpackage.Value) (vmpackage.Value, error) {
		return vmpackage.Null, bzz.Errorf(FFIDisabled, "zdef is disabled in this session; in a magus workspace set buzz_ffi: true in magus.yaml, or run the script through the Buzz CLI")
	}))
}

// NewChild returns a session with a fresh top-level scope. It inherits the parent's
// import resolution, parse cache and declared modules, so a run file reads what its caller does.
func (s *Session) NewChild() *Session {
	c := newSession(s.ctx, withOwner(s.owner))
	c.embedded = s.embedded // inherit the parent session's parse mode
	c.searchPaths = s.searchPaths
	c.includeDirs = s.includeDirs
	c.nativeModules = s.nativeModules
	c.moduleTypeExports = s.moduleTypeExports
	c.rejectedImports = s.rejectedImports
	c.moduleResolver = s.moduleResolver
	c.importFile = s.importFile
	c.sourceReader = s.sourceReader
	c.importSums = s.importSums
	c.parseCache = s.parseCache
	c.prelude = s.prelude
	// Cloned: SetModuleDecls appends, and a child's declaration must not reach the parent.
	c.moduleDecls = maps.Clone(s.moduleDecls)
	c.scanner = s.scanner
	c.interceptor = s.interceptor
	c.fileImportsDisabled = s.fileImportsDisabled
	c.ffi = s.ffi
	if !c.ffi {
		c.disableFFI()
	}
	c.precompiling = s.precompiling
	// The host declarations travel with the module resolver: a child whose import
	// the resolver answers has no other way to learn that module's types.
	c.hostTypes = s.hostTypes
	return c
}

// SetIncludeDirs replaces the directories searched for file-based imports.
// The host (e.g. internal/interp) calls this to enforce workspace
// sandboxing before running any user code.
func (s *Session) SetIncludeDirs(dirs []string) { s.includeDirs = dirs }

// SetPromoteTopLevel enables top-level slot promotion for every chunk this
// session compiles (see Session.promoteTopLevel and CompileOptions.PromoteTopLevel).
// The magusfile execution path turns it on for faster top-level code; the REPL
// must leave it off so a later prompt line can resolve earlier top-level names.
func (s *Session) SetPromoteTopLevel(on bool) { s.promoteTopLevel = on }

// IncludeDirs returns the current include directory list.
func (s *Session) IncludeDirs() []string { return s.includeDirs }

// Targets returns the session's dispatchable target map. The embedder owns its
// contents: magus registers exported magusfile targets and spell ops into it.
func (s *Session) Targets() map[string]vmpackage.Callable { return s.targets }

// Exec parses, type-checks, compiles, and executes Buzz source code in the session's environment.
// Type errors are returned as hard errors (Buzz is statically typed).
func (s *Session) Exec(ctx context.Context, code string) error {
	if s.precompiled {
		return errors.New("buzz: this session precompiled; run the program in a new session")
	}
	// The ENTRY program's namespace, recorded before anything it imports is
	// resolved. An import binds relative to it: a file in `commom\part\here`
	// imported from `commom\part` binds as `here`, not under its full path. Set
	// here rather than in exec, which imported files also go through: they must
	// not overwrite the importer's.
	s.ownNamespace = s.declaredNamespace(code)
	if fn := s.importsCompiled; fn != nil {
		s.importsCompiled = nil
		s.entryCompiled = func() error { return fn(s.importSums.snapshot()) }
	}
	_, err := s.exec(ctx, code)
	return err
}

// takeEntryCompiled returns the hook the entry runs once compiled, or a no-op.
// Taking it clears it, so an exec nested in the compile never fires it.
func (s *Session) takeEntryCompiled() func() error {
	fn := s.entryCompiled
	s.entryCompiled = nil
	if fn == nil {
		return func() error { return nil }
	}
	return fn
}

// exec is Exec's workhorse, additionally returning the names this chunk
// exported (chunk.Exports). Importers use that exact per-chunk list to build a
// namespace object — a set-diff against the session-wide exportedNames can't
// tell that a module re-exported a name another module already exported, which
// would silently drop the later module's export from its namespace object.
func (s *Session) exec(ctx context.Context, code string) ([]string, error) {
	compiled := s.takeEntryCompiled()
	if s.bytecodeStore != nil {
		return s.execCached(ctx, code, compiled)
	}
	chunk, err := s.compileShared(ctx, code)
	if err != nil {
		return nil, err
	}
	if err := compiled(); err != nil {
		return nil, err
	}
	return s.runChunk(ctx, chunk)
}

// execCached is exec through the bytecode store: it runs a saved chunk when
// one is still fresh, and otherwise compiles while recording what the chunk
// depends on, then saves it.
func (s *Session) execCached(ctx context.Context, code string, compiled func() error) ([]string, error) {
	if s.precompiling {
		return s.precompileChunk(ctx, code, compiled)
	}
	chunk, replayed, hit, err := s.loadCachedChunk(ctx, code)
	if err != nil {
		return nil, err
	}
	if hit {
		s.noteConformance(s.ownQualifier(code), chunk)
		if err := compiled(); err != nil {
			return nil, err
		}
		exports, err := s.runChunk(ctx, chunk)
		if err != nil {
			return nil, err
		}
		s.lastClosure = importClosure(replayed)
		return exports, nil
	}
	s.importFrames = append(s.importFrames, bytecodeFrame{})
	chunk, err = s.compileShared(ctx, code)
	frame := s.importFrames[len(s.importFrames)-1]
	s.importFrames = s.importFrames[:len(s.importFrames)-1]
	if err != nil {
		return nil, err
	}
	if err := compiled(); err != nil {
		return nil, err
	}
	exports, err := s.runChunk(ctx, chunk)
	if err != nil {
		return nil, err
	}
	s.lastClosure = importClosure(frame.imports)
	// A chunk that cannot be kept leaves the run that just finished alone: the
	// next exec compiles again.
	_ = s.saveCachedChunk(code, frame, chunk)
	return exports, nil
}

// runChunk executes chunk and records what it exported, which is the second
// half of exec. A cached chunk and a chunk just compiled share it, so a hit
// still registers the closures the source defines.
func (s *Session) runChunk(ctx context.Context, chunk *vmpackage.Chunk) ([]string, error) {
	s.noteEntryQualified(chunk)
	vm := vmpackage.NewVM(s.within(ctx))
	defer s.enter(vm)()
	if _, err := vm.Run(chunk, s.env); err != nil {
		return nil, err
	}
	return s.noteChunk(chunk), nil
}

// noteChunk records what chunk defined and exported, once its names are
// bound, and returns the exports.
func (s *Session) noteChunk(chunk *vmpackage.Chunk) []string {
	// The names this chunk defined, kept for the aliased-import map. An export
	// whose name the parent already bound still belongs to the module. Reading
	// the list here is what loadIsolated uses after exec returns.
	s.chunkDefined = append(append([]string{}, chunk.Exports...), chunk.Private...)
	for _, name := range chunk.Exports {
		s.exportedNames[name] = true
		// collectImportPrivate is on for exactly the duration of an import.
		if !s.collectImportPrivate {
			s.rootExportedNames[name] = true
		}
	}
	if s.collectImportPrivate {
		if s.importPrivate == nil {
			s.importPrivate = map[string]bool{}
		}
		for _, name := range chunk.Private {
			s.importPrivate[name] = true
		}
	}
	return chunk.Exports
}

// execImport runs an imported module's source with import-private collection on,
// so the module's non-exported top-level names are recorded in importPrivate and
// hidden from the importer's checker (exports-only visibility). The flag is
// save-and-restored so a nested import (a module importing another) still
// collects. It returns the chunk's exported names for the namespace-object bind.
//
// sourceFile is cleared for the duration: an entry-file coverprofile must not
// attribute an import's lines to the file under test (those lines are measured
// when that import is itself the -t subject).
func (s *Session) execImport(ctx context.Context, module, code string) ([]string, error) {
	prev := s.collectImportPrivate
	s.collectImportPrivate = true
	defer func() { s.collectImportPrivate = prev }()
	prevModule := s.importing
	s.importing = module
	defer func() { s.importing = prevModule }()
	prevSF := s.sourceFile
	s.sourceFile = ""
	defer func() { s.sourceFile = prevSF }()
	// The entry filter is for the entry alone. Filtering a module would drop
	// the functions the entry kept a call to.
	prevFilter, prevFilterID := s.entryFilter, s.entryFilterID
	s.entryFilter, s.entryFilterID = nil, ""
	defer func() { s.entryFilter, s.entryFilterID = prevFilter, prevFilterID }()
	// replaying means the importer is binding a cached chunk's imports. This
	// module is a real exec, and its own imports are noted on its own frame.
	prevReplay := s.replaying
	s.replaying = false
	defer func() { s.replaying = prevReplay }()
	// The module's own imports bind relative to its namespace, not the entry's.
	prevNS := s.ownNamespace
	s.ownNamespace = s.declaredNamespace(code)
	defer func() { s.ownNamespace = prevNS }()
	return s.exec(ctx, code)
}

type sessionKey struct{}

// within returns ctx carrying s, so host callables find their caller.
func (s *Session) within(ctx context.Context) context.Context {
	if s.interceptor != nil {
		ctx = vmpackage.WithCallInterceptor(ctx, s.interceptor)
	}
	return context.WithValue(ctx, sessionKey{}, s)
}

// SessionFromContext returns the session running the host callable that
// received ctx. It is an error when no session ran the call.
func SessionFromContext(ctx context.Context) (*Session, error) {
	s, ok := ctx.Value(sessionKey{}).(*Session)
	if !ok {
		return nil, errors.New("buzz: no session is running this call")
	}
	return s, nil
}

// enter makes vm the session's current VM (for debugger introspection), charges
// its allocations to the session's owner and applies any pending step hook,
// returning a restore func to defer. Save-and-restore lets a pry() eval run a
// nested VM without losing the paused outer one.
func (s *Session) enter(vm *vmpackage.VM) func() {
	prev := s.curVM
	s.curVM = vm
	vm.SetOwner(s.owner)
	s.owner.RootEnv(s.env)
	if s.stepHook != nil {
		vm.SetStepHook(s.stepMask, s.stepHook)
	}
	if s.faultHook != nil {
		vm.SetFaultHook(s.faultHook)
	}
	return func() { s.curVM = prev }
}

// SetCompileObserver attaches obs, notified as this session compiles source
// (parse/check/compile phase timings) and resolves imports. Pass nil to detach.
// With none set the session compiles unchanged, adding no cost.
func (s *Session) SetCompileObserver(obs CompileObserver) { s.compileObserver = obs }

// AddCompileObserver adds obs beside any observer already set. A profile and a
// telemetry recorder can both watch one session; neither replaces the other.
// Nil is ignored, including a nil *Profile, so a caller can pass
// ProfileFromContext unconditionally.
func (s *Session) AddCompileObserver(obs CompileObserver) {
	if p, isProfile := obs.(*Profile); obs == nil || isProfile && p == nil {
		return
	}
	switch cur := s.compileObserver.(type) {
	case nil:
		s.compileObserver = obs
	case compileObservers:
		s.compileObserver = append(cur, obs)
	default:
		s.compileObserver = compileObservers{cur, obs}
	}
}

// SetBytecodeStore keeps compiled chunks so a later exec of the same source
// runs the saved chunk instead of compiling it again. The chunk is the .bo
// bytecode Chunk.Marshal already writes. Pass nil to compile every time.
//
// A hit skips parse, check and compile, not execution: the chunk's top level
// runs as it would after a compile. A saved chunk is trusted as the store
// hands it back, so the store must be one only this session's user can write.
func (s *Session) SetBytecodeStore(store BytecodeStore) { s.bytecodeStore = store }

// ImportLookup finds the .buzz file an import names the way this session's
// file search would, and returns its path and bytes. via names the files the
// import is nested in, outermost first; an import the entry makes passes none.
// ok is false when no file matches or it cannot be read. It searches files
// only: a native module, declaration module or module resolver that serves
// the path ahead of the file search is invisible to it.
type ImportLookup func(importPath string, via ...string) (path string, src []byte, ok bool)

// SetEntryFilter passes every entry program this session compiles through
// filter after it parses and before its imports resolve, so a statement the
// filter removes is neither loaded nor compiled. A module the entry imports
// is never filtered. A nil filter compiles the entry as parsed.
//
// id names the filter in the bytecode store's keys, so a chunk compiled
// through one filter is never served to a session using another or none; it
// must be non-empty with a filter. Each file the filter reads through lookup
// joins the saved chunk's closure, so the chunk goes stale when a file its
// decisions rested on changes.
func (s *Session) SetEntryFilter(id string, filter func(prog *ast.Program, lookup ImportLookup)) {
	if filter != nil && id == "" {
		panic("gopherbuzz: SetEntryFilter: a filter needs a non-empty id")
	}
	if filter == nil {
		id = ""
	}
	s.entryFilter, s.entryFilterID = filter, id
}

// lookupImport is the ImportLookup an entry filter receives. What it finds,
// including that nothing matched, is noted on the compile's frame.
func (s *Session) lookupImport(importPath string, via ...string) (string, []byte, bool) {
	f := bytecodeFile{importPath: strings.TrimPrefix(importPath, "buzz:")}
	for _, file := range via {
		abs, err := filepath.Abs(file)
		if err != nil {
			return "", nil, false
		}
		f.via = append(f.via, filepath.Dir(abs))
	}
	f.path = s.resolveRecorded(f)
	var data []byte
	if f.path != "" {
		var err error
		if data, err = s.readImportSource(f.path); err != nil {
			return f.path, nil, false
		}
		f.sum = sha256.Sum256(data)
	}
	if n := len(s.importFrames); n > 0 {
		s.importFrames[n-1].filterReads = append(s.importFrames[n-1].filterReads, f)
	}
	return f.path, data, f.path != ""
}

// SetSourceFile stamps path onto Chunk.SourceFile for subsequent compiles.
// Pass "" to clear. magus buzz -t --coverprofile sets this to the entry file
// before Exec so DebugFrame.Source and line coverage attribute hits correctly.
func (s *Session) SetSourceFile(path string) { s.sourceFile = path }

// EnableLineCoverage observes every compiled chunk and installs a line step
// hook that records hits into lc. Pass nil to detach both. Requires DebugLines,
// which session compiles already enable.
func (s *Session) EnableLineCoverage(lc *LineCoverage) {
	s.lineCover = lc
	if lc == nil {
		s.ClearStepHook()
		return
	}
	mask, hook := lc.StepHook()
	s.SetStepHook(mask, hook)
}

// SetFaultHook installs cb to fire when a VM executing this session's code faults
// (see vm.FaultKind: a recovered internal panic, or a host callable error raised
// as a throw). It is applied to each VM the session runs, gated exactly like the
// debugger step hook, so an unset hook costs nothing. Pass nil to detach.
func (s *Session) SetFaultHook(cb func(vmpackage.FaultKind)) { s.faultHook = cb }

// Eval compiles and runs code against the session's shared scope and returns the
// program's result value (the value of a trailing `return <expr>`, else Null).
// The REPL uses it to print bare expressions.
func (s *Session) Eval(ctx context.Context, code string) (vmpackage.Value, error) {
	chunk, err := s.compileShared(ctx, code)
	if err != nil {
		return vmpackage.Null, err
	}
	return s.EvalChunk(ctx, chunk)
}

// EvalChunk runs a previously compiled Chunk and returns its result value. The
// REPL driver compiles first (to tell a syntax error — fall back to the
// statement form — from a runtime error) then runs exactly once via this, so a
// snippet with side effects never executes twice.
func (s *Session) EvalChunk(ctx context.Context, chunk *vmpackage.Chunk) (vmpackage.Value, error) {
	s.noteEntryQualified(chunk)
	vm := vmpackage.NewVM(s.within(ctx))
	defer s.enter(vm)()
	v, err := vm.Run(chunk, s.env)
	return v, err
}

// Globals returns a snapshot of the session's top-level bindings (name → value),
// including host-injected globals. The REPL filters host names for .globals.
func (s *Session) Globals() map[string]vmpackage.Value {
	names := s.env.Names()
	slots := s.env.Slots()
	out := make(map[string]vmpackage.Value, len(names))
	for name, slot := range names {
		out[name] = slots[slot]
	}
	// The entry's own binding answers for its name, as in GetGlobal.
	for name := range s.entryQualified {
		if slot, ok := names[entryKeyPrefix+name]; ok {
			out[name] = slots[slot]
			delete(out, entryKeyPrefix+name)
		}
	}
	return out
}

// Exports returns the subset of Globals() whose names were declared with
// export in a file executed via Exec or ExecChunk. The map is a fresh snapshot;
// mutations don't affect the session.
func (s *Session) Exports() map[string]vmpackage.Value {
	if len(s.rootExportedNames) == 0 {
		return nil
	}
	all := s.Globals()
	out := make(map[string]vmpackage.Value, len(s.rootExportedNames))
	for name := range s.rootExportedNames {
		if v, ok := all[name]; ok {
			out[name] = v
		}
	}
	return out
}

// DoString executes code using the session's own context. Embedders needing
// per-call cancellation use Exec directly. Required by the cross-engine
// engine.Session interface (every backend implements DoString), so it stays
// even though it is a thin wrapper over Exec.
func (s *Session) DoString(code string) error { return s.Exec(s.ctx, code) }

// compileShared parses, type-checks, and compiles code for execution against
// the session's shared Env. The session runs many chunks against one Env
// (injected globals, prior definitions, target callbacks), so top-level
// declarations are Env bindings (SharedGlobals), not per-Run slots. Predefined
// globals are passed to the checker so they aren't flagged as undefined.
func (s *Session) compileShared(ctx context.Context, code string) (*vmpackage.Chunk, error) {
	// warnings (e.g. BZZ3001 unused imports) never fail Exec/Compile (only errs
	// does), but they are retained on the session (see lastWarnings) so a caller can
	// read them back afterward via Warnings() without re-resolving imports the way
	// calling Diagnostics() after the fact would.
	prog, errs, warnings, parseErr := s.checkShared(ctx, code, false)
	s.lastWarnings = warnings
	if parseErr != nil {
		return nil, parseErr
	}
	if len(errs) != 0 {
		return nil, errs[0]
	}
	// DebugLines so magus.pry() / the REPL can report a paused frame's line and
	// drive line-level stepping; the cost is one parallel int32 slice per chunk.
	compileStart := time.Now()
	home := s.ownHome(prog, code)
	chunk, err := CompileWith(prog, CompileOptions{
		SharedGlobals:   true,
		DebugLines:      true,
		PromoteTopLevel: s.promoteTopLevel,
		ImportedTypes:   s.importedTypes,
		ImportedNames:   s.importExportedNames(prog),
		EntryQualified:  s.entryQualified,
		EntryTypes:      s.entryTypes,
		TypeBound: func(key string) bool {
			v, ok := s.env.Get(key)
			return ok && s.isObjectDef(v)
		},
		ModuleTypes: s.importedModuleTypes,
		ModuleScope: s.moduleScope(code),
		SourceFile:  s.sourceFile,
		skipSibling: len(s.siblingStatements(prog)),
		home:        home,
		homes:       s.declHomes,
	})
	if err == nil {
		s.noteConformance(home.qualifier, chunk)
	}
	if obs := s.compileObserver; obs != nil {
		obs.Phase(PhaseCompile, time.Since(compileStart), err)
	}
	if err == nil && s.lineCover != nil {
		s.lineCover.ObserveChunk(chunk)
	}
	if err == nil {
		s.keepEntryTypes(prog, chunk)
	}
	claimChunk(s.owner, chunk)
	return chunk, err
}

// moduleScope is empty for the entry and a digest of code for an imported
// module. A digest carries no path, so a stored chunk loads after a move.
func (s *Session) moduleScope(code string) string {
	if !s.collectImportPrivate {
		return ""
	}
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:8])
}

// moduleHome is the declHome of an imported module. With no namespace, where
// upstream uses the script path, it is qualified by module, the import path its
// declarations are registered under, else by a digest of its source code.
func (s *Session) moduleHome(prog *ast.Program, module, code string) *declHome {
	home := programHome(prog, "")
	if home.qualifier == "" {
		home.qualifier = unnamedQualifier(module, code)
	}
	if s.conformance == nil {
		s.conformance = map[string][]string{}
	}
	home.resolved = s.conformance
	return home
}

// unnamedQualifier qualifies a module that declares no namespace; see moduleHome.
func unnamedQualifier(module, code string) string {
	if module != "" {
		return strings.ReplaceAll(module, "/", `\`)
	}
	// No path, for the reason moduleScope carries none.
	sum := sha256.Sum256([]byte(code))
	return "#" + hex.EncodeToString(sum[:8])
}

// ownHome is the declHome of the program being compiled from code: an imported
// module's while this session loads one, else the entry's.
func (s *Session) ownHome(prog *ast.Program, code string) *declHome {
	if s.collectImportPrivate || s.module {
		return s.moduleHome(prog, s.importing, code)
	}
	return programHome(prog, "")
}

// ownQualifier is ownHome's qualifier, read off code's leading statements: a
// chunk taken from the bytecode store runs with no program parsed.
func (s *Session) ownQualifier(code string) string {
	if !s.collectImportPrivate && !s.module {
		return ""
	}
	if ns := s.declaredNamespace(code); ns != nil {
		return strings.Join(ns, `\`)
	}
	return unnamedQualifier(s.importing, code)
}

// noteConformance records the conformance lists of the objects chunk declares
// for the module qualifier names. The entry, qualified by nothing, has no
// importer to read them.
func (s *Session) noteConformance(qualifier string, chunk *vmpackage.Chunk) {
	if qualifier == "" {
		return
	}
	for _, c := range chunk.Consts {
		decl := c.ObjDecl()
		if decl == nil || len(decl.Conforms) == 0 {
			continue
		}
		if s.conformance == nil {
			s.conformance = map[string][]string{}
		}
		s.conformance[protocolName(qualifier, decl.Name)] = decl.Conforms
	}
}

// importExportedNames are the names only imports exported, which they bound bare.
// Only a namespace-less prog consults them (see CompileOptions.ImportedNames), so
// any other gets nil, as does a session with no flat import.
func (s *Session) importExportedNames(prog *ast.Program) map[string]bool {
	for _, stmt := range prog.Stmts {
		if _, ok := stmt.(*ast.NamespaceStmt); ok {
			return nil
		}
	}
	var out map[string]bool
	for name := range s.exportedNames {
		if s.rootExportedNames[name] {
			continue
		}
		if out == nil {
			out = map[string]bool{}
		}
		out[name] = true
	}
	return out
}

// noteEntryQualified records the names chunk bound under the entry's per-module
// key. It reads the chunk's constants rather than its source, so a chunk the
// bytecode store replays records them as a compiled one does.
func (s *Session) noteEntryQualified(chunk *vmpackage.Chunk) {
	for name := range entryQualifiedIn(chunk) {
		if s.entryQualified == nil {
			s.entryQualified = map[string]bool{}
		}
		s.entryQualified[name] = true
	}
}

// entryQualifiedIn is the set of names chunk spells under the entry's key.
func entryQualifiedIn(chunk *vmpackage.Chunk) map[string]bool {
	var out map[string]bool
	for _, c := range chunk.Consts {
		if !c.IsString() {
			continue
		}
		if name, ok := strings.CutPrefix(c.AsString(), entryKeyPrefix); ok {
			if out == nil {
				out = map[string]bool{}
			}
			out[name] = true
		}
	}
	return out
}

// keepEntryTypes hands a later chunk's checker and compiler the object and enum
// types prog declared under the entry's key, so a later `Node{}` builds and checks
// as the Node this chunk declared rather than the one an import exports.
func (s *Session) keepEntryTypes(prog *ast.Program, chunk *vmpackage.Chunk) {
	qualified := entryQualifiedIn(chunk)
	if len(qualified) == 0 {
		return
	}
	for _, stmt := range prog.Stmts {
		name, private := topLevelPrivate(stmt)
		if !private || !qualified[name] {
			continue
		}
		switch d := stmt.(type) {
		case *ast.ObjectDecl:
			if s.entryTypes == nil {
				s.entryTypes = map[string]*ast.ObjectDecl{}
			}
			s.entryTypes[name] = d
		case *ast.EnumDecl:
		default:
			continue
		}
		s.entryTypeDecls = slices.DeleteFunc(s.entryTypeDecls, func(n ast.Node) bool {
			kept, _ := topLevelPrivate(n)
			return kept == name
		})
		s.entryTypeDecls = append(s.entryTypeDecls, stmt)
	}
}

// SetTestSibling makes an already checked production file visible to the
// test entry in the same namespace. Use a fresh session per suite. Imports
// never inherit these declarations, even if they share the namespace.
func (s *Session) SetTestSibling(prog *ast.Program) {
	s.testSibling = prog
}

func (s *Session) siblingStatements(prog *ast.Program) []ast.Node {
	if s.testSibling == nil || s.collectImportPrivate {
		return nil
	}
	ns := programNamespace(prog)
	if len(ns) == 0 || !slices.Equal(ns, programNamespace(s.testSibling)) {
		return nil
	}
	return s.testSibling.Stmts
}

// The sibling has already run in its own chunk. The checker and the
// compiler need its declarations, but emitting them again would repeat
// initializers and attribute their coverage to the test file.
func prependSibling(prog *ast.Program, sibling []ast.Node) []typeError {
	names := make(map[string]bool)
	for _, stmt := range sibling {
		if name, _ := topLevelPrivate(stmt); name != "" {
			names[name] = true
		}
	}
	var errs []typeError
	for _, stmt := range prog.Stmts {
		if name, _ := topLevelPrivate(stmt); names[name] {
			pos := ast.NodePos(stmt)
			errs = append(errs, typeError{Line: pos.Line, Col: pos.Col, Msg: "duplicate declaration of " + name + " in test and sibling"})
		}
	}
	prog.Stmts = slices.Concat(sibling, prog.Stmts)
	return errs
}

// withEntryTypes returns prog as a later chunk's checker should see it: the
// types earlier chunks kept (keepEntryTypes) declared ahead of its own
// statements, minus any it declares again. Only a namespace-less prog gets them.
func (s *Session) withEntryTypes(prog *ast.Program) *ast.Program {
	if len(s.entryTypeDecls) == 0 {
		return prog
	}
	own := map[string]bool{}
	for _, stmt := range prog.Stmts {
		if _, isNS := stmt.(*ast.NamespaceStmt); isNS {
			return prog
		}
		if name, private := topLevelPrivate(stmt); private {
			own[name] = true
		}
	}
	stmts := make([]ast.Node, 0, len(s.entryTypeDecls)+len(prog.Stmts))
	for _, d := range s.entryTypeDecls {
		if name, _ := topLevelPrivate(d); !own[name] {
			stmts = append(stmts, d)
		}
	}
	checked := *prog
	checked.Stmts = append(stmts, prog.Stmts...)
	return &checked
}

// claimChunk gives o the constants of c and of every function nested in it. The
// compiler builds them with the package-level constructors, which charge no
// owner, so the session that compiled or decoded a chunk takes them.
func claimChunk(o *vmpackage.Owner, c *vmpackage.Chunk) {
	if c == nil {
		return
	}
	o.Claim(c.Consts...)
	o.RootConstants(c.Consts...)
	for _, f := range c.Funs {
		claimChunk(o, f)
	}
}

// checkShared parses and type-checks code against the session's shared scope,
// returning the parsed program and every type error found (not just the first).
// It is the shared front half of compileShared and Diagnostics: compileShared
// compiles on success and reports only the first error, while Diagnostics returns
// them all for the editor. A parse error comes back separately as parseErr, since
// type-checking has no tree to run against when parsing fails.
//
// warnings holds diagnostics that must never fail a compile (currently just BZZ3001
// unused-import); compileShared discards them, Diagnostics surfaces them alongside
// typeErrs. They start as candidates from parsing (see parseModedTracked) and are
// filtered by importUsageIsReliable once loadFileImports resolves each import: a
// namespace binding that was never referenced (qualified or not) is reliably
// "unused" ONLY when its import cannot ALSO have flat-merged its members straight into
// scope (gopherbuzz's own extension over upstream; see importUsageIsReliable). Warnings
// are suppressed entirely for a REPL session (s.repl); upstream Buzz does the same
// (Parser.zig gates the same warning on `self.flavor != .Repl`), because a REPL
// evaluates one statement at a time, so an import "unused so far" may be used by
// a line not typed yet.
func (s *Session) checkShared(ctx context.Context, code string, everyImport bool) (prog *ast.Program, typeErrs []typeError, warnings []typeError, parseErr error) {
	parseStart := time.Now()
	prog, unused, findings, err := parseModedTracked(s.parseCache, s.scanner, code, !s.embedded)
	if obs := s.compileObserver; obs != nil {
		obs.Phase(PhaseParse, time.Since(parseStart), err)
	}
	if err != nil {
		return nil, nil, nil, err
	}
	if s.entryFilter != nil {
		s.entryFilter(prog, s.lookupImport)
	}
	prog = s.withPrelude(prog)
	// Resolve file-based imports before type-checking so the globals they
	// introduce are visible to the checker. Also tells us how each import actually
	// resolved, which unused-import warnings need (see importUsageIsReliable below).
	outcomes, err := s.loadFileImports(ctx, prog, everyImport)
	if err != nil {
		return nil, nil, nil, joinFindings(findings, err)
	}
	if !s.repl {
		for _, u := range unused {
			if !importUsageIsReliable(outcomes[ast.Pos{Line: u.Line, Col: u.Col}], u.Alias) {
				continue
			}
			msg := fmt.Sprintf("import %q is never used", u.Path)
			if u.Alias != "" {
				msg = fmt.Sprintf("import %q as %s is never used", u.Path, u.Alias)
			}
			// A WARNING, deliberately, though upstream makes this a compile ERROR
			// (tests/compile_errors/unused-import.buzz). Measured 2026-08-11, twice:
			//
			//  1. The check has FALSE POSITIVES it cannot fix at this layer.
			//     `referenced` flips when the BINDING NAME is seen, so
			//     `import "buzz:std"; print("x");` reads as unused even though the
			//     flat call is a real use; knowing that would need each module's
			//     export table, which lives past resolution, not in the parser.
			//  2. Upstream's own suite CONTRADICTS itself here.
			//     tests/behavior/namespace.buzz and
			//     tests/compile_errors/unused-import.buzz are semantically identical
			//     (both import an unused `buzz:math` beside a used `buzz:std`) and
			//     are expected to compile and to fail respectively. They differ only
			//     in import order. No consistent rule satisfies both, so promoting
			//     this to an error trades one suite's file for the other's.
			//
			// Fix (1) before revisiting: an accurate check is the precondition, and
			// it is worth doing on its own merits even while this stays a warning.
			warnings = append(warnings, typeError{Line: u.Line, Col: u.Col, Code: UnusedImport, Severity: SeverityWarning, Msg: msg})
		}
	}
	names := s.env.Names()
	globals := make([]string, 0, len(names))
	for name := range names {
		// Exports-only import visibility: a name made private by some flat import
		// is hidden from this compile's checker unless another module exported it.
		// It stays in the runtime Env (the owning module's functions still read it).
		if s.importPrivate[name] && !s.exportedNames[name] {
			continue
		}
		if s.hidesImport(name) {
			continue
		}
		globals = append(globals, name)
	}
	if sibling := s.siblingStatements(prog); len(sibling) > 0 {
		if errs := prependSibling(prog, sibling); len(errs) > 0 {
			return prog, mergeFindings(findings, errs), warnings, nil
		}
	}
	checkStart := time.Now()
	s.syncHostTypes()
	s.checkPrelude = s.checkPrelude.sync(s.importedTypes, s.declHomes)
	unlabeled := unlabeledArgs(findings)
	errs, checkWarnings := newChecker(checkInput{
		globals:          globals,
		embedded:         s.embedded,
		base:             s.checkPrelude,
		moduleFuncs:      s.importedModuleFuncs,
		moduleTypes:      s.importedModuleTypes,
		moduleVars:       s.importedModuleVars,
		typeExports:      s.importedTypeExports,
		declImports:      s.declImports,
		importNamespaces: s.importNamespaces,
		valueImports:     s.resolverBound,
		nested:           s.programNestedImports(prog),
		private:          s.importPrivateHint(),
		closedEnums:      s.closedEnums,
		homes:            s.declHomes,
		own:              s.ownHome(prog, code),
		unlabeled:        unlabeled,
	}).checkProgram(s.withEntryTypes(prog))
	s.adviseImports(errs)
	nameFindings(findings, unlabeled)
	errs = mergeFindings(findings, errs)
	warnings = append(warnings, checkWarnings...)
	if obs := s.compileObserver; obs != nil {
		var firstErr error
		if len(errs) > 0 {
			firstErr = errs[0] // typeError satisfies error; report the first, as compileShared does
		}
		obs.Phase(PhaseCheck, time.Since(checkStart), firstErr)
	}
	return prog, errs, warnings, nil
}

// adviseImports names the line to add on each UnimportedNamespace error whose
// namespace a registered native module binds.
func (s *Session) adviseImports(errs []typeError) {
	for i, e := range errs {
		if e.member != "" {
			s.adviseMember(&errs[i])
		}
		if e.Code != UnimportedNamespace {
			continue
		}
		if path, ok := s.nativeImportPath(e.namespace); ok {
			errs[i].Msg += fmt.Sprintf("; add `import %q;`", path)
		}
	}
}

// nativeImportPath is the registered native module path an import binds as ns:
// ns itself, else the only path whose last segment is ns. Two candidates name
// nothing, since guessing between them would hand the reader a wrong line.
func (s *Session) nativeImportPath(ns string) (string, bool) {
	if _, ok := s.nativeModules[ns]; ok {
		return ns, true
	}
	found := ""
	for path := range s.nativeModules {
		if path[strings.LastIndexByte(path, '/')+1:] != ns {
			continue
		}
		if found != "" {
			return "", false
		}
		found = path
	}
	return found, found != ""
}

// moduleError is an imported file failing to load: err is the failure, and its
// position is in file, not in the importer.
type moduleError struct {
	file string
	err  error
}

func (e *moduleError) Error() string { return e.err.Error() }
func (e *moduleError) Unwrap() error { return e.err }

// importFailed reports the module file that importPath resolved to failing with err.
func importFailed(importPath, file string, err error) error {
	return bzz.Wrapf(UnresolvedImport, &moduleError{file: file, err: err}, "buzz: import %q: %v", importPath, err)
}

// MissingImportError is an import that names no file.
type MissingImportError struct {
	// Path is the import as written.
	Path string
	// Places are the files that would have answered it, in search order.
	Places []string
}

func (e *MissingImportError) Error() string {
	return fmt.Sprintf("buzz: import %q: module not found", e.Path)
}

// failedModule is the innermost module whose import failed in err, or nil.
func failedModule(err error) *moduleError {
	var inner, me *moduleError
	for e := err; errors.As(e, &me); e = me.err {
		inner = me
	}
	return inner
}

// parseDiagnostic locates err, a failure before type-checking, in the file it
// happened in: the innermost module whose import failed, else the checked source.
func parseDiagnostic(err error) Diagnostic {
	if d, ok := DiagnosticFromError(err); ok && (d.File != "" || d.Code != "") {
		return d
	}
	line, col, msg := splitBuzzPos(err.Error())
	return Diagnostic{Line: line, Col: col, Msg: msg}
}

// Diagnostic is a positioned diagnostic for editor tooling. Line and Col are
// 1-based; a zero Line means no position was recoverable (Col is only meaningful
// beside a nonzero Line). Msg has the "buzz: line L:C:" prefix stripped; the
// position travels in the fields instead. Code is the BZZ diagnostic code (empty for
// a parse error, which has no code). Severity's zero value is SeverityError, matching
// every diagnostic before this field existed (a parse error has no Severity set either,
// so it reads as an error, correctly). Msg/Line/Col/Code/Severity mirror the unexported
// checker typeError; keep the two shapes in sync if either gains a field. File does not:
// a Session is handed source text, never its path, so File is set only on a
// diagnostic inside an imported file and the caller fills in the rest.
type Diagnostic struct {
	Line, Col int
	Code      diagnostics.Code
	Msg       string
	Severity  Severity
	// File is the path this diagnostic is reported against. A caller that knows the
	// checked source's path should set it where it is empty: a warning naming only
	// "line 37:66" sends its reader grepping the tree for which file aired it.
	File string
}

// String renders d the same shape typeError.Error() renders a hard error in:
// "[CODE] buzz: line L:C: <severity: >msg", plus a "see: <url>" line when Code is
// set, so a warning a caller prints reads consistently with the errors this
// package already produces. With File set the position becomes "<file>:L:C", the
// shape an editor and every other compiler already know how to jump to.
func (d Diagnostic) String() string {
	at := fmt.Sprintf("line %d:%d", d.Line, d.Col)
	if d.File != "" {
		at = fmt.Sprintf("%s:%d:%d", d.File, d.Line, d.Col)
	}
	msg := fmt.Sprintf("buzz: %s: %s", at, d.Msg)
	if d.Severity == SeverityWarning {
		msg = fmt.Sprintf("buzz: %s: warning: %s", at, d.Msg)
	}
	if d.Code == "" {
		return msg
	}
	return fmt.Sprintf("[%s] %s\n  see: %s", d.Code, msg, bzz.URL(d.Code))
}

// Warnings returns the non-fatal diagnostics (currently just BZZ3001 unused
// imports) found by the most recent Exec or Compile call on this session; see
// lastWarnings for why it is last-compile rather than accumulated. Nil before any
// compile.
//
// Unlike Diagnostics, this is a plain read of state compileShared already computed
// on the run path: it does not re-resolve imports or re-execute anything, so it is
// safe to call right after Exec/Compile on a live session you intend to keep using.
func (s *Session) Warnings() []Diagnostic {
	if len(s.lastWarnings) == 0 {
		return nil
	}
	out := make([]Diagnostic, len(s.lastWarnings))
	for i, w := range s.lastWarnings {
		out[i] = Diagnostic{Line: w.Line, Col: w.Col, Code: w.Code, Msg: w.Msg, Severity: w.Severity}
	}
	return out
}

// Diagnostics parses and type-checks code against the session's shared scope and
// returns every diagnostic the editor should surface: a single parse error (checking
// cannot proceed past it), or otherwise every type error the checker found. Unlike
// Exec and Compile it does not stop at the first error, so it can drive live
// squiggles per keystroke.
//
// It is NOT side-effect-free. Resolving the program's imports executes each imported
// module's top-level code and reads its file from disk, so the checker can see the
// globals and types they define (there is no check-only import pass). It also mutates
// session state (loadedPaths, importCache, env, importedTypes). Call it on a fresh or
// throwaway session (the embedded playground path (dry.Diagnostics) makes a new one per
// call), never on a live session you still intend to Exec: a later real import binds
// the module from what this call cached without running it again, so its top level runs
// here, against whatever the file said at the time.
func (s *Session) Diagnostics(code string) []Diagnostic {
	// Diagnostics takes no per-call ctx (see the doc comment above); it runs
	// against the session's own lifetime like the rest of the no-ctx API.
	_, errs, warnings, parseErr := s.checkShared(s.ctx, code, true)
	if parseErr != nil {
		return syntaxDiagnostics(parseErr)
	}
	out := make([]Diagnostic, 0, len(errs)+len(warnings))
	for _, e := range errs {
		out = append(out, e.diagnostic())
	}
	for _, w := range warnings {
		out = append(out, w.diagnostic())
	}
	return out
}

// DiagnosticFromError locates err, an Exec or Compile failure. ok is false when it carries
// no position. File is the imported module that failed, even then, and "" for the entry.
func DiagnosticFromError(err error) (d Diagnostic, ok bool) {
	if inner := failedModule(err); inner != nil {
		d, ok = DiagnosticFromError(inner.err)
		d.File = inner.file
		return d, ok
	}
	var te typeError
	if errors.As(err, &te) {
		return te.diagnostic(), true
	}
	if err == nil {
		return Diagnostic{}, false
	}
	s := err.Error()
	i := strings.Index(s, "buzz: line ")
	if i < 0 {
		return Diagnostic{}, false
	}
	s, _, _ = strings.Cut(s[i:], "\n")
	line, col, msg := splitBuzzPos(s)
	if line == 0 {
		return Diagnostic{}, false
	}
	return Diagnostic{Line: line, Col: col, Msg: msg}, true
}

// splitBuzzPos parses the "buzz: line L:C: message" shape the parser and checker
// emit, returning the position and the message with that prefix removed. On no
// match it returns a zero position and the input unchanged, so a diagnostic still
// surfaces (just without a caret). Kept regexp-free to stay light in the wasm build.
func splitBuzzPos(s string) (line, col int, msg string) {
	rest := s
	if i := strings.Index(rest, "line "); i >= 0 {
		rest = rest[i+len("line "):]
	} else {
		return 0, 0, s
	}
	l, rest, ok := scanUint(rest)
	if !ok || !strings.HasPrefix(rest, ":") {
		return 0, 0, s
	}
	c, rest, ok := scanUint(rest[1:])
	if !ok {
		return 0, 0, s
	}
	msg = strings.TrimSpace(strings.TrimPrefix(rest, ":"))
	if msg == "" {
		// The scanner words an unterminated interpolation "buzz: <what> at line L:C",
		// with the position last.
		before := strings.TrimSpace(strings.TrimPrefix(s[:strings.Index(s, "line ")], "buzz:"))
		msg = strings.TrimSpace(strings.TrimSuffix(before, " at"))
	}
	return l, c, msg
}

// scanUint reads a leading run of ASCII digits, returning the value and the
// remaining string; ok is false when s does not start with a digit.
func scanUint(s string) (n int, rest string, ok bool) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		n = n*10 + int(s[i]-'0')
		i++
	}
	return n, s[i:], i > 0
}

// importPrivateHint returns the names hidden by exports-only import visibility
// (importPrivate minus anything since exported), so the checker can suggest
// `export`ing one instead of reporting a bare "undefined". nil when none apply.
func (s *Session) importPrivateHint() map[string]bool {
	if len(s.importPrivate) == 0 {
		return nil
	}
	hint := make(map[string]bool, len(s.importPrivate))
	for name := range s.importPrivate {
		if !s.exportedNames[name] {
			hint[name] = true
		}
	}
	return hint
}

// loadFileImports scans prog for import statements and, for any module name not
// yet bound in the session, searches includeDirs for a matching .buzz file. The
// file is executed (via Exec, which recurses through compileShared) before the
// caller proceeds to type-check, so imported globals are visible to the checker.
// loadedPaths prevents re-execution and breaks import cycles.
//
// Alias semantics:
//   - no alias or alias "_": flat exec — file's globals merge into parent env.
//   - alias "x": exec in a sub-session (inheriting host globals), collect new
//     bindings, create a map value, bind it under "x" in the parent env.
//
// The returned map records how each import statement (keyed by its own position)
// actually resolved; see importUsageIsReliable, the only current reader.
func (s *Session) loadFileImports(ctx context.Context, prog *ast.Program, every bool) (map[ast.Pos]ImportOutcome, error) {
	// Note: don't early-return on empty includeDirs — host-provided synthetic
	// modules (e.g. "magus/extra") resolve without any include path.
	outcomes := map[ast.Pos]ImportOutcome{}
	var missing []syntaxFinding
	for _, stmt := range prog.Stmts {
		imp, ok := stmt.(*ast.ImportStmt)
		if !ok {
			continue
		}
		start := time.Now()
		names := s.importBindings(imp)
		wasBound := make([]bool, len(names))
		for i, name := range names {
			_, wasBound[i] = s.env.Get(name)
		}
		outcome, err := s.resolveImport(ctx, imp)
		outcomes[imp.Pos] = outcome
		if obs := s.compileObserver; obs != nil {
			obs.Import(imp.Path, outcome, time.Since(start), err)
		}
		var unresolved typeError
		if every && failedModule(err) == nil && errors.As(err, &unresolved) && unresolved.Code == UnresolvedImport {
			missing = append(missing, syntaxFinding{typeError: unresolved})
			continue
		}
		if err != nil {
			return outcomes, joinFindings(missing, err)
		}
		for i, name := range names {
			s.noteNamespaceImport(name, wasBound[i])
		}
	}
	return outcomes, joinFindings(missing, nil)
}

// importNamespace is the name imp binds its module under, and whether it binds one:
// a flat (`as _`) or selective import binds members instead.
func importNamespace(imp *ast.ImportStmt) (string, bool) {
	if imp.Alias == "_" || len(imp.Only) > 0 {
		return "", false
	}
	if imp.Alias != "" {
		return imp.Alias, true
	}
	parts := strings.Split(strings.TrimPrefix(imp.Path, "buzz:"), "/")
	return parts[len(parts)-1], true
}

// importBindings are the global names imp binds a namespace under. A nested
// declaration namespace binds its first segment, and the first segment of
// the part the importer's namespace does not share.
func (s *Session) importBindings(imp *ast.ImportStmt) []string {
	nested := s.nestedDeclNamespace(strings.TrimPrefix(imp.Path, "buzz:"), imp)
	if nested == "" {
		if name, binds := importNamespace(imp); binds {
			return []string{name}
		}
		return nil
	}
	head, _, _ := strings.Cut(nested, `\`)
	names := []string{head}
	if rel := s.relativeNamespace(nested); rel != "" {
		relHead, _, _ := strings.Cut(rel, `\`)
		names = append(names, relHead)
	}
	return names
}

// noteNamespaceImport records that an import bound name. A name the host bound
// before any import did stays a host global, visible to every module.
func (s *Session) noteNamespaceImport(name string, wasBound bool) {
	if wasBound && !s.entryImports[name] && !s.moduleImports[name] {
		return
	}
	set := &s.entryImports
	if s.collectImportPrivate {
		set = &s.moduleImports
	}
	if *set == nil {
		*set = map[string]bool{}
	}
	(*set)[name] = true
}

// hidesImport reports whether name is a namespace some other module imported,
// which the chunk being checked must import itself to name. An imported module
// sees none it did not import; an entry chunk also sees what earlier entry chunks
// imported, as a REPL line sees the lines before it.
func (s *Session) hidesImport(name string) bool {
	if s.collectImportPrivate {
		return s.entryImports[name] || s.moduleImports[name]
	}
	return s.moduleImports[name] && !s.entryImports[name]
}

// importUsageIsReliable reports whether an unreferenced namespace binding can be
// trusted as genuinely UNUSED for outcome/alias. gopherbuzz extends upstream Buzz: a
// plain (non-aliased) import whose source is a .buzz file or embedded declarations
// (ImportFile, ImportDecls) ALSO flat-merges its exports straight into scope; see
// loadFileImports's alias-semantics comment and resolveImport's ImportDecls branch,
// which flattens unconditionally, alias or not. A module used only through one of
// those flattened bare names (no `ns\member`/`ns.member` anywhere) is a real use this
// package cannot see without cross-referencing the imported file's export list against
// every identifier in the importer, so rather than risk that false positive, unused-
// import detection only trusts outcomes that provably never flatten:
//
//   - ImportNative / ImportResolver: always namespace-only for a real (non-"_") alias
//     or no alias; confirmed in resolveImport, neither branch flattens without an
//     explicit "as _".
//   - ImportFile WITH a real alias: resolveImport execs it in an isolated sub-session
//     (bindCachedAlias), so only the qualified form can possibly reach it.
//
// Everything else (ImportFile with no alias, ImportDecls always, ImportBound, whose
// original resolution kind this call can't see) is left unreported.
func importUsageIsReliable(outcome ImportOutcome, alias string) bool {
	switch outcome {
	case ImportNative, ImportResolver:
		return true
	case ImportFile:
		return alias != "" && alias != "_"
	case ImportBound, ImportDecls, ImportNotFound:
		return false
	}
	return false
}

// resolveImport resolves one import statement, binding whatever it names into the
// session and returning how it resolved (for a CompileObserver). It preserves the
// exact resolution order loadFileImports drove inline before instrumentation: an
// already-bound name, then a native module, a declaration module, the host module
// resolver, and finally a .buzz file on the search path. Every `continue` in the
// old loop is a `return <outcome>, nil` here; every error return carries the
// outcome it failed under.
func (s *Session) resolveImport(ctx context.Context, imp *ast.ImportStmt) (outcome ImportOutcome, err error) {
	noted := bytecodeImport{path: imp.Path, alias: imp.Alias, only: append([]string(nil), imp.Only...)}
	// Keyed on the path, not the statement, so a replayed chunk and an explicit
	// import of a prelude module also read that module without the prelude.
	if s.preludeImports(imp.Path) {
		s.preludeDepth++
		defer func() { s.preludeDepth-- }()
	}
	defer func() {
		// replaying is a cached chunk binding imports it already recorded. Noting
		// them again would write the imported module's imports onto the importer.
		if err != nil || s.replaying || len(s.importFrames) == 0 {
			return
		}
		top := len(s.importFrames) - 1
		s.importFrames[top].imports = append(s.importFrames[top].imports, noted)
	}()
	// `buzz:<name>` is upstream Buzz's package-manager scheme for a built-in
	// stdlib module (`import "buzz:os"`), disambiguating it from a package or
	// file import. gopherbuzz registers the stdlib under bare names, so strip
	// the scheme and resolve/bind as if the bare name was imported; the
	// original spelling is kept for diagnostics.
	resolvePath := strings.TrimPrefix(imp.Path, "buzz:")
	if err := s.rejectedImports[resolvePath]; err != nil {
		return ImportNotFound, err
	}
	parts := strings.Split(resolvePath, "/")
	basename := parts[len(parts)-1]

	// Determine the bound name used to detect "already loaded":
	// for aliased imports use the alias, else use the basename.
	boundName := basename
	if imp.Alias != "" && imp.Alias != "_" {
		boundName = imp.Alias
	}
	nested := s.nestedDeclNamespace(resolvePath, imp)
	if strings.Contains(imp.Alias, `\`) && !s.collectImportPrivate {
		if s.entryNested == nil {
			s.entryNested = map[string]bool{}
		}
		s.entryNested[imp.Alias] = true
	}
	if nested != "" {
		if !s.collectImportPrivate {
			if s.entryNested == nil {
				s.entryNested = map[string]bool{}
			}
			s.entryNested[nested] = true
		}
		if s.declaredNamespaces[nested] == resolvePath {
			s.bindNestedRelative(nested, resolvePath)
			return ImportBound, nil
		}
		boundName = nested
	}
	// A selective import binds its own names, not boundName, so "the module is already
	// bound" says nothing about whether those names are; skip the guard for it, or
	// `import "buzz:std"` followed by `import print from "buzz:std"` would bind nothing
	// the second time.
	other := s.nativeBound[boundName] != "" && s.nativeBound[boundName] != resolvePath
	if _, bound := s.env.Get(boundName); bound && len(imp.Only) == 0 && !s.namespacePrefixes[boundName] && !other {
		// A chunk compiled here was checked against the types that file declared,
		// so it depends on the file as much as the import that first loaded it.
		if len(s.importFrames) > 0 && !s.fileImportsDisabled {
			if path := s.locateImport(resolvePath); path != "" {
				if abs, err := filepath.Abs(path); err == nil {
					noted.files = s.importCache[abs].closureAs(resolvePath)
				}
			}
		}
		return ImportBound, nil
	}

	// Host-provided native modules (e.g. "magus/extra") resolve before
	// any filesystem search and bind directly under the import's name.
	if v, ok := s.nativeModules[resolvePath]; ok {
		// A module may register BOTH a native value and a Buzz declaration source under
		// one name (crypto, io). The native value is what runs -- and what a host
		// overlays its own methods onto -- while the source exists only to be read for
		// its signatures, which is what lets an inferred enum case in an argument
		// (`hash(.Md5, ...)`, `File.open(p, mode: .read)`) resolve. Collect it here and
		// do NOT execute it: executing would redefine at runtime what the native module
		// already provides.
		if src, hasDecls := s.moduleDecls[resolvePath]; hasDecls {
			// Per session, not in the shared loadedPaths: a sibling alias sub-session
			// that collected first holds the types in its own fields, where this
			// session's checker never looks.
			if !s.collectedDecls[resolvePath] {
				if s.collectedDecls == nil {
					s.collectedDecls = map[string]bool{}
				}
				s.collectedDecls[resolvePath] = true
				// A declaration source that does not parse declares nothing.
				prog, err := s.parse(src)
				if err != nil {
					prog = &ast.Program{}
				}
				if err := s.collectDeclImports(boundName, resolvePath, prog); err != nil {
					return ImportNative, err
				}
				s.collectProgram(boundName, resolvePath, src, prog)
				if err := s.checkDeclTypeNames(boundName, resolvePath, prog); err != nil {
					return ImportNative, err
				}
				// An enum the declarations export needs a runtime VALUE on the module,
				// not only a type for the checker. The compiler lowers an inferred case
				// to `ns\Enum.case` (compiler.go, EnumCaseExpr), which is a real member
				// lookup on this map, so without this the case resolves to null and the
				// host receives an empty string. Set it on v: the namespace is not bound
				// in env until after this point, which is why it has to be the module
				// value in hand rather than a lookup by name.
				s.declareEnumValues(v, prog)
				// An OBJECT the declarations export needs a runtime definition for the
				// same reason an enum needs a runtime value: the checker knowing the
				// type is not enough to CONSTRUCT one. Without this, `HttpRetry{...}`
				// type-checks (the collect above saw the declaration) and then throws
				// "unknown object type" at run time, because the VM resolves an object
				// literal through env, which nothing ever populated.
				//
				// Executing the declarations is safe, and the header of every generated
				// decls file says why: an `extern` emits no code, so running the source
				// defines its objects and enums and redefines none of the native
				// methods. The module value in hand is untouched, verified by calling
				// a native method after this runs.
				if err := s.declareObjectTypes(boundName, resolvePath, src, prog, v); err != nil {
					return ImportNative, err
				}
			}
		}
		exports := s.moduleTypeExports[resolvePath]
		if exports != nil {
			s.collectTypeExports(exports, imp.Only)
		}
		if len(imp.Only) > 0 {
			// `import print, assert from "buzz:std"` binds exactly the named members,
			// unprefixed. A name the module does not have is the import being wrong, so it
			// fails here rather than surfacing later as an unrelated "undefined".
			for _, name := range imp.Only {
				if exports[name] != nil {
					continue
				}
				member, has := v.MapGet(name)
				if !has {
					return ImportNative, missingMember(imp, name, v.MapKeys())
				}
				s.env.Define(name, member)
			}
			return ImportNative, nil
		}
		if imp.Alias == "_" {
			// `import "buzz:crypto" as _` is upstream's FLAT import: the module's members
			// land in the importing scope with no prefix, which is how upstream's own
			// suite calls `hash(...)` and `Buffer.init()`. Binding the module under its
			// basename instead (what this did before) left those names undefined -- and
			// undefined in the CHECKER too, since checkShared draws its globals from this
			// env after imports resolve.
			for _, k := range v.MapKeys() {
				if member, ok := v.MapGet(k); ok {
					s.env.Define(k, member)
				}
			}
			return ImportNative, nil
		}
		s.adoptNamespacePrefix(boundName, v)
		s.bindAliasValue(boundName, v)
		if s.nativeBound == nil {
			s.nativeBound = map[string]string{}
		}
		s.nativeBound[boundName] = resolvePath
		return ImportNative, nil
	}

	// Host-provided declaration modules ship as embedded .buzz source so the
	// importer can use their exported object/enum types. They flat-merge
	// like a file import; the loadedPaths guard (keyed by import path)
	// prevents a second exec.
	if src, ok := s.moduleDecls[resolvePath]; ok {
		key := "source:" + resolvePath
		aliased := imp.Alias != "" && imp.Alias != "_"
		if s.loadedPaths[key] {
			if cached := s.importCache[key]; cached != nil {
				if len(imp.Only) > 0 {
					return ImportBound, s.bindSelected(boundName, imp, cached)
				}
				if aliased {
					s.bindCachedAlias(boundName, cached)
					return ImportBound, nil
				}
				if prog, err := s.parse(src); err == nil {
					if err := s.collectDeclImports(boundName, resolvePath, prog); err != nil {
						return ImportBound, err
					}
				}
				return ImportBound, s.bindCachedFlat(boundName, imp.Path, cached, false)
			}
			return ImportBound, nil
		}
		if err := s.bindPrivateNatives(resolvePath, src); err != nil {
			return ImportDecls, err
		}
		s.loadedPaths[key] = true
		if len(imp.Only) > 0 || aliased {
			cached, err := s.loadIsolated(ctx, resolvePath, src, "")
			if err != nil {
				delete(s.loadedPaths, key)
				return ImportDecls, err
			}
			s.importCache[key] = cached
			if aliased {
				s.bindCachedAlias(boundName, cached)
				return ImportDecls, nil
			}
			return ImportDecls, s.bindSelected(boundName, imp, cached)
		}
		prog, err := s.parse(src)
		if err == nil {
			if err := s.collectDeclImports(boundName, resolvePath, prog); err != nil {
				delete(s.loadedPaths, key)
				return ImportDecls, err
			}
			// Upstream names a nested namespace's types only
			// qualified, so they never shadow a bare name.
			s.collectDecls(boundName, resolvePath, src, prog, nested == "")
		}
		exports, err := s.execImport(ctx, resolvePath, src)
		if err != nil {
			// Forget the attempt, so a later import in a long-lived session retries it
			// rather than finding it loaded with nothing to bind.
			delete(s.loadedPaths, key)
			return ImportDecls, bzz.Errorf(UnresolvedImport, "buzz: import %q: %v", imp.Path, err)
		}
		s.bindQualifiedTypes(boundName, prog)
		s.importCache[key] = s.cacheBindings(src, exports)
		s.importCache[key].module = resolvePath
		s.bindNamespaceObject(boundName, s.importCache[key].values)
		if ns := s.declaredNamespace(src); ns != nil {
			if err := s.bindNamespacePath(ns, s.importCache[key].values, imp.Path); err != nil {
				return ImportDecls, err
			}
		}
		s.bindNestedRelative(nested, resolvePath)
		return ImportDecls, nil
	}

	// A file the host names comes first. Then the host module resolver (e.g. local
	// magus spells: `import "spells/hello"`) gets first refusal on path-style imports,
	// ahead of the file search.
	path := s.hostImportFile(resolvePath)
	if path == "" && s.moduleResolver != nil {
		if v, ok := s.moduleResolver(resolvePath); ok {
			s.env.Define(boundName, v)
			s.owner.Claim(v)
			if s.resolverBound == nil {
				s.resolverBound = map[string]bool{}
			}
			s.resolverBound[boundName] = true
			return ImportResolver, nil
		}
	}

	if s.fileImportsDisabled {
		return ImportNotFound, bzz.Errorf(UnresolvedImport, "buzz: import %q: file imports are unavailable in this session", imp.Path)
	}
	if path == "" {
		path = s.findIncludeFile(resolvePath)
	}
	if path == "" {
		// Binding nothing would surface later as an unrelated "undefined" error, or never.
		return ImportNotFound, s.missingModule(imp, resolvePath)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return ImportFile, bzz.Errorf(UnresolvedImport, "buzz: import %q: resolve path: %v", imp.Path, err)
	}
	if s.loadedPaths[abs] {
		// No cache entry means abs is still loading: this import closes a cycle, and
		// binding nothing is what breaks it.
		cached := s.importCache[abs]
		if len(s.importFrames) > 0 {
			noted.files = cached.closureAs(resolvePath)
		}
		switch {
		case cached == nil:
		case len(imp.Only) > 0:
			return ImportBound, s.bindSelected(boundName, imp, cached)
		case imp.Alias != "" && imp.Alias != "_":
			s.bindCachedAlias(imp.Alias, cached)
		default:
			s.noteDeclaredNamespace(imp, cached.src)
			return ImportBound, s.bindCachedFlat(boundName, imp.Path, cached, true)
		}
		return ImportBound, nil
	}
	s.loadedPaths[abs] = true
	// A load that fails before its bindings are cached is forgotten, so a later import in
	// a long-lived session retries it; that is what keeps "no cache entry" meaning "still
	// loading" above.
	defer func() {
		if s.importCache[abs] == nil {
			delete(s.loadedPaths, abs)
		}
	}()

	data, err := s.readImportSource(path)
	if err != nil {
		return ImportFile, bzz.Errorf(UnresolvedImport, "buzz: import %q: %v", imp.Path, err)
	}
	// Hash the bytes the load below executes; only while a record is being written.
	if len(s.importFrames) > 0 {
		noted.files = []bytecodeFile{{importPath: resolvePath, path: path, sum: sha256.Sum256(data)}}
	}
	// Everything this file imports resolves relative to IT, not to whoever imported
	// it. Popped on the way out so a sibling import of the parent is unaffected.
	moduleDir := filepath.Dir(abs)
	s.importingDirs = append(s.importingDirs, moduleDir)
	defer func() { s.importingDirs = s.importingDirs[:len(s.importingDirs)-1] }()

	if len(imp.Only) > 0 || imp.Alias != "" && imp.Alias != "_" {
		// The importer sees only the selected names or the alias.
		cached, err := s.loadIsolated(ctx, "", string(data), moduleDir)
		if err != nil {
			return ImportFile, importFailed(imp.Path, path, err)
		}
		if len(s.importFrames) > 0 {
			noted.files = append(noted.files, isolatedClosure(s.lastClosure, moduleDir)...)
		}
		cached.files = noted.files
		s.importCache[abs] = cached
		if len(imp.Only) > 0 {
			return ImportFile, s.bindSelected(boundName, imp, cached)
		}
		s.bindCachedAlias(imp.Alias, cached)
		return ImportFile, nil
	}
	// Flat import: merge file's globals directly into this env, and
	// collect its exported types and functions so the importer can name
	// them (Exec only merges runtime values, not type declarations).
	prog := s.collectImportedModule(boundName, "", string(data))
	s.noteDeclaredNamespace(imp, string(data))
	exports, err := s.execImport(ctx, "", string(data))
	if err != nil {
		return ImportFile, importFailed(imp.Path, path, err)
	}
	s.bindQualifiedTypes(boundName, prog)
	if len(s.importFrames) > 0 {
		noted.files = append(noted.files, nestedClosure(s.lastClosure, moduleDir)...)
	}
	s.importCache[abs] = s.cacheBindings(string(data), exports)
	s.importCache[abs].files = noted.files
	// Also bind a namespace object under the basename so upstream-Buzz
	// qualified access (`regex\reCompile`) resolves the same export the
	// splat above bound unqualified (`reCompile`). gopherbuzz accepts both.
	s.bindNamespaceObject(boundName, s.importCache[abs].values)
	// And, when the file declares `namespace a\b\c`, bind its exports
	// under that full path too, matching upstream Buzz exactly (and
	// erroring on a duplicate namespace instead of failing downstream).
	if ns := s.declaredNamespace(string(data)); ns != nil {
		if err := s.bindNamespacePath(ns, s.importCache[abs].values, imp.Path); err != nil {
			return ImportFile, err
		}
		s.bindNamespaceRelative(ns, s.importCache[abs].values)
	}
	return ImportFile, nil
}

// collectImportedModule parses a flat-imported module's source and records its
// exported declarations on the session. Object/enum types go into importedTypes
// (so the checker can resolve them in annotations and literals); exported
// functions go into importedModuleFuncs[boundName] (so the checker can build a
// typed namespace object for the import instead of using `any`). Parse errors
// are ignored: the subsequent Exec re-parses the same source authoritatively.
//
// A cached chunk's replay collects too: nothing checks that chunk again, but a
// later compile in this session binds the same import as ImportBound and has
// only this collection to name the module's types from.
//
// It returns the parsed program, whose declarations the session now holds, so a
// caller reading them again does not parse src a second time; nil when src does
// not parse.
func (s *Session) collectImportedModule(boundName, module, src string) *ast.Program {
	prog, err := s.parse(src)
	if err != nil {
		return nil
	}
	s.closeEnums(prog)
	s.collectProgram(boundName, module, src, prog)
	return prog
}

// noteDeclaredNamespace records that an unaliased file import binds its module
// as the one-segment namespace it declares, not as its path's last segment.
// The declarations are collected under that name for the checker.
func (s *Session) noteDeclaredNamespace(imp *ast.ImportStmt, src string) {
	if imp.Alias != "" || len(imp.Only) > 0 {
		return
	}
	ns := s.declaredNamespace(src)
	if len(ns) != 1 {
		return
	}
	prog, err := s.parse(src)
	if err != nil {
		return
	}
	if s.importNamespaces == nil {
		s.importNamespaces = map[string]string{}
	}
	s.importNamespaces[imp.Path] = ns[0]
	s.closeEnums(prog)
	s.collectDecls(ns[0], "", src, prog, false)
}

// collectAliasedModule is collectImportedModule for an import bound as alias.
// Its types are nameable only as `alias\Name`: upstream resolves a bare name
// in the importer's own namespace alone (Parser.zig resolveGlobal).
func (s *Session) collectAliasedModule(alias, module, src string) {
	if prog, err := s.parse(src); err == nil {
		s.closeEnums(prog)
		s.collectDecls(alias, module, src, prog, false)
	}
}

// closeEnums records the exported enums of a file module as closed: unlike a host
// enum, a plain str or int does not fit them.
func (s *Session) closeEnums(prog *ast.Program) {
	for _, stmt := range prog.Stmts {
		d, ok := stmt.(*ast.EnumDecl)
		if !ok || !d.IsExported {
			continue
		}
		if s.closedEnums == nil {
			s.closedEnums = map[string]bool{}
		}
		s.closedEnums[enumDeclKey(d.Name, d.Backing, d.Cases)] = true
	}
}

// collectProgram records prog's exported declarations under boundName; see
// collectImportedModule.
func (s *Session) collectProgram(boundName, module, src string, prog *ast.Program) {
	s.collectDecls(boundName, module, src, prog, true)
}

// collectDecls records the exported declarations of prog under boundName. bare
// also makes its types nameable unqualified, as a flat import does. module and
// src tell its module apart; see moduleHome.
func (s *Session) collectDecls(boundName, module, src string, prog *ast.Program, bare bool) {
	var home *declHome
	for _, stmt := range prog.Stmts {
		switch d := stmt.(type) {
		case *ast.ObjectDecl:
			if d.IsExported {
				if home == nil {
					home = s.moduleHome(prog, module, src)
				}
				if s.declHomes == nil {
					s.declHomes = map[*ast.ObjectDecl]*declHome{}
				}
				s.declHomes[d] = home
				if bare {
					s.importedTypes = append(s.importedTypes, d)
				}
				s.rememberModuleType(boundName, d)
			}
		case *ast.EnumDecl:
			if d.IsExported {
				if bare {
					s.importedTypes = append(s.importedTypes, d)
				}
				s.rememberModuleType(boundName, d)
			}
		case *ast.FunDecl:
			if d.IsExported {
				if s.importedModuleFuncs == nil {
					s.importedModuleFuncs = map[string][]*ast.FunDecl{}
				}
				s.importedModuleFuncs[boundName] = append(s.importedModuleFuncs[boundName], d)
			}
		case *ast.DeclStmt:
			// An exported `final`/`var` is a namespace member exactly as a fun is.
			// Collected for COMPLETENESS rather than for its type: without it a
			// namespace has untracked members, so a MISS cannot be told from a member
			// that does not exist, which is what BZZ1007 needs to be able to say.
			if d.IsExported {
				if s.importedModuleVars == nil {
					s.importedModuleVars = map[string][]*ast.DeclStmt{}
				}
				s.importedModuleVars[boundName] = append(s.importedModuleVars[boundName], typedByCall(prog, d))
			}
		}
	}
}

// typedByCall returns an unannotated export initialised by a call to one of
// prog's own functions with that function's return annotation, which is the type
// upstream gives it. Other declarations come back as they are.
func typedByCall(prog *ast.Program, d *ast.DeclStmt) *ast.DeclStmt {
	call, ok := d.Value.(*ast.CallExpr)
	if !ok || d.TypeAnnot != "" {
		return d
	}
	callee, ok := call.Callee.(*ast.IdentExpr)
	if !ok {
		return d
	}
	for _, stmt := range prog.Stmts {
		if fd, ok := stmt.(*ast.FunDecl); ok && fd.Name == callee.Name && fd.RetAnnot != "" && len(fd.TypeParams) == 0 {
			typed := *d
			typed.TypeAnnot = fd.RetAnnot
			return &typed
		}
	}
	return d
}

// declDepKey is the namespace key a declaration module is collected under when
// another declaration source imports it. No identifier spells it, so it never
// meets a namespace a program binds.
func declDepKey(importPath string) string { return "import " + importPath }

// collectDeclImports collects the declaration modules prog imports and records under
// key which one each qualifier names: upstream resolves `fs\Path` through the
// script's own imports only (Parser.zig resolveGlobal). path is "" for a host
// declaration. A cycle is refused.
func (s *Session) collectDeclImports(key, path string, prog *ast.Program) error {
	if path != "" {
		s.declLoading = append(s.declLoading, path)
		defer func() { s.declLoading = s.declLoading[:len(s.declLoading)-1] }()
	}
	quals := map[string]string{}
	own := programNamespace(prog)
	for _, stmt := range prog.Stmts {
		imp, ok := stmt.(*ast.ImportStmt)
		if !ok {
			continue
		}
		dep := strings.TrimPrefix(imp.Path, "buzz:")
		src, isDecl := s.moduleDecls[dep]
		name, binds := s.declImportName(imp, src, own)
		if !binds || !isDecl {
			continue
		}
		if i := slices.Index(s.declLoading, dep); i >= 0 {
			chain := append(slices.Clone(s.declLoading[i:]), dep)
			return bzz.Errorf(UnresolvedImport, "buzz: import cycle between declaration modules: %s", strings.Join(chain, " -> "))
		}
		quals[name] = declDepKey(dep)
		if s.declDeps[dep] {
			continue
		}
		depProg, err := s.parse(src)
		if err != nil {
			return bzz.Errorf(UnresolvedImport, "buzz: import %q: declarations do not parse: %v", imp.Path, err)
		}
		if err := s.collectDeclImports(declDepKey(dep), dep, depProg); err != nil {
			return err
		}
		s.collectDecls(declDepKey(dep), dep, src, depProg, len(programNamespace(depProg)) < 2)
		if s.declDeps == nil {
			s.declDeps = map[string]bool{}
		}
		s.declDeps[dep] = true
	}
	if len(quals) > 0 {
		if s.declImports == nil {
			s.declImports = map[string]map[string]string{}
		}
		s.declImports[key] = quals
	}
	return nil
}

// checkDeclTypeNames reports the first qualified type in a declaration source that
// its own imports do not resolve. A collected source is never compiled, so without
// this the name would stay unresolved and accept any value. module names the source
// in the error.
func (s *Session) checkDeclTypeNames(key, module string, prog *ast.Program) error {
	imported := map[string]bool{}
	var annots []string
	own := programNamespace(prog)
	for _, stmt := range prog.Stmts {
		if imp, ok := stmt.(*ast.ImportStmt); ok {
			dep := s.moduleDecls[strings.TrimPrefix(imp.Path, "buzz:")]
			if name, binds := s.declImportName(imp, dep, own); binds {
				imported[name] = true
			}
		}
		ast.Inspect(stmt, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.FunDecl:
				annots = append(append(annots, v.ParamAnnots...), v.RetAnnot, v.YieldAnnot)
			case *ast.ObjectDecl:
				for _, f := range slices.Concat(v.Fields, v.StaticFields) {
					annots = append(annots, f.TypeAnnot)
				}
			case *ast.DeclStmt:
				annots = append(annots, v.TypeAnnot)
			}
			return true
		})
	}
	for _, annot := range annots {
		for name, qual := range qualifiedTypeNames(annot) {
			if !imported[qual] {
				return bzz.Errorf(UnimportedNamespace, "buzz: module %s: undefined type \"%s\\%s\": no import binds %s in its declarations", module, qual, name, qual)
			}
			if !s.declaresType(s.declImports[key][qual], name) {
				return bzz.Errorf(UndefinedType, "buzz: module %s: undefined type \"%s\\%s\": %s declares no type %s", module, qual, name, qual, name)
			}
		}
	}
	return nil
}

// declImportName is the qualifier a declaration declaring namespace own reaches
// imp's types by. depSrc is the imported declaration source. A nested namespace
// binds less the segments it shares with own, as upstream binds it.
func (s *Session) declImportName(imp *ast.ImportStmt, depSrc string, own []string) (string, bool) {
	name, binds := importNamespace(imp)
	if !binds || imp.Alias != "" {
		return name, binds
	}
	ns := s.declaredNamespace(depSrc)
	if len(ns) < 2 {
		return name, binds
	}
	shared := 0
	for shared < len(ns)-1 && shared < len(own) && ns[shared] == own[shared] {
		shared++
	}
	return strings.Join(ns[shared:], `\`), true
}

// bindNestedRelative binds the declaration module at path, bound as nested
// namespace ns, under the part the importer's namespace does not share. So
// shop\order is order inside shop. An existing binding wins.
func (s *Session) bindNestedRelative(ns, path string) {
	rel := s.relativeNamespace(ns)
	cached := s.importCache["source:"+path]
	if rel == "" || cached == nil {
		return
	}
	segs := strings.Split(rel, `\`)
	if _, taken := s.env.Get(segs[0]); taken {
		return
	}
	prog, err := s.parse(cached.src)
	if err != nil {
		return
	}
	cur := vmpackage.NewMap()
	for _, n := range cached.names {
		if v, ok := cached.values.MapGet(n); ok {
			cur.MapSet(n, v)
			if s.isObjectDef(v) {
				s.env.Define(QualifiedTypeKey(rel, n), v)
			}
		}
	}
	for i := len(segs) - 1; i > 0; i-- {
		parent := vmpackage.NewMap()
		parent.MapSet(segs[i], cur)
		cur = parent
	}
	s.env.Define(segs[0], cur)
	s.collectDecls(rel, cached.module, cached.src, prog, false)
}

// relativeNamespace is ns less the segments it shares with the importing
// module's namespace, or "" when it shares none or all of them.
func (s *Session) relativeNamespace(ns string) string {
	if ns == "" {
		return ""
	}
	segs := strings.Split(ns, `\`)
	shared := 0
	for shared < len(segs) && shared < len(s.ownNamespace) && segs[shared] == s.ownNamespace[shared] {
		shared++
	}
	if shared == 0 || shared == len(segs) {
		return ""
	}
	return strings.Join(segs[shared:], `\`)
}

// programNamespace is the segments of prog's `namespace` statement, or nil.
func programNamespace(prog *ast.Program) []string {
	for _, stmt := range prog.Stmts {
		if ns, ok := stmt.(*ast.NamespaceStmt); ok {
			return strings.Split(ns.Name, `\`)
		}
	}
	return nil
}

// declaresType reports whether the module collected under key exports a type name.
func (s *Session) declaresType(key, name string) bool {
	for _, d := range s.importedModuleTypes[key] {
		if typeDeclName(d) == name {
			return true
		}
	}
	return false
}

// declareEnumValues copies every exported enum in a module's declaration source onto
// the module value as a runtime enum.
//
// Only enums. The declarations also carry externs and object mirrors, and executing
// those would redefine what the native module already provides, which is exactly why
// resolveImport collects the source instead of running it. An enum has no native
// counterpart to collide with, so it is the one declaration that must also exist at
// run time for the code the compiler emits to find anything.
//
// Upstream Buzz has no equivalent gap: its stdlib is Buzz SOURCE that gets executed,
// so its enums are ordinary values. This restores that behaviour for a host module
// bound as a Go map.
//
// prog is the declaration source as collectImportedModule parsed it. Cost is a map
// insert per enum, once per module per session. Nothing runs per call.
func (s *Session) declareEnumValues(mod vmpackage.Value, prog *ast.Program) {
	for _, stmt := range prog.Stmts {
		d, isEnum := stmt.(*ast.EnumDecl)
		if !isEnum || !d.IsExported {
			continue
		}
		values, valErr := enumCaseValues(d)
		if valErr != nil {
			continue // a non-literal case is reported by the checker, not here
		}
		if _, taken := mod.MapGet(d.Name); !taken {
			mod.MapSet(d.Name, vmpackage.EnumDefValue(d.Name, d.Cases, values))
		}
	}
}

// declareObjectTypes gives a native module's exported `object` declarations real
// runtime definitions, so a caller can CONSTRUCT one and not merely annotate it.
//
// It is the object-shaped counterpart to declareEnumValues, and it exists for the
// same asymmetry: a declaration module that carries no native value is EXECUTED
// (see the branch below this one), which defines its objects as a side effect,
// while a module that does carry one is only ever collected for its signatures.
// That left the two kinds of module able to declare the same object with only one
// of them able to build it: `magus/spell` spells write `Command{...}` freely,
// while `http\HttpRetry{...}` threw.
//
// prog is src as collectImportedModule parsed it; mod is the native value.
// A source with no exported object runs nothing.
func (s *Session) declareObjectTypes(boundName, resolvePath, src string, prog *ast.Program, mod vmpackage.Value) error {
	if !declaresOnlyObjects(prog) {
		return nil
	}
	if declaresObjectMethods(prog) {
		return s.execObjectMethods(boundName, resolvePath, src, prog, mod)
	}
	// A FAILURE HERE IS NOT AN ERROR, and that is deliberate rather than lax.
	//
	// Collecting a declaration source merges its types into the session-wide list,
	// so a file may reference a type another bundle declares and still check
	// cleanly; magus's own declarations do exactly that, naming CheckStatus
	// from gen/types/doctorcheck.buzz. Executing has no such luxury: it needs the
	// source to be self-contained, and a cross-bundle reference is undefined.
	//
	// So execution is an OPTIONAL upgrade. Where the source stands alone its
	// objects become constructible; where it does not, the module is left exactly
	// as it was before this existed: collected, checkable, and with its objects
	// annotate-only. Returning the error instead would take a working import down
	// over a capability it never had.
	if _, err := s.execImport(s.ctx, resolvePath, src); err == nil {
		s.bindNativeObjectTypes(boundName, resolvePath, prog, mod)
	}
	return nil
}

// A native constructor may already provide static methods on the public member.
// The VM stores nominal identity separately so a local alias cannot shadow it.
func (s *Session) bindNativeObjectTypes(boundName, path string, prog *ast.Program, mod vmpackage.Value) {
	for _, stmt := range prog.Stmts {
		obj, ok := stmt.(*ast.ObjectDecl)
		if !ok || !obj.IsExported {
			continue
		}
		def, bound := s.env.Get(obj.Name)
		if !bound || !s.isObjectDef(def) {
			continue
		}
		s.env.Define(QualifiedTypeKey(boundName, obj.Name), def)
		name := QualifiedTypeKey(strings.ReplaceAll(path, "/", `\`), obj.Name)
		s.env.Define(vmpackage.NativeTypeKey(name), def)
		if _, exists := mod.MapGet(obj.Name); !exists {
			mod.MapSet(obj.Name, def)
		}
	}
}

// declaresOnlyObjects reports whether prog exports an object and no function
// with a body. Running an exported body flat-merges it into the importer, where
// a magusfile reads it as a target: io.buzz exports runFile beside File.
func declaresOnlyObjects(prog *ast.Program) bool {
	hasObject := false
	for _, stmt := range prog.Stmts {
		switch d := stmt.(type) {
		case *ast.ObjectDecl:
			hasObject = hasObject || d.IsExported
		case *ast.FunDecl:
			if d.IsExported && !d.IsExtern {
				return false
			}
		}
	}
	return hasObject
}

// declaresObjectMethods reports whether an exported object in prog has a
// method with a body, which only an executed source defines.
func declaresObjectMethods(prog *ast.Program) bool {
	for _, stmt := range prog.Stmts {
		d, ok := stmt.(*ast.ObjectDecl)
		if !ok || !d.IsExported {
			continue
		}
		if slices.ContainsFunc(d.Methods, func(m *ast.FunDecl) bool { return !m.IsExtern }) {
			return true
		}
	}
	return false
}

// execObjectMethods runs a source whose objects carry methods. Its private
// externs resolve to mod's members, as a module's own externs do upstream.
// A failure is a load error, since every method would be undefined.
func (s *Session) execObjectMethods(boundName, resolvePath, src string, prog *ast.Program, mod vmpackage.Value) error {
	for _, stmt := range prog.Stmts {
		d, ok := stmt.(*ast.FunDecl)
		if !ok || !d.IsExtern || d.IsExported {
			continue
		}
		member, has := mod.MapGet(d.Name)
		if !has {
			return bzz.Errorf(UnresolvedImport, "buzz: module %s: extern %q has no native member", resolvePath, d.Name)
		}
		s.bindPrivateExtern(d.Name, member)
	}
	if _, err := s.execImport(s.ctx, resolvePath, src); err != nil {
		return bzz.Errorf(UnresolvedImport, "buzz: module %s: its object methods cannot load: %v", resolvePath, err)
	}
	s.bindNativeObjectTypes(boundName, resolvePath, prog, mod)
	return nil
}

// bindPrivateExtern binds a module's private extern by its bare name, hidden
// from the importer's checker like any other import-private name.
func (s *Session) bindPrivateExtern(name string, member vmpackage.Value) {
	s.env.Define(name, member)
	if s.importPrivate == nil {
		s.importPrivate = map[string]bool{}
	}
	s.importPrivate[name] = true
}

// bindQualifiedTypes binds each object prog exports under QualifiedTypeKey too: two
// modules may export one name (magus and vcs both export CommandOptions), and the bare
// binding holds whichever ran last. Call it right after the module's source ran.
func (s *Session) bindQualifiedTypes(boundName string, prog *ast.Program) {
	if prog == nil {
		return
	}
	for _, stmt := range prog.Stmts {
		d, ok := stmt.(*ast.ObjectDecl)
		if !ok || !d.IsExported {
			continue
		}
		if v, bound := s.env.Get(d.Name); bound && s.isObjectDef(v) {
			s.env.Define(QualifiedTypeKey(boundName, d.Name), v)
		}
	}
}

// bindNamespaceObject binds, under name, a map of the names a flat import just
// exported, using that module's values. It lets upstream-style qualified access
// `name\export` resolve the same value the unqualified splat also bound. Skipped
// if name is already bound (e.g. the module exports something matching its own
// basename). A cached import must read its own values: a bare name in this
// session may belong to another module exporting the same identifier.
func (s *Session) bindNamespaceObject(name string, exports vmpackage.Value) {
	if strings.IndexByte(name, '\\') >= 0 {
		return
	}
	if _, exists := s.env.Get(name); exists && !s.namespacePrefixes[name] {
		return
	}
	m := vmpackage.NewMap()
	s.adoptNamespacePrefix(name, m)
	for _, n := range exports.MapKeys() {
		if v, ok := exports.MapGet(n); ok {
			m.MapSet(n, v)
		}
	}
	s.env.Define(name, m)
}

// cachedImport is what one evaluation of a module bound: its source, which each later
// importer's checker collects for itself, and its exported values by name.
type cachedImport struct {
	src string
	// module is the import path a host registered a declaration module under;
	// "" for a file.
	module string
	names  []string
	values vmpackage.Value // exported names only
	// An alias also exposes private globals from an isolated file.
	aliasValues vmpackage.Value
	// files is the module file and its closure, as the import that loaded it
	// recorded them for a bytecode store. Nil when nothing was recording.
	files []bytecodeFile
}

// closureAs is c's closure as an import spelled importPath, resolved from the
// current directory stack, records it. Nil when c recorded none.
func (c *cachedImport) closureAs(importPath string) []bytecodeFile {
	if c == nil || len(c.files) == 0 {
		return nil
	}
	out := slices.Clone(c.files)
	out[0].importPath, out[0].via, out[0].isolated = importPath, nil, false
	return out
}

// cacheBindings records the values names are bound to now, just after a flat import
// executed src.
func (s *Session) cacheBindings(src string, names []string) *cachedImport {
	m := vmpackage.NewMap()
	for _, n := range names {
		if v, ok := s.env.Get(n); ok {
			m.MapSet(n, v)
		}
	}
	return &cachedImport{src: src, names: m.MapKeys(), values: m}
}

// Selected functions retain their defining module's globals.
func (s *Session) bindSelected(boundName string, imp *ast.ImportStmt, cached *cachedImport) error {
	for _, name := range imp.Only {
		if _, ok := cached.values.MapGet(name); !ok {
			return missingMember(imp, name, cached.names)
		}
	}
	prog, err := s.parse(cached.src)
	if err != nil {
		return err
	}
	s.collectDecls(boundName, cached.module, cached.src, prog, false)
	for _, decl := range prog.Stmts {
		switch d := decl.(type) {
		case *ast.ObjectDecl:
			if d.IsExported && slices.Contains(imp.Only, d.Name) {
				s.importedTypes = append(s.importedTypes, d)
			}
		case *ast.EnumDecl:
			if d.IsExported && slices.Contains(imp.Only, d.Name) {
				s.importedTypes = append(s.importedTypes, d)
			}
		}
	}
	for _, name := range imp.Only {
		value, _ := cached.values.MapGet(name)
		s.env.Define(name, value)
	}
	return nil
}

// bindCachedFlat binds a module another session already evaluated the way a flat
// import binds it: its exports unqualified (an existing binding wins), a namespace
// object under boundName, and the namespace path it declares. relative adds the
// importer-relative namespace spellings, which only a file import gets.
func (s *Session) bindCachedFlat(boundName, importPath string, c *cachedImport, relative bool) error {
	s.collectImportedModule(boundName, c.module, c.src)
	for _, n := range c.names {
		// An export, as if the module had run here; importExportedNames reads it.
		s.exportedNames[n] = true
		v, ok := c.values.MapGet(n)
		if ok && s.isObjectDef(v) {
			s.env.Define(QualifiedTypeKey(boundName, n), v)
		}
		if _, bound := s.env.Get(n); bound {
			continue
		}
		if ok {
			s.env.Define(n, v)
		}
	}
	s.bindNamespaceObject(boundName, c.values)
	ns := s.declaredNamespace(c.src)
	if ns == nil {
		return nil
	}
	if err := s.bindNamespacePath(ns, c.values, importPath); err != nil {
		return err
	}
	if relative {
		s.bindNamespaceRelative(ns, c.values)
	}
	return nil
}

// bindCachedAlias binds a file another session already evaluated the way an
// aliased import binds it. See loadIsolated.
func (s *Session) bindCachedAlias(alias string, c *cachedImport) {
	s.collectAliasedModule(alias, c.module, c.src)
	values := c.values
	if c.aliasValues.IsMap() {
		values = c.aliasValues
	}
	for _, n := range values.MapKeys() {
		if v, _ := values.MapGet(n); s.isObjectDef(v) {
			s.env.Define(QualifiedTypeKey(alias, n), v)
		}
	}
	s.bindAliasValue(alias, values)
}

// bindAliasValue binds an import's namespace value under its alias. A nested
// alias `x\y` binds the value at y inside a map bound at x, merging into an
// x another alias already made, so `as a\lint` and `as b\lint` coexist.
func (s *Session) bindAliasValue(alias string, v vmpackage.Value) {
	segments := strings.Split(alias, `\`)
	if len(segments) == 1 {
		s.env.Define(alias, v)
		return
	}
	cur, ok := s.env.Get(segments[0])
	if !ok || !cur.IsMap() {
		cur = vmpackage.NewMap()
		s.env.Define(segments[0], cur)
		if s.namespacePrefixes == nil {
			s.namespacePrefixes = map[string]bool{}
		}
		s.namespacePrefixes[segments[0]] = true
	}
	for _, seg := range segments[1 : len(segments)-1] {
		next, ok := cur.MapGet(seg)
		if !ok || !next.IsMap() {
			next = vmpackage.NewMap()
			cur.MapSet(seg, next)
		}
		cur = next
	}
	cur.MapSet(segments[len(segments)-1], v)
}

// rememberModuleType records one exported type declaration under its module's bound
// name, for the namespace object the checker builds.
func (s *Session) rememberModuleType(boundName string, d ast.Node) {
	if s.importedModuleTypes == nil {
		s.importedModuleTypes = map[string][]ast.Node{}
	}
	s.importedModuleTypes[boundName] = append(s.importedModuleTypes[boundName], d)
}

// InNamespace reports whether src opens with the specified namespace,
// even if a later declaration fails to parse.
func InNamespace(src, name string) bool {
	s := Session{embedded: true}
	return name != "" && strings.Join(s.declaredNamespace(src), "\\") == name
}

// declaredNamespace returns the segments of a module's leading `namespace a\b\c`
// declaration (nil if it declares none). Upstream Buzz exposes a no-alias
// import's exports under this full path; gopherbuzz mirrors that in
// bindNamespacePath, in addition to its own basename/splat conveniences.
//
// Only the leading statements are parsed. Every caller either has already executed
// src or is about to, so a parse error later in the file surfaces there.
func (s *Session) declaredNamespace(src string) []string {
	toks, err := s.parseCache.tokenize(s.scanner, src)
	if err != nil || len(toks) == 0 {
		return nil
	}
	// Comments are not tokens, so these are the only first tokens that can reach a
	// namespace: `;` and `export name;` parse to no statement.
	switch toks[0].Kind {
	case token.Namespace, token.Semicolon, token.Export:
	default:
		return nil
	}
	p := newParser(s.scanner, toks)
	p.strict = !s.embedded
	for !p.check(token.EOF) {
		stmt, err := p.parseStmt()
		if err != nil {
			return nil
		}
		if stmt == nil {
			continue
		}
		if ns, ok := stmt.(*ast.NamespaceStmt); ok {
			return strings.Split(ns.Name, `\`)
		}
		return nil
	}
	return nil
}

// parse parses src in this session's mode, lexing through its parse cache.
func (s *Session) parse(src string) (*ast.Program, error) {
	return parseModed(s.parseCache, s.scanner, src, !s.embedded)
}

// bindNamespacePath makes a flat import's exports reachable under its declared
// `namespace a\b\c` path, matching upstream Buzz (`a\b\c\export`). Segments nest
// as maps, merging into any prefix a sibling namespace already created (so a\b
// and a\c coexist under one `a`). importPath is used only for the duplicate
// diagnostic. A single-segment namespace that collides with an existing binding
// (e.g. the module's basename equals its namespace) is left as-is: the basename
// object already resolves it. Returns an error on a duplicate namespace or a
// segment that collides with a non-map binding.
// adoptNamespacePrefix moves the nested namespaces a prefix map held for name
// onto mod, the module now bound as name. A member mod declares wins.
func (s *Session) adoptNamespacePrefix(name string, mod vmpackage.Value) {
	if !s.namespacePrefixes[name] {
		return
	}
	delete(s.namespacePrefixes, name)
	prefix, ok := s.env.Get(name)
	if !ok || !prefix.IsMap() {
		return
	}
	for _, k := range prefix.MapKeys() {
		if _, taken := mod.MapGet(k); taken {
			continue
		}
		if child, ok := prefix.MapGet(k); ok {
			mod.MapSet(k, child)
		}
	}
}

// programNestedImports is the nested namespaces prog's own imports
// bind. An entry chunk also names those an earlier entry chunk imported.
func (s *Session) programNestedImports(prog *ast.Program) *chunkNamespaces {
	out := &chunkNamespaces{bound: map[string]bool{}, relatives: map[string]string{}}
	if !s.collectImportPrivate {
		maps.Copy(out.bound, s.entryNested)
	}
	for _, stmt := range prog.Stmts {
		imp, ok := stmt.(*ast.ImportStmt)
		if !ok {
			continue
		}
		if strings.Contains(imp.Alias, `\`) {
			out.bound[imp.Alias] = true
			continue
		}
		ns := s.nestedDeclNamespace(strings.TrimPrefix(imp.Path, "buzz:"), imp)
		if ns == "" {
			continue
		}
		out.bound[ns] = true
		rel := s.relativeNamespace(ns)
		if strings.Contains(rel, `\`) {
			out.bound[rel] = true
			rel = ""
		}
		out.relatives[imp.Path] = rel
	}
	return out
}

// nestedDeclNamespace is the namespace of two or more segments a declaration
// module at path declares, when imp binds it unaliased; else "". Upstream
// binds such a module under that namespace alone.
func (s *Session) nestedDeclNamespace(path string, imp *ast.ImportStmt) string {
	if imp.Alias != "" || len(imp.Only) > 0 {
		return ""
	}
	if _, native := s.nativeModules[path]; native {
		return ""
	}
	src, ok := s.moduleDecls[path]
	if !ok {
		return ""
	}
	if ns := s.declaredNamespace(src); len(ns) > 1 {
		return strings.Join(ns, `\`)
	}
	return ""
}

// bindNamespaceRelative binds an imported module's exports under the part of its
// namespace that is NOT shared with the importing file's own.
//
// Upstream resolves a namespace relative to where you are: a file declaring
// `namespace commom\part` that imports `commom\part\here` reaches it as
// `here\message`, and a sibling at `commom\sibling` as `sibling\siblingMessage`.
// Only the full path was bound before, so both of those were undefined.
//
// The shared prefix is computed segment-wise, so the sibling case (sharing only
// `commom`) and the child case (sharing `commom\part`) fall out of one rule. With no
// namespace on either side there is no prefix to strip and this does nothing.
func (s *Session) bindNamespaceRelative(ns []string, exports vmpackage.Value) {
	shared := 0
	for shared < len(ns) && shared < len(s.ownNamespace) && ns[shared] == s.ownNamespace[shared] {
		shared++
	}
	rest := ns[shared:]
	// Nothing shared, or the paths are identical: the full-path binding already
	// covers it and there is no shorter name to add.
	if shared == 0 || len(rest) == 0 {
		return
	}

	leaf := vmpackage.NewMap()
	for _, n := range exports.MapKeys() {
		if v, ok := exports.MapGet(n); ok {
			leaf.MapSet(n, v)
		}
	}
	// Walk the remainder from the leaf outward, so a multi-segment remainder nests
	// the same way the full path does.
	cur := leaf
	for i := len(rest) - 1; i > 0; i-- {
		parent := vmpackage.NewMap()
		parent.MapSet(rest[i], cur)
		cur = parent
	}
	// An existing binding wins: a local name must never be shadowed by an import.
	if _, exists := s.env.Get(rest[0]); !exists {
		s.env.Define(rest[0], cur)
	}
}

func (s *Session) bindNamespacePath(segments []string, exports vmpackage.Value, importPath string) error {
	if len(segments) == 0 {
		return nil
	}
	full := strings.Join(segments, `\`)
	if prev, dup := s.declaredNamespaces[full]; dup {
		return fmt.Errorf("buzz: import %q: the namespace %q already exists (also declared by import %q)", importPath, full, prev)
	}
	// The ENTRY program's own namespace counts as taken too. Only imports were
	// compared against each other, so a module declaring the same namespace as the
	// file importing it bound straight over it: the importer's own exports became
	// unreachable under their own name.
	if strings.Join(s.ownNamespace, `\`) == full {
		return fmt.Errorf("buzz: import %q: the namespace %q already exists (it is this program's own namespace)", importPath, full)
	}

	leaf := vmpackage.NewMap()
	for _, n := range exports.MapKeys() {
		if v, ok := exports.MapGet(n); ok {
			leaf.MapSet(n, v)
			if s.isObjectDef(v) {
				s.env.Define(QualifiedTypeKey(full, n), v)
			}
		}
	}

	if len(segments) == 1 {
		name := segments[0]
		existing, bound := s.env.Get(name)
		exported, sameName := exports.MapGet(name)
		if !bound || (sameName && existing.Equal(exported)) {
			s.env.Define(name, leaf)
		}
		s.declaredNamespaces[full] = importPath
		return nil
	}

	// Multi-segment: walk/create nested maps, merging into existing prefixes.
	head := segments[0]
	var cur vmpackage.Value
	if existing, ok := s.env.Get(head); ok {
		if !existing.IsMap() {
			return fmt.Errorf("buzz: import %q: namespace %q conflicts with existing binding %q", importPath, full, head)
		}
		cur = existing
	} else {
		cur = vmpackage.NewMap()
		s.env.Define(head, cur)
		if s.namespacePrefixes == nil {
			s.namespacePrefixes = map[string]bool{}
		}
		s.namespacePrefixes[head] = true
	}
	for _, seg := range segments[1 : len(segments)-1] {
		next, ok := cur.MapGet(seg)
		if !ok {
			next = vmpackage.NewMap()
			cur.MapSet(seg, next)
		} else if !next.IsMap() {
			return fmt.Errorf("buzz: import %q: namespace %q conflicts with existing binding %q", importPath, full, seg)
		}
		cur = next
	}
	cur.MapSet(segments[len(segments)-1], leaf)
	s.declaredNamespaces[full] = importPath
	return nil
}

// loadIsolated keeps module globals out of the importer's scope. dir is the module
// file's directory, "" for a source with no file; the module's own imports resolve
// against it first, as a flat import's do.
func (s *Session) loadIsolated(ctx context.Context, module, src, dir string) (*cachedImport, error) {
	sub := newSession(s.ctx, withOwner(s.owner))
	if dir != "" {
		sub.importingDirs = []string{dir}
	}
	sub.embedded = s.embedded // inherit the parent session's parse mode
	sub.searchPaths = s.searchPaths
	sub.SetIncludeDirs(s.includeDirs)
	sub.loadedPaths = s.loadedPaths
	sub.importCache = s.importCache
	sub.nativeModules = s.nativeModules
	sub.privateNatives = s.privateNatives
	sub.moduleDecls = s.moduleDecls
	sub.moduleTypeExports = s.moduleTypeExports
	sub.importedTypeExports = maps.Clone(s.importedTypeExports)
	sub.moduleResolver = s.moduleResolver
	sub.importFile = s.importFile
	sub.rejectedImports = s.rejectedImports
	sub.fileImportsDisabled = s.fileImportsDisabled
	sub.ffi = s.ffi
	if !sub.ffi {
		sub.disableFFI()
	}
	sub.sourceReader = s.sourceReader
	sub.importExists = s.importExists
	sub.importSums = s.importSums
	sub.parseCache = s.parseCache
	sub.prelude, sub.preludeDepth = s.prelude, s.preludeDepth
	sub.scanner = s.scanner
	sub.compileObserver = s.compileObserver
	sub.interceptor = s.interceptor
	sub.bytecodeStore = s.bytecodeStore
	sub.precompiling = s.precompiling

	// Inherit what the parent has already collected from its own flat imports.
	// loadedPaths is shared (just above), so a module the parent imported returns
	// ImportBound here and never re-runs collectImportedModule, and without this the
	// sub-session's CHECKER never learns those types.
	//
	// The resulting failure is far from its cause, which is why this is worth the
	// three lines: an annotation naming such a type still resolves, so nothing errors
	// at the declaration. What breaks is `x.field ?? []`: joining a declared [T] with
	// an untyped empty list literal needs T resolvable, and unresolved it collapses to
	// any, taking the loop binding with it. See
	// TestSourceModule_TypesReachAnAliasedSubSession.
	//
	// Copied, not aliased: what the sub-session imports on its own must not appear in
	// the parent.
	sub.importedTypes = slices.Clone(s.importedTypes)
	sub.importedModuleFuncs = maps.Clone(s.importedModuleFuncs)
	sub.importedModuleTypes = maps.Clone(s.importedModuleTypes)
	sub.importedModuleVars = maps.Clone(s.importedModuleVars)
	sub.checkPrelude = s.checkPrelude.clone()
	sub.hostTypes, sub.hostTypesSeen = s.hostTypes, s.hostTypesSeen
	sub.collectedDecls = maps.Clone(s.collectedDecls)
	sub.nativeBound = maps.Clone(s.nativeBound)
	sub.declImports = maps.Clone(s.declImports)
	sub.declHomes = maps.Clone(s.declHomes)
	if s.conformance == nil {
		s.conformance = map[string][]string{}
	}
	sub.conformance = s.conformance
	sub.module = true
	sub.importing = module
	sub.importNamespaces = maps.Clone(s.importNamespaces)
	sub.closedEnums = maps.Clone(s.closedEnums)
	sub.declDeps = maps.Clone(s.declDeps)

	// Copy parent's current globals into the sub-session so the imported file
	// can reference host APIs (print, a host's own globals). The namespaces the
	// parent's imports bound come along at run time and stay hidden from the
	// sub-session's checker until the file imports them itself.
	hostNames := s.env.Names()
	hostSlots := s.env.Slots()
	for name, slot := range hostNames {
		sub.env.Define(name, hostSlots[slot])
	}
	for _, set := range []map[string]bool{s.entryImports, s.moduleImports} {
		for name := range set {
			if sub.moduleImports == nil {
				sub.moduleImports = map[string]bool{}
			}
			sub.moduleImports[name] = true
		}
	}

	// Execute the imported file.
	sub.ownNamespace = sub.declaredNamespace(src)
	exports, err := sub.exec(ctx, src)
	if err != nil {
		return nil, err
	}
	if s.bytecodeStore != nil {
		s.lastClosure = append([]bytecodeFile(nil), sub.lastClosure...)
	}

	cached := sub.cacheBindings(src, exports)
	cached.module = module

	// A name this module defines belongs in its alias map even when the parent
	// already bound it. Skipping every host snapshot name dropped that export,
	// and the qualified call then resolved to null.
	defined := make(map[string]bool, len(sub.chunkDefined))
	for _, name := range sub.chunkDefined {
		defined[name] = true
	}
	m := vmpackage.NewMap()
	for name, slot := range sub.env.Names() {
		if _, wasHost := hostNames[name]; wasHost && !defined[name] {
			continue
		}
		m.MapSet(name, sub.env.Slots()[slot])
	}
	cached.aliasValues = m
	return cached, nil
}

// findIncludeFile resolves an import path to a file. It first tries each
// searchPaths template (the whole import path is substituted for `?`, matching
// upstream Buzz where the import string — not just its basename — is the library
// name), then falls back to the plain includeDirs (-L / BUZZ_INCLUDE_PATH),
// searching importPath.buzz (flat). This matches upstream resolution exactly.
func (s *Session) findIncludeFile(importPath string) string {
	exists := s.importExists
	if exists == nil {
		exists = bzzExists
	}
	for p := range s.importPlaces(importPath) {
		if exists(p) {
			return p
		}
	}
	return ""
}

// importPlaces are the files importPath names, in the order the search tries them.
func (s *Session) importPlaces(importPath string) iter.Seq[string] {
	dirs := slices.Clone(s.importingDirs)
	// Upstream resolves against the importing file, so the innermost importer goes first.
	slices.Reverse(dirs)
	// A host puts the entry file's directory first in includeDirs. Upstream reads ./ and
	// ../ there, never against the working directory.
	if strings.HasPrefix(importPath, "./") || strings.HasPrefix(importPath, "../") {
		dirs = append(dirs, s.includeDirs...)
	}
	return func(yield func(string) bool) {
		for _, dir := range dirs {
			if !yield(filepath.Join(dir, importPath+".buzz")) {
				return
			}
		}
		for _, tmpl := range s.searchPaths {
			if p := expandSearchPath(tmpl, importPath); p != "" && !yield(p) {
				return
			}
		}
		for _, dir := range s.includeDirs {
			if !yield(filepath.Join(dir, importPath+".buzz")) {
				return
			}
		}
	}
}

// expandSearchPath fills a search-path template: it expands environment
// variables and substitutes `?` with importPath. It returns "" when the template
// references an unset environment variable, so an unset $BUZZ_PATH skips its
// entries instead of resolving to a bare "/?.buzz". Env expansion runs first so a
// `?` is never introduced by an env value (import paths contain no `$`).
func expandSearchPath(tmpl, importPath string) string {
	missing := false
	expanded := os.Expand(tmpl, func(key string) string {
		v := os.Getenv(key)
		if v == "" {
			missing = true
		}
		return v
	})
	if missing {
		return ""
	}
	return strings.ReplaceAll(expanded, "?", importPath)
}

func bzzExists(path string) bool { _, err := os.Stat(path); return err == nil }

// Compile parses, type-checks, and returns a runnable Chunk bound to this
// session's shared-globals scope. Pass the result to ExecChunk to run it,
// optionally multiple times without re-parsing.
func (s *Session) Compile(code string) (*vmpackage.Chunk, error) {
	// Compile takes no per-call ctx (public signature, unchanged); it runs
	// against the session's own lifetime like the rest of the no-ctx API.
	return s.compileShared(s.ctx, code)
}

// ExecChunk runs a previously compiled Chunk in the session's environment.
func (s *Session) ExecChunk(ctx context.Context, chunk *vmpackage.Chunk) error {
	s.noteEntryQualified(chunk)
	vm := vmpackage.NewVM(s.within(ctx))
	defer s.enter(vm)()
	_, err := vm.Run(chunk, s.env)
	if err == nil {
		for _, name := range chunk.Exports {
			s.exportedNames[name] = true
			if !s.collectImportPrivate {
				s.rootExportedNames[name] = true
			}
		}
	}
	return err
}

// SetGlobal binds name to v in the session's global Env. v and everything it
// reaches live as long as the session.
func (s *Session) SetGlobal(name string, v vmpackage.Value) {
	s.env.Define(name, v)
	s.owner.Claim(v)
}

// GetGlobal returns the value bound to name, or Null if unbound. The signature
// matches the cross-engine engine.Session interface (which returns a bare
// Value); absence and an explicit null binding both yield Null.
func (s *Session) GetGlobal(name string) vmpackage.Value {
	// The entry's own binding, where an import exports the same name: a host asking
	// for `main` means the script's.
	if s.entryQualified[name] {
		if v, ok := s.env.Get(entryKeyPrefix + name); ok {
			return v
		}
	}
	// A namespaced entry keys its unexported top-level names under its namespace;
	// upstream's entry-point search matches the script's own namespace the same way.
	if len(s.ownNamespace) > 0 {
		if v, ok := s.env.Get("\x00" + strings.Join(s.ownNamespace, "\\") + "\x00" + name); ok {
			return v
		}
	}
	v, _ := s.env.Get(name)
	return v
}

// errReleasedSession is what a call on a session whose slots were freed answers instead of
// running on values that now dangle or belong to another holder.
var errReleasedSession = errors.New("buzz: the session was released; a function it defined can no longer be called")

// Close cancels the session's context and releases every heap slot its values
// occupy. Any Value obtained from the session dangles after Close, so a caller
// that keeps one (a record every later session reads, say) keeps the session
// open instead. Closing twice releases nothing the second time.
func (s *Session) Close() error {
	s.cancel()
	if !s.kept {
		s.owner.UnrootEnv(s.env)
		if s.unroot != nil {
			s.unroot()
		}
	}
	if s.releaseOnClose {
		s.release()
	}
	return nil
}

// Keep hands the session's values to the caller: Close then cancels the context
// only, and the returned func releases them. For a holder of a Value that must
// outlive the load, such as a guard rule the registry calls after the magusfile
// that registered it has finished. The session has one holder: Keep twice, or Keep and a
// parent's owner, leaves two to release the same values, and only the first release
// frees them.
func (s *Session) Keep() (release func()) {
	s.releaseOnClose = false
	s.kept = true
	return s.release
}

// release frees every heap slot the session's values occupy. A host attaches
// values to a registered module or global after the session claimed it (a
// merged module table, an enum set on the magus namespace), and those belong to
// whichever session reaches them: this one, unless another claimed them first.
func (s *Session) release() {
	if !s.released.CompareAndSwap(false, true) {
		return
	}
	globals := s.env.Slots()
	roots := make([]vmpackage.Value, 0, len(globals)+len(s.nativeModules))
	roots = append(roots, globals...)
	for _, v := range s.nativeModules {
		roots = append(roots, v)
	}
	s.owner.Release(roots...)
}

// CallValue invokes a Buzz function (or direct callable) Value with the given arguments.
// Host code (e.g. magus target dispatch) uses this to call back into Buzz. fn and
// args become the session's: a host-built argument is released with the session,
// so pass a fresh one per call rather than one kept across sessions.
func (s *Session) CallValue(ctx context.Context, fn vmpackage.Value, args []vmpackage.Value) (vmpackage.Value, error) {
	if s.released.Load() {
		return vmpackage.Null, errReleasedSession
	}
	vm := vmpackage.NewVM(s.within(ctx))
	defer s.enter(vm)()
	s.owner.Claim(fn)
	for _, arg := range args {
		s.owner.Claim(arg)
	}
	s.owner.HoldArgs(ctx, fn)
	s.owner.HoldArgs(ctx, args...)
	if err := vm.Call(fn, args); err != nil {
		return vmpackage.Null, err
	}
	result, err := vm.Exec()
	s.holdOutcome(ctx, result, err)
	s.owner.FreeIfDue()
	return result, err
}

// holdOutcome keeps what a call answered with, its result or the value it threw,
// for whoever made the call.
func (s *Session) holdOutcome(ctx context.Context, result vmpackage.Value, err error) {
	if thrown, ok := vmpackage.ThrownValue(err); ok {
		result = thrown
	}
	s.owner.HoldResult(ctx, result)
}

// Pin keeps v reachable while the host holds it across calls, until the pin is
// released. A call's result stays reachable only until the session's next call.
func (s *Session) Pin(v vmpackage.Value) *vmpackage.Pin {
	return s.owner.Pin(v)
}

// CallMethod runs recv.name(args): how Go calls a method of a Buzz object, such as
// one conforming to a protocol. A missing method, a non-callable member or the
// wrong argument count is an error, never Null. recv and args become the session's,
// as in CallValue.
func (s *Session) CallMethod(ctx context.Context, recv vmpackage.Value, name string, args []vmpackage.Value) (vmpackage.Value, error) {
	if s.released.Load() {
		return vmpackage.Null, errReleasedSession
	}
	vm := vmpackage.NewVM(s.within(ctx))
	defer s.enter(vm)()
	s.owner.Claim(recv)
	for _, arg := range args {
		s.owner.Claim(arg)
	}
	s.owner.HoldArgs(ctx, recv)
	s.owner.HoldArgs(ctx, args...)
	result, err := vm.Invoke(recv, name, args)
	s.holdOutcome(ctx, result, err)
	s.owner.FreeIfDue()
	return result, err
}

// Conforms reports whether v is an object whose declaration names protocol.
// Matching methods or a matching name is not conformance. False for a
// non-object and on a released session.
//
// protocol is spelled as a script qualifies a type, `shapes\Drawable`: the
// module's namespace, else the import path its declarations are registered
// under. An entry program's protocol has its bare name.
func (s *Session) Conforms(v vmpackage.Value, protocol string) bool {
	if s.released.Load() {
		return false
	}
	return v.Conforms(protocol)
}
