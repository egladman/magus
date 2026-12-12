package guard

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

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/agent/model"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/graph/workspacegraph"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/log/attr"

	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
)

// EditGrader grades a Buzz fs write to a workspace file. It needs no open workspace, so
// it can grade the edit that lets a broken one open again.
type EditGrader struct {
	Root     string
	CacheDir string
	// Dependencies loads the rules, once per Judge.
	Dependencies func(context.Context) (Dependencies, error)
	// Workspace says which files are declared outputs. It is nil when the workspace did
	// not open, and LoadErr says why.
	Workspace types.WorkspaceRepository
	LoadErr   error
	// TempBase is the temp dir of the sandbox policy on ctx, nil when no sandbox applies.
	TempBase func(context.Context) string
}

// Judge is the grader as the fs writers consult it. The guard's own records are refused
// whatever the tree's state. The rest of the cache dir and the temp dirs are not graded.
// In a target run a declared output passes: the run makes it.
func (g EditGrader) Judge() std.EditJudge {
	var once sync.Once
	var deps Dependencies
	var depsErr error
	return std.EditJudge{
		Covers: func(ctx context.Context, path string) bool {
			_, ok := g.covered(ctx, path)
			return ok || g.holdsRecord(path)
		},
		Grade: func(ctx context.Context, path string, before, after []byte) error {
			if g.holdsRecord(path) {
				return fmt.Errorf("fs write %s: refused by the guard [%s]: %s", path, denyRuleCacheDirWrite, cacheDirDenial(path))
			}
			rel, ok := g.covered(ctx, path)
			if !ok {
				return fmt.Errorf("fs write %s: refused: it left the workspace while being judged", path)
			}
			once.Do(func() { deps, depsErr = g.Dependencies(ctx) })
			if depsErr != nil {
				return fmt.Errorf("fs write %s: refused: the guard rules that grade it did not load: %w", rel, depsErr)
			}
			rule, reason := g.grade(ctx, deps, rel, before, after)
			switch {
			case reason == "":
				return nil
			case rule == "":
				return fmt.Errorf("fs write %s: refused: %s", rel, reason)
			}
			return fmt.Errorf("fs write %s: refused by the guard [%s]: %s", rel, rule, reason)
		},
	}
}

// loadRepairKey marks a write EditGrader found to be of a file the failed load reads.
type loadRepairKey struct{}

// grade is GradeEdit, held to the files the load reads while the workspace does not load.
// Nothing can then say whether another file is a declared output.
func (g EditGrader) grade(ctx context.Context, deps Dependencies, rel string, before, after []byte) (rule, reason string) {
	o := EditGrade{DryRun: std.IsEditPreview(ctx), InRun: types.ActiveDispatchFromContext(ctx) != nil}
	failure := cmp.Or(g.LoadErr, deps.LoadFailure)
	var load *interp.LoadError
	switch {
	case g.Workspace != nil && (o.InRun || !errors.As(failure, &load)):
		return GradeEdit(ctx, deps, g.Workspace, rel, before, after, o)
	case failure == nil:
		return "", "its workspace is not open, so nothing says whether it is a declared output"
	case load == nil && !errors.As(failure, &load) || !loadReads(load, filepath.Join(g.Root, filepath.FromSlash(rel))):
		return "", fmt.Sprintf("this workspace does not load, so only the files its load reads can be written; fix this first, with splice: %s", loadFix(failure, g.Root))
	}
	ctx = context.WithValue(ctx, loadRepairKey{}, true)
	if g.Workspace != nil {
		return GradeEdit(ctx, deps, g.Workspace, rel, before, after, o)
	}
	v := judgeEdit(ctx, deps, g.Root, rel, before, after, o.DryRun)
	switch v.Decision {
	case "", verdict.Defer, verdict.Advise:
		return "", ""
	case verdict.Deny, verdict.Ask:
		return v.Rule, strings.TrimSpace(v.Reason)
	}
	return v.Rule, fmt.Sprintf("cannot grade edit: unknown decision %q", v.Decision)
}

