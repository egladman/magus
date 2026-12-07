package launch

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	buzzstd "github.com/egladman/magus/libs/gopherbuzz/std"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// SourceExt is the suffix a source file carries under Program.Sources.
const SourceExt = ".buzz"

// The directories of a bundle, which buzzpack lays out and PrecompileMain
// reads: the sources, the assets, and the chunks precompiled from the sources.
const (
	SourcesDir  = "buzz"
	AssetsDir   = "assets"
	BytecodeDir = "bytecode"
)

// A Buzz program may call into a single-thread-affine framework (AppKit, GTK)
// through its natives or zdef, and those calls must come from the main thread.
func init() { //nolint:gochecknoinits // runtime.LockOSThread pins the main goroutine to the main thread only when called from init
	runtime.LockOSThread()
}

// App is what a packaged application knows about itself. Each native
// constructor receives it.
type App struct {
	Name     string
	BundleID string
	Version  string
	// Assets holds the files the manifest listed as assets, by the path it
	// gave them. Run makes it non-nil; with no assets every Open fails.
	Assets fs.FS
}

// NativeFunc builds the modules one Go package contributes. A module binds Go
// functions with Session.SetPrivateNatives, for a source module's non-exported
// externs, or Session.SetNativeModule. It must not register the application's
// own sources: Run has already done so.
type NativeFunc func(App) []buzz.Module

// Program is a packaged application: its sources, its natives and where it
// starts.
type Program struct {
	App
	// Entry is the import path of the module whose main runs.
	Entry string
	// Sources holds one file per module, at its import path plus SourceExt.
	Sources fs.FS
	Natives []NativeFunc
	// Bytecode holds the chunks Precompile wrote for Sources. Nil compiles
	// every source at launch. So do chunks of another bytecode format or of
	// other sources, which Log reports.
	Bytecode fs.FS
	// Log receives a line for each precompiled chunk a launch could not use.
	// Nil is the process's stderr.
	Log io.Writer
}

// Main runs p with the process's arguments and streams and exits. A failure
// is written to stderr and exits 1.
func Main(p Program) {
	if err := Run(context.Background(), p, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", p.Name, err)
		os.Exit(1)
	}
}

// Run registers p's sources and natives on a new session, executes the entry
// module and calls its main with args. print writes to stdout. Imports
// resolve only against std, p.Sources and p.Natives, never against files on
// disk. It returns when main returns.
func Run(ctx context.Context, p Program, args []string, stdout io.Writer) error {
	entry, err := readEntry(&p)
	if err != nil {
		return err
	}
	if p.Log == nil {
		p.Log = os.Stderr
	}
	var store buzz.BytecodeStore
	if p.Bytecode != nil {
		opened, err := openBytecode(p)
		if err != nil {
			fmt.Fprintf(p.Log, "%s: precompiled chunks unused, compiling every source: %v\n", p.Name, err)
		} else {
			store = opened
		}
	}
	return run(ctx, p, entry, args, stdout, store, nil)
}

// readEntry returns the entry module's source, and gives p the assets a
// program without any reads.
func readEntry(p *Program) (string, error) {
	if p.Entry == "" {
		return "", errors.New("launch: the program names no entry module")
	}
	if p.Sources == nil {
		return "", errors.New("launch: the program carries no sources")
	}
	entry, err := fs.ReadFile(p.Sources, p.Entry+SourceExt)
	if err != nil {
		return "", fmt.Errorf("launch: entry module %q: %w", p.Entry, err)
	}
	if p.Assets == nil {
		p.Assets = noAssets{}
	}
	return string(entry), nil
}

// sourcesFile holds, beside the chunks, the digest of the sources they were
// compiled from.
const sourcesFile = "SOURCES"

var errOtherSources = errors.New("launch: the chunks were compiled from other sources")

// openBytecode returns p.Bytecode as a store once its format and its sources
// are this program's. A chunk it then lacks is logged, and its source compiled.
func openBytecode(p Program) (*buzz.PrecompiledStore, error) {
	store, err := buzz.OpenPrecompiledStore(p.Bytecode, func(key string, err error) {
		fmt.Fprintf(p.Log, "%s: precompiled chunk %s unused, compiling its source: %v\n", p.Name, key, err)
	})
	if err != nil {
		return nil, err
	}
	want, err := fs.ReadFile(p.Bytecode, sourcesFile)
	if err != nil {
		return nil, fmt.Errorf("launch: precompiled chunks: %w", err)
	}
	got, err := sourcesDigest(p.Sources)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(want)) != got {
		return nil, errOtherSources
	}
	return store, nil
}

