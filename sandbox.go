package magus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/contract"
	"github.com/egladman/magus/internal/guard"
	"github.com/egladman/magus/internal/job"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/observability"
	"github.com/egladman/magus/internal/proc/spawn"
	"github.com/egladman/magus/internal/sandbox"
	scissors "github.com/egladman/magus/libs/safetyscissors/sandbox"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/spells"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
)

// MaybeLaunchSandbox returns at once unless this process was started as the launcher
// of a sandboxed child; then it confines itself and execs that child, never returning.
//
// On Linux, magus confines each process a sandboxed run starts by re-executing the
// running binary as that launcher. A program that runs magus targets with the sandbox
// on must therefore call this first in main, before any configuration, logging or
// connection is set up, or its children start it again in their place.
func MaybeLaunchSandbox() { sandbox.MaybeLaunch() }

// jobPlace places this workspace's job store and checkout record. A user state dir that
// will not resolve is left empty: the store reports it, which the sandbox meets by
// failing open with a warning, and the checkout reads as having no record.
func (m *Magus) jobPlace() job.Location {
	stateBase, _ := xdg.StateDir()
	return job.Location{CacheDir: m.CacheDir(), StateBase: stateBase, Root: m.ws.Root, Skew: contract.RefuseSkew}
}

// SandboxMode is the sandbox mode this workspace's runs are confined under.
func (m *Magus) SandboxMode() types.SandboxMode { return m.cfg.Sandbox.Mode.Resolved() }

// ApplySandbox attaches this workspace's sandbox policy to ctx, or returns ctx unchanged
// when its sandbox mode is off. Any other mode either attaches a policy or returns an
// error: it never runs unconfined. Callers outside a target run (a `magus buzz` script)
// go through here so a script and a target are confined by the same policy; Run calls it
// too, so there is one condition rather than a copy per entry point. The write grant is
// narrowed to the acting lease's row, resolved by job.ActingLease in the order the guard
// hook resolves it. In every mode it installs the edit judge the fs writers consult.
//
// Nothing here confines this process: the policy's children are confined as each
// starts (see sandbox.Command). Required mode is refused (MGS2012) here rather than at
// the first child when the kernel cannot confine them, and best-effort without the
// kernel layer says so once (MGS2005).
func (m *Magus) ApplySandbox(ctx context.Context) (context.Context, error) {
	mode := m.cfg.Sandbox.Mode
	if !mode.Enabled() {
		return m.withHostState(ctx), nil
	}
	loc := m.jobPlace()
	// Every spell the workspace loaded, so a script, a magusfile body and a nested magus
	// get every toolchain's grants; runTarget narrows a spell op's child to its project's.
	// A service spell's grants are kept for its own ops alone (sandbox.ForProvider).
	loaded := project.DefaultSpellRegistry().All()
	storeDir, err := config.StoreDir(m.ws.Root, m.cfg)
	if err != nil {
		return ctx, err
	}
	// Every other listed workspace is readable, never its own sandbox allows.
	cfg := m.cfg.Sandbox
	cfg.Allow = append(slices.Clone(cfg.Allow), sandbox.WorkspaceAllows(m.ws.Workspaces)...)
	kernel := sandbox.Kernel{}
	p, err := sandbox.FromConfig(m.ws.Root, loc.CacheDir, storeDir, cfg, spells.Sandboxes(loaded), m.serviceSpells(loaded), sandbox.WithConfiner(kernel))
	if err != nil {
		return ctx, err
	}
	lease, from := job.RunLease(ctx, loc)
	if p, err = sandbox.NarrowToLease(ctx, p, loc, lease, from, m.productPaths()...); err != nil {
		return ctx, err
	}
	// Held back for magus\cmd's nested magus, which runs targets.
	p = p.WithNestedTargets(m.TargetSandboxes())
	confines, err := p.KernelConfines()
	if err != nil {
		return ctx, err
	}
	if !confines {
		warnKernelUnavailable(ctx)
	} else if _, why := kernel.Supported(ctx); why != nil {
		warnKernelPartial(ctx, why)
	}
	// The binding checks sit below observability in the import graph, so the live
	// provider reaches them as a recorder on the same ctx that carries the policy.
	if prov := observability.FromContext(ctx); prov != nil {
		ctx = sandbox.WithMetrics(ctx, prov)
		recordRules(ctx, prov, p)
	}
	return m.withHostState(sandbox.WithPolicy(ctx, p)), nil
}

// withHostState installs what host modules read from the workspace beside the sandbox
// policy: the edit judge the fs writers consult and the resolved spells' languages.
func (m *Magus) withHostState(ctx context.Context) context.Context {
	return std.WithLanguages(std.WithEditJudge(ctx, m.editJudge()), m.resolvedSpells())
}

// resolvedSpells is every project's resolved spells, in project order.
func (m *Magus) resolvedSpells() []*spells.Spell {
	var resolved []*spells.Spell
	for _, p := range m.All() {
		resolved = append(resolved, p.ResolvedSpells...)
	}
	return resolved
}