// guardRecords are the entries of a cache dir the guard writes and then judges by.
var guardRecords = []string{policyMarkerFile, oldPolicyMarkerFile, settingsFile, oldSettingsFile, gateWaiversFileName, advisoryMarkerDirName, unfinishedDir}

// holdsRecord reports whether path is a guard record, lies in one, or is a directory below
// the workspace root that holds them. Case is ignored, since a filesystem may ignore it.
func (g EditGrader) holdsRecord(path string) bool {
	if g.CacheDir == "" {
		return false
	}
	base, cacheDir := canonicalPath(g.Root), canonicalPath(g.CacheDir)
	if _, ok := pathUnder(base, cacheDir); !ok {
		base = filepath.Dir(cacheDir)
	}
	names, ok := namesBelow(base, filepath.Clean(path))
	if !ok || len(names) == 0 {
		return false
	}
	return slices.ContainsFunc(guardRecords, func(record string) bool {
		held, ok := namesBelow(base, filepath.Join(cacheDir, record))
		n := min(len(held), len(names))
		return ok && slices.EqualFunc(held[:n], names[:n], strings.EqualFold)
	})
}

// namesBelow is the names that lead from dir to path. It compares dir as a file, so path
// may spell it another way. ok is false when path lies elsewhere.
func namesBelow(dir, path string) ([]string, bool) {
	want, err := os.Stat(dir)
	if err != nil {
		return nil, false
	}
	var names []string
	for at := path; ; at = filepath.Dir(at) {
		if info, err := os.Stat(at); err == nil && os.SameFile(info, want) {
			slices.Reverse(names)
			return names, true
		}
		if filepath.Dir(at) == at {
			return nil, false
		}
		names = append(names, filepath.Base(at))
	}
}

// covered is path, its symlinks resolved, as a slash path in the workspace. ok is false
// outside it and in the cache and temp dirs.
func (g EditGrader) covered(ctx context.Context, path string) (string, bool) {
	root, real := canonicalPath(g.Root), filepath.Clean(path)
	rel, ok := pathUnder(root, real)
	if !ok {
		names, below := namesBelow(root, real)
		if !below {
			return "", false
		}
		real = filepath.Join(append([]string{root}, names...)...)
		if rel, ok = pathUnder(root, real); !ok {
			return "", false
		}
	}
	ungraded := []string{g.CacheDir, os.TempDir()}
	if g.TempBase != nil {
		ungraded = append(ungraded, g.TempBase(ctx))
	}
	for _, dir := range ungraded {
		if dir == "" {
			continue
		}
		dir = canonicalPath(dir)
		// A temp dir holding the workspace would skip all of it.
		if _, holds := pathUnder(dir, root); holds {
			continue
		}
		if _, skipped := pathUnder(dir, real); skipped {
			return "", false
		}
	}
	return rel, true
}