// sourcesDigest names the exact set of source files under sources.
func sourcesDigest(sources fs.FS) (string, error) {
	h := sha256.New()
	field := func(v []byte) {
		var n [8]byte
		binary.LittleEndian.PutUint64(n[:], uint64(len(v)))
		h.Write(n[:])
		h.Write(v)
	}
	err := fs.WalkDir(sources, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, SourceExt) {
			return err
		}
		src, err := fs.ReadFile(sources, path)
		if err != nil {
			return err
		}
		field([]byte(path))
		field(src)
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("launch: sources: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Precompile compiles p's entry module and every source it imports into dir,
// for a later Run to read as Program.Bytecode. It runs no Buzz. It does call
// each of p.Natives, since a native binds only once built. A source that does
// not compile is an error.
func Precompile(ctx context.Context, p Program, dir string) error {
	entry, err := readEntry(&p)
	if err != nil {
		return err
	}
	store, err := buzz.CreatePrecompiledDir(dir)
	if err != nil {
		return err
	}
	sess, err := newSession(ctx, p, io.Discard, store)
	if err != nil {
		return err
	}
	defer func() { _ = sess.Close() }()
	if err := sess.Precompile(ctx, entry); err != nil {
		return err
	}
	digest, err := sourcesDigest(p.Sources)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, sourcesFile), []byte(digest+"\n"), 0o644); err != nil {
		return fmt.Errorf("launch: precompiled chunks: %w", err)
	}
	return nil
}

// PrecompileMain precompiles p inside the bundle the process's one argument
// names, and exits. It reads p's sources and assets from the bundle. buzzpack
// runs it at build time, from a program that links the application's natives.
func PrecompileMain(p Program) {
	if len(os.Args) != 2 {
		fmt.Fprintf(os.Stderr, "%s: precompile takes the bundle directory, and nothing else\n", p.Name)
		os.Exit(2)
	}
	bundle := os.Args[1]
	p.Sources = os.DirFS(filepath.Join(bundle, SourcesDir))
	p.Assets = os.DirFS(filepath.Join(bundle, AssetsDir))
	if err := Precompile(context.Background(), p, filepath.Join(bundle, BytecodeDir)); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", p.Name, err)
		os.Exit(1)
	}
}

// newSession returns a session holding p's sources and natives, about to load
// the entry module. A run and a precompile share it, so their chunk keys agree.
func newSession(ctx context.Context, p Program, stdout io.Writer, store buzz.BytecodeStore) (*buzz.Session, error) {
	sess := buzz.NewSession(ctx, buzz.WithoutFileImports())
	env := buzz.ModuleEnv{Ctx: ctx, Out: stdout}
	if err := sess.Provide(env, buzzstd.Modules...); err != nil {
		return nil, errors.Join(err, sess.Close())
	}
	if err := registerSources(sess, p); err != nil {
		return nil, errors.Join(err, sess.Close())
	}
	for _, native := range p.Natives {
		if err := sess.Provide(env, native(p.App)...); err != nil {
			return nil, errors.Join(err, sess.Close())
		}
	}
	if store != nil {
		sess.SetBytecodeStore(store)
	}
	sess.SetSourceFile(p.Entry + SourceExt)
	return sess, nil
}

// run executes entry and calls its main. observe, when set, watches the
// session compile.
func run(ctx context.Context, p Program, entry string, args []string, stdout io.Writer, store buzz.BytecodeStore, observe buzz.CompileObserver) error {
	sess, err := newSession(ctx, p, stdout, store)
	if err != nil {
		return err
	}
	defer func() { _ = sess.Close() }()
	sess.AddCompileObserver(observe)
	if err := sess.Exec(ctx, entry); err != nil {
		return err
	}
	mainFn := sess.GetGlobal("main")
	if !mainFn.IsFun() {
		return fmt.Errorf("launch: entry module %q declares no main", p.Entry)
	}
	items := make([]vm.Value, len(args))
	for i, a := range args {
		items[i] = vm.StringValue(a)
	}
	_, err = sess.CallValue(ctx, mainFn, []vm.Value{vm.ListValue(items)})
	return err
}

// registerSources makes every source but the entry importable by its path
// under p.Sources.
func registerSources(sess *buzz.Session, p Program) error {
	return fs.WalkDir(p.Sources, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("launch: sources: %w", err)
		}
		if d.IsDir() || !strings.HasSuffix(path, SourceExt) {
			return nil
		}
		importPath := strings.TrimSuffix(path, SourceExt)
		if importPath == p.Entry {
			return nil
		}
		src, err := fs.ReadFile(p.Sources, path)
		if err != nil {
			return fmt.Errorf("launch: sources: %w", err)
		}
		sess.SetModuleDecls(importPath, string(src))
		return nil
	})
}

type noAssets struct{}

func (noAssets) Open(name string) (fs.File, error) {
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}