// productPaths is every product path a target declares, sorted and unique.
func (m *Magus) productPaths() []string {
	var out []string
	for _, p := range m.All() {
		for _, pol := range p.TargetPolicies {
			if pol.Product != "" {
				out = append(out, pol.Product)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// TargetSandboxes is each target's own sandbox declaration,
// keyed project:target, for the targets that declare one.
func (m *Magus) TargetSandboxes() map[string]spells.Sandbox {
	out := map[string]spells.Sandbox{}
	for _, p := range m.All() {
		for name, pol := range p.TargetPolicies {
			if pol.Sandbox != nil {
				out[fmt.Sprintf("%s:%s", p.Path, name)] = *pol.Sandbox
			}
		}
	}
	return out
}

// serviceSpells names the loaded spells that serve magus rather than a target: the
// remote cache backend, and any spell contributing no op a target composes, such as a CI
// or secret provider. Such a spell's sandbox declaration exists for its own handler ops,
// so it must not become a grant every script and step receives: the GitHub Actions
// spell's cache write token would otherwise reach every target it caches for.
func (m *Magus) serviceSpells(loaded []*spells.Spell) []string {
	var names []string
	if name := m.choices.RemoteBackend; name != "" {
		names = append(names, name)
	}
	for _, s := range loaded {
		if len(s.Targets()) == 0 {
			names = append(names, s.Name())
		}
	}
	return names
}

// warnedKernelUnavailable keeps MGS2005 to one line per process.
var warnedKernelUnavailable sync.Once

// warnKernelUnavailable logs MGS2005 for a best-effort sandbox on a host without its
// kernel layer. A nested magus says nothing: the invocation that started it already did,
// and a line per nested run would teach a reader to skip it.
func warnKernelUnavailable(ctx context.Context) {
	if spawn.CurrentLevel() > 0 {
		return
	}
	warnedKernelUnavailable.Do(func() {
		layer := kernelLayer(runtime.GOOS)
		level, err := scissors.Probe()
		reason := fmt.Sprintf("%s reports level %d", layer, level)
		if err != nil {
			reason = err.Error()
		}
		slog.WarnContext(ctx, types.FormatDiagnostic(types.SandboxUnsupported,
			layer+" unavailable; children run under magus's binding checks and env allowlist only"),
			slog.String("reason", reason), attr.Unchecked())
	})
}

// warnedKernelPartial keeps the partial-confinement warning to one line per process.
var warnedKernelPartial sync.Once

// warnKernelPartial says once that a best-effort sandbox confines children without
// upholding every rule, naming what the kernel lacks. A nested magus says nothing, as
// for MGS2005.
func warnKernelPartial(ctx context.Context, why error) {
	var partial *sandbox.PartialError
	if spawn.CurrentLevel() > 0 || !errors.As(why, &partial) {
		return
	}
	warnedKernelPartial.Do(func() {
		slog.WarnContext(ctx, kernelLayer(runtime.GOOS)+" confines children partially",
			slog.String("missing", partial.Missing), attr.Unchecked())
	})
}

// kernelLayer names the kernel sandbox that confines children on goos.
func kernelLayer(goos string) string {
	switch goos {
	case "linux":
		return "kernel sandbox (landlock)"
	case "darwin":
		return "kernel sandbox (Seatbelt)"
	}
	return "kernel sandbox"
}

// recordRules reports the grants p hands its Confiner under the workspace scope.
func recordRules(ctx context.Context, prov observability.SandboxRecorder, p *sandbox.Policy) {
	rules := p.Rules()
	prov.RecordSandboxRules(ctx, observability.SandboxRules{
		Access: map[filesystem.Access]int64{
			filesystem.Read:  int64(len(rules.Read)),
			filesystem.Write: int64(len(rules.Write)),
			filesystem.Exec:  int64(len(rules.Exec)),
		},
		EnvExact: int64(len(p.Env.Names)),
		EnvGlob:  int64(len(p.Env.Prefixes)),
		Scope:    "workspace",
	})
}

// editJudge grades a Buzz fs write to an existing workspace file
// with guard.GradeEdit, the grader `refs --rename` uses.
// The cache and temp dirs are not graded.
// In a target run a declared output passes: the run makes it.
func (m *Magus) editJudge() std.EditJudge {
	root := canonical(m.Root())
	rel := func(ctx context.Context, path string) (string, bool) {
<<<<<<< 2b20c4a52
		real := filepath.Clean(path)
=======
		real := std.GradedPath(ctx, path)
>>>>>>> 6746601c0
		if real == "" || !within(root, real) {
			return "", false
		}
		for _, dir := range []string{m.CacheDir(), os.TempDir(), sandbox.PolicyFromContext(ctx).TempBase()} {
			// A temp dir holding the workspace would skip all of it.
			if d := canonical(dir); d != "" && !within(d, root) && within(d, real) {
				return "", false
			}
		}
		r, err := filepath.Rel(root, real)
		return filepath.ToSlash(r), err == nil
	}
	var once sync.Once
	var deps guard.Dependencies
	var depsErr error
	return std.EditJudge{
		Covers: func(ctx context.Context, path string) bool {
			_, ok := rel(ctx, path)
			return ok
		},
		Grade: func(ctx context.Context, path string, before, after []byte) error {
			r, ok := rel(ctx, path)
			if !ok {
				return fmt.Errorf("fs write %s: refused: it left the workspace while being judged", path)
			}
			once.Do(func() { deps, depsErr = m.guardDependencies(ctx) })
			if depsErr != nil {
				return fmt.Errorf("fs write %s: refused: the guard rules that grade it did not load: %w", r, depsErr)
			}
			inRun := types.ActiveDispatchFromContext(ctx) != nil
			rule, reason := guard.GradeEdit(ctx, deps, m, r, before, after, guard.EditGrade{InRun: inRun, Splice: std.GradingSplice(ctx), Buzz: true})
			switch {
			case reason == "":
				return nil
			case rule == "":
				return fmt.Errorf("fs write %s: refused: %s", r, reason)
			}
			return fmt.Errorf("fs write %s: refused by the guard [%s]: %s", r, rule, reason)
		},
	}
}

// canonical is path absolute with symlinks resolved, "" when unresolvable.
func canonical(path string) string {
	if path == "" {
		return ""
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	abs, err := filepath.Abs(real)
	if err != nil {
		return ""
	}
	return abs
}

// within reports whether path is dir or lies under it.
func within(dir, path string) bool {
	r, err := filepath.Rel(dir, path)
	return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
}