// pathUnder is path as a slash path under dir. It compares names only, so a symlink being
// replaced is judged where it sits.
func pathUnder(dir, path string) (string, bool) {
	rel, err := filepath.Rel(dir, path)
	if err != nil || !filepath.IsLocal(rel) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// loadReads reports whether path is a file load read, or one a missing import names.
func loadReads(load *interp.LoadError, path string) bool {
	return slices.ContainsFunc(load.Files, func(f string) bool { return samePath(f, path) })
}

// loadFix is what to fix before the workspace at root loads, with its file and line when
// failure names them.
func loadFix(failure error, root string) string {
	var load *interp.LoadError
	if errors.As(failure, &load) {
		return load.Where(root)
	}
	first, _, _ := strings.Cut(failure.Error(), "\n")
	return first
}

// Dependencies hands the guard the workspace facts its rules cannot resolve for
// themselves: what NewDependencies builds from the CLI's workspace open, cache dir
// and loaded config, plus the graph and symbol index lookups and the model facts, which
// only the CLI holds.
//
// rootOverride is the --root the command loaded its workspace with, "" for the cwd. A rule
// asking for "the workspace" gets that one: resolving the cwd instead names a second
// workspace whenever the command ran with --root from inside another checkout.
func (e HookEnv) Dependencies(ctx context.Context, rootOverride string) Dependencies {
	deps, _ := e.LoadDependencies(ctx, rootOverride)
	return deps
}

// checkoutJudgeDeps drops deps' rules when binary is not root's ./magus.
// A delegate keeps them. Its caller picked it as the call's checkout
// binary, and root is only the hook's working directory.
func checkoutJudgeDeps(ctx context.Context, deps Dependencies, root, binary string) Dependencies {
	if delegatedBy(ctx) != "" {
		return deps
	}
	return ForeignJudgeDeps(deps, root, binary)
}

// LoadDependencies is Dependencies that also returns the rules it loaded, nil
// when none loaded, for a caller that must know which files they came from.
func (e HookEnv) LoadDependencies(ctx context.Context, rootOverride string) (Dependencies, *WorkspaceRules) {
	return e.loadDependenciesAt(ctx, rootOverride, CallAuthority{})
}

// loadDependenciesAt is LoadDependencies for a call whose authority
// resolved: its policy loads from the row's checkout at the row's revision.
func (e HookEnv) loadDependenciesAt(ctx context.Context, rootOverride string, authority CallAuthority) (Dependencies, *WorkspaceRules) {
	root, err := e.FindRoot(rootOverride)
	if err != nil {
		root = ""
	}
	policyRoot := root
	if authority.Checkout != "" {
		leased, err := e.FindRoot(authority.Checkout)
		if err != nil {
			slog.WarnContext(ctx, "the lease's checkout holds no workspace, so its call is judged by this checkout's policy",
				attr.Error(err), attr.Component("magus shell"))
		}
		policyRoot = cmp.Or(leased, root)
	}
	inspect := func(ctx context.Context, root string) (types.WorkspaceRepository, error) {
		return e.Inspect(ctx, rootOverride, root)
	}
	// An unresolvable path leaves the trail row without one; the version still records.
	binary, _ := e.BinaryPath()
	deps, rules := NewDependencies(ctx, Wiring{
		Root:                 policyRoot,
		Authority:            authority.Revision,
		Config:               e.Config,
		BinaryVersion:        e.Version,
		Binary:               binary,
		Inspect:              inspect,
		TargetPolicies:       e.targetPolicies(rootOverride, inspect),
		RecordTargetPolicies: e.recordTargetPolicies(rootOverride),
		CacheDir:             e.CacheDir(rootOverride),
		StoreDir:             e.storeDir(rootOverride),
		Trace:                e.Trace,
	})
	deps = checkoutJudgeDeps(ctx, deps, root, binary)
	// The rule cliOptions opens every workspace with.
	deps.TierRule = e.TierRule
	index := e.newLookups(rootOverride)
	deps.GraphStaleAdvice = index.staleGraphAdvice
	deps.SymbolDefined = index.symbolDefined
	deps.SymbolIDs = index.symbolIDs
	deps.SymbolSites = index.symbolSites
	deps.GraphIDs = index.graphIDs
	deps.IndexedIDs = index.indexedIDs
	cacheDir := deps.CacheDir
	deps.GraphMoved = func(ctx context.Context, root string) (string, bool) {
		if op := knowledge.ReadGuardOperation(ctx, root); op != "" {
			return knowledge.GuardCheckout{}.StaleAt(knowledge.GuardCheckout{Operation: op}), true
		}
		dir, err := cacheDir(root)
		if err != nil {
			return "", false
		}
		built, err := knowledge.ReadGuardIndexCheckout(dir, root)
		if err != nil {
			return "", false
		}
		return built.StaleAt(knowledge.GuardCheckout{}), false
	}
	deps.SymbolIndexBuilt = func(root string) bool {
		dir, err := cacheDir(root)
		if err != nil {
			return false
		}
		has, err := knowledge.GuardIndexHasSymbols(dir, root)
		return err == nil && has
	}
	// A hook reads the model facts install wrote beside its tool rows: loading the workspace
	// for them cost most of a judgment, and under load more than the hook's deadline. A
	// caller that is no hook names no tool rows and loads the workspace as before.
	if tools, hook := agent.ToolRowsFromContext(ctx); hook {
		facts, err := tools.Models()
		if err == nil {
			deps.ModelRows = func() []model.Row { return facts.Rows }
			deps.ModelTiers = func() *tier.Set { return facts.Tiers }
			return deps, rules
		}
		slog.WarnContext(ctx, "the guard loads the whole workspace for its model rows and tiers, which can miss the hook's deadline",
			attr.Error(err), attr.Notice(""), attr.Component("magus shell"))
	}
	deps.ModelRows = e.modelRows(ctx, rootOverride)
	deps.ModelTiers = e.modelTiers(ctx, rootOverride)
	return deps, rules
}

// targetPolicies answers what the workspace at root, "" for the one found from
// rootOverride, declares as target policy from the knowledge store's record of it (see
// workspacegraph.RecordedTargetPolicies). Each call holds a lazy workspace of its own, whose one walk of
// the tree is taken now: a daemon grading checks keeps these dependencies for hours, and
// a walk kept from an earlier call would vouch for a record the tree has since moved past.
// The record is read without opening the workspace; open is there only because a lazy
// workspace must say how it would be opened.
func (e HookEnv) targetPolicies(rootOverride string, inspect func(context.Context, string) (types.WorkspaceRepository, error)) func(context.Context, string) (types.TargetPolicyIndex, bool) {
	return func(ctx context.Context, root string) (types.TargetPolicyIndex, bool) {
		if e.LazyWorkspace == nil {
			return types.TargetPolicyIndex{}, false
		}
		ask := root
		if root == "" {
			found, err := workspace.FindRoot(rootOverride)
			if err != nil {
				return types.TargetPolicyIndex{}, false
			}
			root = found
		}
		lw := e.LazyWorkspace(root, func(ctx context.Context) (types.WorkspaceRepository, error) {
			return inspect(ctx, ask)
		})
		return workspacegraph.RecordedTargetPolicies(ctx, lw, e.Config)
	}
}

// recordTargetPolicies records what ws, opened for root, declares as
// target policy, so the next judgment answers from targetPolicies.
func (e HookEnv) recordTargetPolicies(rootOverride string) func(context.Context, string, types.WorkspaceRepository) error {
	return func(ctx context.Context, root string, ws types.WorkspaceRepository) error {
		if e.LazyWorkspace == nil {
			return errors.New("the hook has no way to stand in a lazy workspace, so the target policies were not recorded")
		}
		if root == "" {
			found, err := workspace.FindRoot(rootOverride)
			if err != nil {
				return err
			}
			root = found
		}
		lw := e.LazyWorkspace(root, func(context.Context) (types.WorkspaceRepository, error) {
			return ws, nil
		})
		return workspacegraph.RecordTargetPolicies(ctx, lw, e.Config)
	}
}

// LoadRules loads the guard rules of the workspace found from rootOverride (the cwd's
// when it is "") from its root magusfile alone, nil with the reason when that file does not load, and nil with no
// error outside any workspace. Unloadable is not fatal for the reason
// LoadWorkspaceShellRules gives: a magusfile typo must not take down every hook.
//
// Not the full workspace load: that opens every project and costs an order of magnitude
// more, on every agent tool call, for facts no guard rule reads. The rules that do need
// the workspace open it through Dependencies.Inspect, and only when they apply.
func (e HookEnv) LoadRules(ctx context.Context, rootOverride string) (*WorkspaceRules, error) {
	root, err := e.FindRoot(rootOverride)
	if err != nil {
		return nil, nil //nolint:nilnil,nilerr // outside a workspace there are no rules and nothing failed
	}
	return LoadWorkspaceRules(ctx, root, types.VCSOptions{
		Enabled: e.Config.VCS.Enabled, Name: e.Config.VCS.Name, BaseRef: e.Config.VCS.BaseRef,
	})
}

// LoadWorkspaceShellRules returns additive rules the root magusfile of the workspace found
// from rootOverride declared via magus\guard.shell, and the last non-empty dialect among
// them for outer parse. Missing or unloadable is empty so a magusfile typo cannot take
// down every shell hook (built-ins still apply).
func (e HookEnv) LoadWorkspaceShellRules(ctx context.Context, rootOverride string) ([]WorkspaceShellRule, Dialect) {
	rules, _ := e.LoadRules(ctx, rootOverride)
	if rules == nil {
		return nil, ""
	}
	return rules.ShellRules()
}
