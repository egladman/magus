package interp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/workspace"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
)

// ScriptWorkspace is the workspace a script reads, as the opener found it. The root
// package opens workspaces and this package cannot import it, so the caller adapts
// what it opened to these three reads.
type ScriptWorkspace struct {
	// Repo is nil while LoadErr is set.
	Repo types.WorkspaceRepository
	// LoadErr is why the workspace did not load. ApplySandbox still installs an edit judge.
	LoadErr      error
	CacheDir     string
	ApplySandbox func(context.Context) (context.Context, error)
}

// ScriptOpener opens the workspace at root. It returns nil, nil when there is none
// to attach.
type ScriptOpener func(ctx context.Context, root string) (*ScriptWorkspace, error)

// LoadError is a workspace load that failed: what it read and where it stopped. It
// renders as Err does.
type LoadError struct {
	// Files are the absolute paths the load read, sorted, and those a missing import
	// would have been read from.
	Files []string
	// File and Line place the failure, "" and 0 when Err does not.
	File string
	Line int
	// Msg is the failure without its place.
	Msg string
	Err error
}

// NewLoadError places err, a failed load that recorded its reads in log.
func NewLoadError(log *SourceLog, err error) *LoadError {
	var exec *ExecError
	var imp *ImportError
	file, cause := "", err
	switch {
	case errors.As(err, &exec):
		file, cause = exec.Path, exec.Err
	case errors.As(err, &imp):
		file, cause = imp.Path, imp.Err
	}
	d, _ := buzz.DiagnosticFromError(cause)
	first, _, _ := strings.Cut(cause.Error(), "\n")
	e := &LoadError{File: cmp.Or(d.File, file), Line: d.Line, Msg: cmp.Or(d.Msg, first), Err: err}
	for _, f := range log.Files() {
		e.Files = append(e.Files, f.Path)
	}
	if e.File != "" {
		e.Files = append(e.Files, e.File)
	}
	var missing *buzz.MissingImportError
	if errors.As(cause, &missing) {
		e.Files = append(e.Files, missing.Places...)
	}
	slices.Sort(e.Files)
	e.Files = slices.Compact(e.Files)
	return e
}

func (e *LoadError) Error() string { return e.Err.Error() }
func (e *LoadError) Unwrap() error { return e.Err }

// Where is the failure as `file:line: message`, the file relative to root when it lies
// there. It is the message alone when nothing places the failure.
func (e *LoadError) Where(root string) string {
	if e.File == "" {
		return e.Msg
	}
	file := e.File
	for _, pair := range [][2]string{{root, file}, {resolvedPath(root), resolvedPath(file)}} {
		if rel, err := filepath.Rel(pair[0], pair[1]); err == nil && filepath.IsLocal(rel) {
			file = filepath.ToSlash(rel)
			break
		}
	}
	if e.Line > 0 {
		file = fmt.Sprintf("%s:%d", file, e.Line)
	}
	return fmt.Sprintf("%s: %s", file, e.Msg)
}

// resolvedPath is path with its symlinks resolved, or path when they do not resolve.
func resolvedPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

func warnWorkspaceNotAttached(ctx context.Context, err error) {
	slog.WarnContext(ctx, "workspace not attached to this script; its workspace-reading members will raise MGS1022",
		attr.Error(err))
}

// lazyWorkspaceContext keeps workspace startup off the path for scripts that
// never read workspace state. Answering context keys directly lets bindings
// see a nil repository on failure and preserves optional repository interfaces.
type lazyWorkspaceContext struct {
	context.Context //nolint:containedctx // class a: lazyWorkspaceContext is itself a context.Context, no stored-ctx cost to weigh
	root            string
	open            ScriptOpener

	once         sync.Once
	workspace    types.WorkspaceRepository
	activityBase string
	// Keep the raw value so a typed nil slice remains distinct from an absent key.
	languages any

	// judge is the one ApplySandbox installs, set once attached.
	judge    std.EditJudge
	judgeErr error
}

