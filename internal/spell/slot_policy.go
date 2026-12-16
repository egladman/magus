package spell

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"

	"github.com/egladman/magus/internal/interp/bindings/gen/decode"
	"github.com/egladman/magus/internal/parsecache"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/result"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/types"
)

// slotTypesSource declares SlotHistory, SlotMeasures and SlotClaim in magus/spell, so a
// spell's policy names the types a magusfile's names as magus\SlotMeasures. It is cut
// from the magus declarations, which carry the generated mirrors, rather than generated
// a second time.
var slotTypesSource = magusObjects("SlotHistory", "SlotMeasures", "SlotClaim")

// magusObjects returns the declaration of each named magus object, in the order given.
// A name the declarations lack is left out, and a spell that names it fails its check.
func magusObjects(names ...string) string {
	decls, _ := ModuleDecls("magus")
	var out []string
	for _, name := range names {
		start := strings.Index(decls, fmt.Sprintf("export object %s {\n", name))
		if start < 0 {
			continue
		}
		end := strings.Index(decls[start:], "\n}\n")
		if end < 0 {
			continue
		}
		out = append(out, decls[start:start+end+len("\n}\n")])
	}
	return strings.Join(out, "\n")
}

// PolicyModule finds the module that defines fn, the named top-level fun src returns as
// a slot policy. own reports that src defines it; otherwise module is the local import
// path src reaches it through. A fun from a non-local import is refused: only a module
// beside src can be read to load the policy alone.
func PolicyModule(src, fn string) (module string, own bool, err error) {
	if fn == "" {
		return "", false, errors.New("slot policy is an anonymous fun: return a named top-level fun, which loads apart from its caller")
	}
	prog, err := parsecache.Shared().ParseEmbedded(src)
	if err != nil {
		return "", false, err
	}
	var found []string
	for _, stmt := range prog.Stmts {
		switch s := stmt.(type) {
		case *ast.FunDecl:
			if s.Name == fn {
				return "", true, nil
			}
		case *ast.ImportStmt:
			if importsName(src, s, fn) {
				found = append(found, s.Path)
			}
		}
	}
	switch {
	case len(found) == 0:
		return "", false, fmt.Errorf("slot policy %s: neither defined here nor reached through a named import", fn)
	case len(found) > 1:
		return "", false, fmt.Errorf("slot policy %s: reached through %d imports (%s), so name it through one", fn, len(found), strings.Join(found, ", "))
	case !strings.HasPrefix(found[0], "./") && !strings.HasPrefix(found[0], "../"):
		return "", false, fmt.Errorf("slot policy %s: defined in %q, which is not a local module beside this one", fn, found[0])
	}
	return found[0], false, nil
}

// slotPolicySource locates policy, the fun a spell's mgs_getSlotPolicy returned, from the
// spell's own source.
func slotPolicySource(src string, policy vm.Value) (*spell.SlotPolicySource, error) {
	name := policy.FunName()
	module, own, err := PolicyModule(src, name)
	if err != nil {
		return nil, err
	}
	if own {
		return &spell.SlotPolicySource{Func: name, Source: src}, nil
	}
	return &spell.SlotPolicySource{Func: name, Module: module}, nil
}

// importsName reports whether src names fn through imp: as `<bound>\fn`, or by a
// selective import of fn.
func importsName(src string, imp *ast.ImportStmt, fn string) bool {
	for _, only := range imp.Only {
		if only == fn {
			return true
		}
	}
	bound := imp.Alias
	if bound == "" {
		bound = path.Base(imp.Path)
	}
	return bound != "_" && strings.Contains(src, fmt.Sprintf(`%s\%s`, bound, fn))
}

