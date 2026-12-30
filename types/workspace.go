package types

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
)

// ErrUnknownProject is returned (wrapped) by WorkspaceRepository.ExpandPath
// when a caller refers to a project path that does not exist.
var ErrUnknownProject = errors.New("unknown project")

// ErrNoCache is returned by cache operations on a cache-free (Inspect) workspace.
var ErrNoCache = errors.New("no cache available")

// Workspace is the discovered set of projects under a root directory.
type Workspace struct {
	// Root is the workspace root, always absolute and symlink-free.
	Root string

	// Projects maps project path to *Project.
	Projects map[string]*Project

	// ImpactOnly records the dependencies added solely by cross-project target
	// reads. They affect change tracking without ordering same-name targets.
	ImpactOnly map[string][]string `json:"-" yaml:"-"`

	// VCSOptions holds explicit VCS configuration injected at construction time.
	VCSOptions VCSOptions

	// Workspaces are the knowledge.workspaces entries the load resolved, this
	// workspace's own first, or nil when it is not listed. Their projects are
	// never this workspace's projects.
	Workspaces []ListedWorkspace

	// graphObs is the default observer for Graph calls. Use ContextWithGraphObserver
	// for concurrent callers (the server) — SetGraphObserver is only safe for a sole owner.
	graphObsMu sync.RWMutex
	graphObs   Observer
}

// IsImpactOnly reports whether from depends on to solely through target reads.
func (w *Workspace) IsImpactOnly(from, to string) bool {
	return slices.Contains(w.ImpactOnly[from], to)
}

// SetGraphObserver installs a default graph observer. Pass nil to clear.
// For concurrent callers (the server) use ContextWithGraphObserver instead.
func (w *Workspace) SetGraphObserver(o Observer) {
	w.graphObsMu.Lock()
	w.graphObs = o
	w.graphObsMu.Unlock()
}

// GraphObserver returns the default graph observer, or nil.
func (w *Workspace) GraphObserver() Observer { //nolint:ireturn // the observability backend is Nop or OTel, chosen at runtime
	w.graphObsMu.RLock()
	defer w.graphObsMu.RUnlock()
	return w.graphObs
}

// All returns every project sorted by path, so output is stable across runs.
func (w *Workspace) All() []*Project {
	out := make([]*Project, 0, len(w.Projects))
	for _, p := range w.Projects {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b *Project) int { return cmp.Compare(a.Path, b.Path) })
	return out
}

// UnderPath returns every project whose Path has prefix as a path prefix.
func (w *Workspace) UnderPath(prefix string) []*Project {
	prefix = strings.TrimSuffix(filepath.ToSlash(prefix), "/") + "/"
	var out []*Project
	for _, p := range w.All() {
		if strings.HasPrefix(p.Path+"/", prefix) {
			out = append(out, p)
		}
	}
	return out
}

// NestedDirs returns the directories of the projects nested under the absolute dir,
// slash-separated and relative to it: the boundaries [GlobClaims] stops a glob rooted at
// dir from crossing. A project at dir itself is not nested.
func (w *Workspace) NestedDirs(dir string) []string {
	if w == nil {
		return nil
	}
	var out []string
	for _, p := range w.All() {
		if rel, err := filepath.Rel(dir, p.Dir); err == nil && rel != "." && filepath.IsLocal(rel) {
			out = append(out, filepath.ToSlash(rel))
		}
	}
	return out
}

// GlobClaims reports whether an output glob may claim rel, both relative to the same root:
// rel lies outside every one of nested, or the glob is rooted inside the deepest of them
// holding rel. A file inside a nested project is that project's, so `**/gen/*.go` claims
// the root's gen/ and not a nested project's, while a declared cross-project output such as
// `leaf/gen/*.go` still reaches in. A literal glob is rooted where it points, file or
// directory.
//
// The cache snapshot, the replay, the drift gate and the race replay all ask this, so all
// four agree on what a target's output is.
func GlobClaims(glob, rel string, nested []string) bool {
	owner := NestedOwner(rel, nested)
	if owner == "" {
		return true
	}
	base := glob
	if i := strings.IndexAny(glob, "*?[{"); i >= 0 {
		base = ""
		if j := strings.LastIndex(glob[:i], "/"); j >= 0 {
			base = glob[:j]
		}
	}
	return base == owner || strings.HasPrefix(base, owner+"/")
}

