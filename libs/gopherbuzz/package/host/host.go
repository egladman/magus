package host

import (
	"context"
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
	// BytecodeCache keeps compiled chunks under the user's cache directory, so
	// a later launch of the same version skips the compile.
	BytecodeCache bool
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
	if p.Entry == "" {
		return errors.New("host: the program names no entry module")
	}
	if p.Sources == nil {
		return errors.New("host: the program carries no sources")
	}
	entry, err := fs.ReadFile(p.Sources, p.Entry+SourceExt)
	if err != nil {
		return fmt.Errorf("host: entry module %q: %w", p.Entry, err)
	}
	if p.Assets == nil {
		p.Assets = noAssets{}
	}
	var store buzz.BytecodeStore
	if p.BytecodeCache {
		dir, err := bytecodeDir(p.App)
		if err != nil {
			return err
		}
		store = buzz.NewDiskBytecodeStore(dir)
	}
	return run(ctx, p, string(entry), args, stdout, store)
}

func run(ctx context.Context, p Program, entry string, args []string, stdout io.Writer, store buzz.BytecodeStore) error {
	sess := buzz.NewSession(ctx, buzz.WithoutFileImports())
	defer func() { _ = sess.Close() }()
	env := buzz.ModuleEnv{Ctx: ctx, Out: stdout}
	if err := sess.Provide(env, buzzstd.Modules...); err != nil {
		return err
	}
	if err := registerSources(sess, p); err != nil {
		return err
	}
	for _, native := range p.Natives {
		if err := sess.Provide(env, native(p.App)...); err != nil {
			return err
		}
	}
	if store != nil {
		sess.SetBytecodeStore(store)
	}

	sess.SetSourceFile(p.Entry + SourceExt)
	if err := sess.Exec(ctx, entry); err != nil {
		return err
	}
	mainFn := sess.GetGlobal("main")
	if !mainFn.IsFun() {
		return fmt.Errorf("host: entry module %q declares no main", p.Entry)
	}
	items := make([]vm.Value, len(args))
	for i, a := range args {
		items[i] = vm.StringValue(a)
	}
	_, err := sess.CallValue(ctx, mainFn, []vm.Value{vm.ListValue(items)})
	return err
}

// registerSources makes every source but the entry importable by its path
// under p.Sources.
func registerSources(sess *buzz.Session, p Program) error {
	return fs.WalkDir(p.Sources, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("host: sources: %w", err)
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
			return fmt.Errorf("host: sources: %w", err)
		}
		sess.SetModuleDecls(importPath, string(src))
		return nil
	})
}

// bytecodeDir is where app keeps compiled chunks. The version is part of the
// path so an update never reads the chunks of the release before it.
func bytecodeDir(app App) (string, error) {
	if app.BundleID == "" || app.Version == "" {
		return "", errors.New("host: the bytecode cache needs a bundle id and a version")
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("host: bytecode cache: %w", err)
	}
	return filepath.Join(cache, app.BundleID, "bytecode", app.Version), nil
}

type noAssets struct{}

func (noAssets) Open(name string) (fs.File, error) {
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}
