package bindings

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/spell"
	"github.com/egladman/magus/internal/workspace"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/types"
)

// slotPolicyMember is the root magusfile's declaration of the workspace slot policy.
const slotPolicyMember = `magus\slotPolicy`

// registerSlotPolicy binds magus\slotPolicy onto magus, once per workspace, in the root
// magusfile. Its module loads at the call, so a host import fails the load (MGS1082).
// Only a parse-mode load stores it on the root project.
func registerSlotPolicy(ctx context.Context, obs buzz.DirectObserver, magus vm.Value, parseMode bool) {
	// Per session, as registerFunctionRule counts.
	registered := false
	magus.MapSet("slotPolicy", directVal(obs, "magus.slotPolicy", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) != 1 || !args[0].IsFun() {
			return vm.Null, fmt.Errorf("%s: expected one fun(m: SlotMeasures) > SlotClaim", slotPolicyMember)
		}
		if path, ok := interp.ProjectPathFromContext(ctx); ok && path != "" && path != "." {
			return vm.Null, fmt.Errorf("%s: called from the magusfile of %s: declare it in the root magusfile, where the workspace's policy is decided", slotPolicyMember, path)
		}
		reg := workspace.WorkspaceRegistryFromContext(ctx)
		if reg == nil {
			return vm.Null, magusfileOnlyError(slotPolicyMember)
		}
		if registered {
			return vm.Null, fmt.Errorf("%s: already declared in this magusfile, and a workspace has one, so fold the second into the first", slotPolicyMember)
		}
		registered = true
		policy, err := magusfileSlotPolicy(ctx, args[0])
		if err != nil {
			return vm.Null, fmt.Errorf("%s: %w", slotPolicyMember, err)
		}
		if parseMode {
			reg.RegisterProject(".", func(p *types.Project) error {
				p.WorkspaceSlotPolicy = policy
				return nil
			})
		}
		return vm.Null, nil
	}))
}

// withSlotPolicy is the project's slotPolicy option: the policy that answers each op its
// targets reach ahead of the op's spell. Its module loads here, as magus\slotPolicy's does.
func withSlotPolicy(ctx context.Context, v vm.Value) (workspace.ProjectOption, error) {
	if !v.IsFun() {
		return nil, fmt.Errorf(`magus.project: "slotPolicy" takes a fun(m: SlotMeasures) > SlotClaim, got a %s`, v.Kind())
	}
	policy, err := magusfileSlotPolicy(ctx, v)
	if err != nil {
		return nil, fmt.Errorf(`magus.project: "slotPolicy": %w`, err)
	}
	return func(p *types.Project) error {
		p.SlotPolicy = policy
		return nil
	}, nil
}

// magusfileSlotPolicy loads fn, a policy the loading magusfile names, from the local
// module that defines it. A policy the magusfile defines itself is MGS1082: the
// magusfile imports host modules, and the whole module a policy lives in imports none.
func magusfileSlotPolicy(ctx context.Context, fn vm.Value) (types.SlotPolicy, error) {
	src := interp.SourceFromContext(ctx)
	if src == nil || len(src.Files) == 0 {
		return nil, errors.New("no magusfile source on the load, so the policy's module cannot be found")
	}
	name := fn.FunName()
	var errs []error
	for _, file := range src.Files {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		module, own, err := spell.PolicyModule(string(data), name)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", relToSource(src.Dir, file), err))
			continue
		}
		if own {
			return nil, types.DiagnosticErrorf(types.SlotPolicyImportsHostModule,
				"slot policy %s is defined in magusfile %s: move it to a module that imports only magus", name, relToSource(src.Dir, file))
		}
		path := filepath.Join(filepath.Dir(file), filepath.FromSlash(module)+".buzz")
		body, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("slot policy %s: %w", name, err)
		}
		return loadSlotPolicyOnce(ctx, relToSource(src.Dir, path), string(body), name)
	}
	return nil, errors.Join(errs...)
}

// relToSource names path from dir, the loading magusfile's directory, or whole when it
// lies outside it.
func relToSource(dir, path string) string {
	if rel, err := filepath.Rel(dir, path); err == nil {
		return filepath.ToSlash(rel)
	}
	return path
}

// slotPolicies holds each policy loaded in this process, keyed by its module, source and
// name. A run reloads every magusfile per target, and a policy's session is costly.
var slotPolicies sync.Map

type loadedSlotPolicy struct {
	policy types.SlotPolicy
	err    error
}

// loadSlotPolicyOnce is spell.LoadSlotPolicy, once per module, source and name. The
// session outlives the load that asked, so it takes no cancellation from ctx.
func loadSlotPolicyOnce(ctx context.Context, label, module, fn string) (types.SlotPolicy, error) {
	key := strings.Join([]string{label, fn, module}, "\x00")
	if v, ok := slotPolicies.Load(key); ok {
		if l, isLoaded := v.(loadedSlotPolicy); isLoaded {
			return l.policy, l.err
		}
	}
	policy, err := spell.LoadSlotPolicy(context.WithoutCancel(ctx), label, module, fn)
	slotPolicies.Store(key, loadedSlotPolicy{policy: policy, err: err})
	return policy, err
}