// NestedOwner returns the deepest of nested that holds rel, or "" when none does.
func NestedOwner(rel string, nested []string) string {
	owner := ""
	for _, d := range nested {
		if len(d) > len(owner) && strings.HasPrefix(rel, d+"/") {
			owner = d
		}
	}
	return owner
}

// Get returns the project with the given path, or nil.
func (w *Workspace) Get(path string) *Project {
	if w == nil {
		return nil
	}
	return w.Projects[path]
}

type workspaceKey struct{}
type rejectedWorkspace struct{}

// WorkspaceBindingError reports a workspace replacement inside an evaluation.
func WorkspaceBindingError(ctx context.Context) error {
	if _, rejected := ctx.Value(workspaceKey{}).(rejectedWorkspace); rejected {
		return errors.New("cannot replace the workspace during an evaluation")
	}
	return nil
}

// WithWorkspace returns a context carrying ws for downstream code (e.g. audit).
// The workspace rides on the context rather than a parameter because it must
// cross the spell-invocation boundary (spells.Driver.Invoke takes only ctx +
// InvokeRequest), reaching host bindings the run engine cannot thread it to
// directly. WorkspaceFromContext callers must handle a nil result.
func WithWorkspace(ctx context.Context, ws WorkspaceRepository) context.Context {
	if eval := EvalOnceFromContext(ctx); eval != nil {
		// Workspace membership is fixed when the evaluation begins. Do not
		// substitute a new provider while reusing another evaluation's cells.
		if current := WorkspaceFromContext(ctx); current != nil && reflect.ValueOf(current).Comparable() && current == ws {
			return ctx
		}
		return context.WithValue(ctx, workspaceKey{}, rejectedWorkspace{})
	}
	return context.WithValue(ctx, workspaceKey{}, ws)
}

// WorkspaceFromContext returns the WorkspaceRepository from ctx, or nil when no
// workspace was installed (e.g. a direct SpellDriver call outside a run).
func WorkspaceFromContext(ctx context.Context) WorkspaceRepository { //nolint:ireturn // the workspace backing is chosen at runtime
	w, _ := ctx.Value(workspaceKey{}).(WorkspaceRepository)
	return w
}

type activeDispatchKey struct{}

// ActiveDispatch records which projects are running a target of their OWN during this
// run, so the descendant-write audit can tell a child's writes from a parent reaching
// across a boundary.
//
// It is filled as dispatch happens rather than derived from declarations, because the
// dependency that reaches a descendant is often not on the target being audited: the
// root's build needs go-build, and go-build is what needs the nested project. Only the
// live dispatch sees the whole chain. Entries are project dirs, which is what the
// dispatcher knows and what the audit already carries per descendant.
type ActiveDispatch struct {
	mu sync.Mutex
	m  map[string]struct{}
}

// Mark records dir as running its own target. Safe for concurrent use: cross-project
// dependencies dispatch in parallel.
func (a *ActiveDispatch) Mark(dir string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.m == nil {
		a.m = map[string]struct{}{}
	}
	a.m[dir] = struct{}{}
}

// Has reports whether dir was marked.
func (a *ActiveDispatch) Has(dir string) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.m[dir]
	return ok
}

// WithActiveDispatch installs a shared ActiveDispatch for one run.
func WithActiveDispatch(ctx context.Context, a *ActiveDispatch) context.Context {
	return context.WithValue(ctx, activeDispatchKey{}, a)
}

// ActiveDispatchFromContext returns the run's ActiveDispatch, or nil.
func ActiveDispatchFromContext(ctx context.Context) *ActiveDispatch {
	a, _ := ctx.Value(activeDispatchKey{}).(*ActiveDispatch)
	return a
}

type graphObserverKey struct{}

// ContextWithGraphObserver returns a context carrying a request-scoped graph observer.
// Use this instead of SetGraphObserver when sharing a workspace across goroutines.
func ContextWithGraphObserver(ctx context.Context, o Observer) context.Context {
	return context.WithValue(ctx, graphObserverKey{}, o)
}