var (
	workspaceContextKey = contextKeyReadBy(func(ctx context.Context) { types.WorkspaceFromContext(ctx) })
	activityContextKey  = contextKeyReadBy(func(ctx context.Context) { recorder.BaseFromContext(ctx) })
	editJudgeContextKey = contextKeyReadBy(func(ctx context.Context) { std.EditJudgeFromContext(ctx) })
	languagesContextKey = contextKeyReadBy(func(ctx context.Context) { std.LanguagesFromContext(ctx) })
)

func (c *lazyWorkspaceContext) Value(key any) any {
	switch key {
	case workspaceContextKey:
		c.once.Do(c.attach)
		if c.workspace == nil {
			return nil
		}
		return c.workspace
	case activityContextKey:
		c.once.Do(c.attach)
		if c.activityBase == "" {
			return nil
		}
		return c.activityBase
	case languagesContextKey:
		c.once.Do(c.attach)
		if c.languages != nil {
			return c.languages
		}
	case editJudgeContextKey:
		if _, err := workspace.FindRoot(c.root); err == nil {
			return c.editJudge()
		}
	}
	return c.Context.Value(key)
}

// editJudge defers the open to the first write into the workspace,
// so a write to a temp or env file opens nothing.
// A workspace that fails to open refuses the write.
func (c *lazyWorkspaceContext) editJudge() std.EditJudge {
	return std.EditJudge{
		Covers: func(ctx context.Context, path string) bool {
			root, err := workspace.FindRoot(c.root)
			if err != nil || !inDir(root, path) {
				return false
			}
			c.once.Do(c.attach)
			return c.judge.Covers == nil || c.judge.Covers(ctx, path)
		},
		Grade: func(ctx context.Context, path string, before, after []byte) error {
			c.once.Do(c.attach)
			if c.judge.Grade == nil {
				return fmt.Errorf("fs write %s: refused: the workspace that grades it did not open: %w", path,
					cmp.Or(c.judgeErr, errors.New("it attached no edit judge")))
			}
			return c.judge.Grade(ctx, path, before, after)
		},
	}
}

// inDir reports whether path, made absolute, lies under dir, by name or as the same
// directory under another spelling. dir's symlinks are resolved, since std resolves the
// path it grades.
func inDir(dir, path string) bool {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	if rel, err := filepath.Rel(dir, abs); err == nil && filepath.IsLocal(rel) {
		return true
	}
	want, err := os.Stat(dir)
	if err != nil {
		return false
	}
	for at := abs; ; at = filepath.Dir(at) {
		if info, err := os.Stat(at); err == nil && os.SameFile(info, want) {
			return true
		}
		if filepath.Dir(at) == at {
			return false
		}
	}
}

// attach opens against the parent context, so the open cannot re-enter Value and
// deadlock on once.
func (c *lazyWorkspaceContext) attach() {
	ws, err := c.open(c.Context, c.root)
	if err != nil {
		c.judgeErr = err
		warnWorkspaceNotAttached(c.Context, err)
		return
	}
	if ws == nil {
		return
	}
	if ws.LoadErr != nil {
		warnWorkspaceNotAttached(c.Context, ws.LoadErr)
	}
	c.workspace = ws.Repo
	c.activityBase = ws.CacheDir
	// Take the same host values as eager attachment, with the sandbox off here.
	sctx, err := ws.ApplySandbox(c.Context)
	if err != nil {
		c.judgeErr = err
		return
	}
	c.judge, _ = std.EditJudgeFromContext(sctx)
	c.languages = sctx.Value(languagesContextKey)
}

// keyRecorder is a context that records the last key looked up in it.
type keyRecorder struct {
	context.Context //nolint:containedctx // class a: keyRecorder is itself a context.Context, no stored-ctx cost to weigh
	key             any
}

func (r *keyRecorder) Value(key any) any {
	r.key = key
	return nil
}

// contextKeyReadBy returns the key read looks up, so a context can answer for a
// package whose unexported key it cannot name.
func contextKeyReadBy(read func(context.Context)) any {
	r := &keyRecorder{Context: context.Background()}
	read(r)
	return r.key
}