// LoadSlotPolicy runs module in a session offering only magus, magus/spell and result,
// and returns its top-level fun fn. A host import is MGS1082. label names the module in
// errors. The returned policy keeps the session, serializes its calls and validates
// each answer (MGS1081).
func LoadSlotPolicy(ctx context.Context, label, module, fn string) (types.SlotPolicy, error) {
	prelude, err := result.Prelude()
	if err != nil {
		return nil, err
	}
	sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithoutFileImports(), buzz.WithParseCache(parsecache.Shared()), buzz.WithPrelude(prelude))
	sess.SetModuleDecls(SpellModulePath, SpellModuleSource)
	sess.SetModuleDecls(result.ModulePath, result.Source)
	sess.SetNativeModule("magus", vm.NewMap())
	if err := DeclareMagusTypes(sess, func(string) bool { return false }); err != nil {
		return nil, errors.Join(err, sess.Close())
	}
	var unresolved string
	sess.SetModuleResolver(func(importPath string) (vm.Value, bool) {
		if unresolved == "" {
			unresolved = importPath
		}
		return vm.Null, false
	})
	if err := sess.Exec(ctx, module); err != nil {
		return nil, errors.Join(policyLoadError(label, fn, unresolved, err), sess.Close())
	}
	policy := sess.GetGlobal(fn)
	if !policy.IsFun() {
		return nil, errors.Join(fmt.Errorf("slot policy %s: %s defines no top-level fun %s", fn, label, fn), sess.Close())
	}
	var mu sync.Mutex
	return func(ctx context.Context, m types.SlotMeasures) (types.SlotClaim, error) {
		mu.Lock()
		defer mu.Unlock()
		answer, err := sess.CallValue(ctx, policy, []vm.Value{slotMeasuresValue(m)})
		if err != nil {
			return types.SlotClaim{}, fmt.Errorf("slot policy %s in %s: %w", fn, label, err)
		}
		claim, err := decode.DecodeSlotClaim(answer)
		if err != nil {
			return types.SlotClaim{}, fmt.Errorf("slot policy %s in %s: %w", fn, label, err)
		}
		if err := claim.Validate(); err != nil {
			return types.SlotClaim{}, fmt.Errorf("slot policy %s in %s: %w", fn, label, err)
		}
		return claim, nil
	}, nil
}

// policyLoadError names why a policy's module would not run. A local import is refused
// apart from a host module: the session reads no file, but a local module is not a host.
func policyLoadError(label, fn, unresolved string, err error) error {
	switch {
	case unresolved == "" || !errors.Is(err, buzz.UnresolvedImport):
		return fmt.Errorf("slot policy %s in %s: %w", fn, label, err)
	case strings.HasPrefix(unresolved, "."):
		return fmt.Errorf("slot policy %s in %s: imports %q, but a policy's module imports only magus, magus/spell and result: %w", fn, label, unresolved, err)
	}
	return types.WrapDiagnostic(types.SlotPolicyImportsHostModule, err,
		"slot policy %s in %s: imports host module %q: import only magus, magus/spell and result", fn, label, unresolved)
}

// slotMeasuresValue is m as the record a policy reads. It mirrors bindgen's generated
// ObjectSlotMeasures, which this package cannot import: bindgen reaches std, whose tests
// import this package.
func slotMeasuresValue(m types.SlotMeasures) vm.Value {
	ops := make([]vm.Value, len(m.Ops))
	for i, op := range m.Ops {
		ops[i] = vm.StringValue(op)
	}
	history := vm.NewMap()
	history.MapSet("runs", vm.IntValue(int64(m.History.Runs)))
	history.MapSet("p75CPUPerWall", vm.FloatValue(m.History.P75CPUPerWall))
	history.MapSet("saturated", vm.BoolValue(m.History.Saturated))
	history.MapSet("lastGrant", vm.IntValue(int64(m.History.LastGrant)))
	out := vm.NewMap()
	out.MapSet("cores", vm.IntValue(int64(m.Cores)))
	out.MapSet("budgetSlots", vm.IntValue(int64(m.BudgetSlots)))
	out.MapSet("declaredSlots", vm.IntValue(int64(m.DeclaredSlots)))
	out.MapSet("target", vm.StringValue(m.Target))
	out.MapSet("op", vm.StringValue(m.Op))
	out.MapSet("ops", vm.ListValue(ops))
	out.MapSet("history", history)
	return out
}