// GraphObserverFromContext returns the request-scoped observer, or nil.
func GraphObserverFromContext(ctx context.Context) Observer { //nolint:ireturn // the observability backend is Nop or OTel, chosen at runtime
	o, _ := ctx.Value(graphObserverKey{}).(Observer)
	return o
}

// EvalOnce holds what one evaluation computes once. An evaluation is one scheduled
// attempt with every body it needs through ctx.needs, or one script. Every read inside
// it sees the same snapshot, so a body that writes files and reads the knowledge graph
// again sees the graph as the evaluation began. A failed computation is not kept, so a
// canceled context never sticks. End drops everything it holds.
type EvalOnce struct {
	mu     sync.Mutex
	cells  map[string]*evalOnceCell
	ended  bool
	warned bool
}

type evalOnceCell struct {
	mu   sync.Mutex
	done bool
	v    any
}

// Do returns the value computed for key in this evaluation, computing it on the first
// call. Concurrent callers of one key wait for the one computation. A nil holder computes
// every time, as does one that has ended.
func (m *EvalOnce) Do(key string, compute func() (any, error)) (any, error) {
	if m == nil {
		return compute()
	}
	m.mu.Lock()
	if m.ended {
		announce := !m.warned
		m.warned = true
		m.mu.Unlock()
		if announce {
			slog.WarnContext(context.Background(), "evaluation already ended: computing again instead of reusing its snapshot", "key", key)
		}
		return compute()
	}
	if m.cells == nil {
		m.cells = map[string]*evalOnceCell{}
	}
	c := m.cells[key]
	if c == nil {
		c = &evalOnceCell{}
		m.cells[key] = c
	}
	m.mu.Unlock()

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done {
		return c.v, nil
	}
	v, err := compute()
	if err != nil {
		return nil, err
	}
	c.v, c.done = v, true
	return v, nil
}

// End closes the evaluation. The holder keeps no computed value afterwards, and every
// later Do computes, as on a nil holder. A Do already computing finishes and returns its
// value, which is not kept. The first Do after End logs one warning naming its key. End
// is safe to call more than once, on a nil holder, and concurrently with Do.
func (m *EvalOnce) End() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.ended = true
	m.cells = nil
	m.mu.Unlock()
}

// Ended reports whether End has run. A nil holder has not ended: it never held anything.
func (m *EvalOnce) Ended() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ended
}

type evalOnceKey struct{}

// WithEvalOnce returns ctx carrying a fresh, empty EvalOnce that replaces any outer one.
func WithEvalOnce(ctx context.Context) context.Context {
	return context.WithValue(ctx, evalOnceKey{}, &EvalOnce{})
}

// Evaluation binds one workspace and one snapshot for a sequence of SDK reads.
type Evaluation struct {
	workspace WorkspaceRepository
	once      EvalOnce
}

// NewEvaluation starts an independent evaluation for an initialized workspace.
func NewEvaluation(ctx context.Context) (*Evaluation, error) {
	if EvalOnceFromContext(ctx) != nil {
		return nil, errors.New("start a new evaluation from the request context")
	}
	ws := WorkspaceFromContext(ctx)
	if ws == nil {
		return nil, errors.New("an evaluation needs a workspace")
	}
	return &Evaluation{workspace: ws}, nil
}

// Bind carries the caller's deadline into the evaluation.
func (e *Evaluation) Bind(ctx context.Context) (context.Context, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if e == nil || e.workspace == nil || e.once.Ended() {
		return nil, errors.New("evaluation is closed")
	}
	if EvalOnceFromContext(ctx) != nil || WorkspaceFromContext(ctx) != nil {
		return nil, errors.New("pass an unbound request context to this evaluation")
	}
	return context.WithValue(WithWorkspace(ctx, e.workspace), evalOnceKey{}, &e.once), nil
}

// End releases cached values. An evaluation cannot be reopened.
func (e *Evaluation) End() { e.once.End() }

// EvalOnceFromContext returns the evaluation's holder, or nil when none was installed.
func EvalOnceFromContext(ctx context.Context) *EvalOnce {
	m, _ := ctx.Value(evalOnceKey{}).(*EvalOnce)
	return m
}
