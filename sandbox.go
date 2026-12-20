package magus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"sync"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/contract"
	"github.com/egladman/magus/internal/guard"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/observability"
	"github.com/egladman/magus/internal/proc/spawn"
	"github.com/egladman/magus/internal/sandbox"
	scissors "github.com/egladman/magus/libs/safetyscissors/sandbox"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/project"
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
func (m *Magus) jobPlace() jobs.Location {
	stateBase, _ := xdg.StateDir()
	return jobs.Location{CacheDir: m.CacheDir(), StateBase: stateBase, Root: m.ws.Root, Skew: contract.RefuseSkew}
}

// JobPlace gives std the same checkout record and write fence as the sandbox.
func (w internals) JobPlace() jobs.Location { return w.jobPlace() }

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
	p, err := sandbox.FromConfig(m.ws.Root, loc.CacheDir, storeDir, cfg, spell.Sandboxes(loaded), m.serviceSpells(loaded), sandbox.WithConfiner(kernel))
	if err != nil {
		return ctx, err
	}
	lease, from := jobs.RunLease(ctx, loc)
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
func (m *Magus) resolvedSpells() []*spell.Spell {
	var resolved []*spell.Spell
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
func (m *Magus) TargetSandboxes() map[string]spell.Sandbox {
	out := map[string]spell.Sandbox{}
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
func (m *Magus) serviceSpells(loaded []*spell.Spell) []string {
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

// editJudge grades a Buzz fs write as this workspace's hook would the same edit.
func (m *Magus) editJudge() std.EditJudge {
	return guard.EditGrader{
		Root: m.Root(), CacheDir: m.CacheDir(), Dependencies: m.guardDependencies, Workspace: m,
		TempBase: func(ctx context.Context) string { return sandbox.PolicyFromContext(ctx).TempBase() },
	}.Judge()
}
