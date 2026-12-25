package bindings

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/agent/model"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/interp/bindings/ffi"
	"github.com/egladman/magus/internal/interp/bindings/gen/bridge"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/parsecache"
	"github.com/egladman/magus/internal/workspace"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
)

const (
	modelTiersMember = `magus\modelTiers`
	modelTierMember  = `magus\modelTier`

	tierEnumGlobal   = "__magusModelTierEnum"
	skillVariantEnum = "SkillVariant"
)

// defaultModelTiersSource makes the call a magusfile makes, so the shipped declaration
// and a copy of it are checked alike.
const defaultModelTiersSource = `import "magus/modeltiers" as modeltiers;
declareDefault(modeltiers\ModelTier, modeltiers\defaultTier, modeltiers\bounds, modeltiers\skills);
`

// registerModelTiers binds magus\modelTiers onto magus:
//
//	final cc = magus\harness.provider(claudecode);
//	magus\modelTiers(ModelTier, default: ModelTier.bounded,
//	    hosts: {cc: claudeModel}, bounds: bounds, skills: skills);
//
// The functions run here, once per case, and are not kept. Every misdeclaration is
// MGS1052, so a declaration that failed to register cannot leave a workspace that reads
// as tiered. magus\modelTiers(null) turns tiers off; with no call the workspace gets
// the shipped magus/modeltiers declaration, built when a fork first asks for it.
// Nothing declared here selects a model at run time.
func registerModelTiers(ctx context.Context, sess *buzz.Session, obs buzz.DirectObserver, magus vm.Value) {
	// A load that holds no tiers, as the guard's, still checks a declaration.
	tiers := model.TierStateFromContext(ctx)
	if reg := workspace.WorkspaceRegistryFromContext(ctx); reg != nil && tiers != nil {
		// The context outlives the load that built it: a fork asks long after.
		defaultCtx := context.WithoutCancel(ctx)
		tiers.SetDefault(func() (*tier.Set, error) { return defaultModelTierSet(defaultCtx, reg.Harnesses()) })
	}
	// Per session, not per registry, as registerFunctionRule counts.
	registered := false
	magus.MapSet("modelTiers", directVal(obs, "magus.modelTiers", func(callCtx context.Context, args []vm.Value) (vm.Value, error) {
		reg, err := modelTierCallSite(ctx, modelTiersMember, "the tiers the workspace's jobs run at")
		if err != nil {
			return vm.Null, err
		}
		if registered {
			return vm.Null, modelTierUnusable(modelTiersMember,
				"already declared in this magusfile, and a workspace has one declaration; fold the second one into the first")
		}
		registered = true
		arg := func(i int) vm.Value {
			if i < len(args) {
				return args[i]
			}
			return vm.Null
		}
		var set *tier.Set
		if arg(0).IsNull() {
			for i := 1; i < 5; i++ {
				if !arg(i).IsNull() {
					return vm.Null, modelTierUnusable(modelTiersMember,
						"null turns model tiers off and takes no other argument, got %s as argument %d", arg(i).Kind(), i+1)
				}
			}
		} else if set, err = declaredModelTierSet(ctx, callCtx, sess, reg, arg); err != nil {
			return vm.Null, err
		}
		if tiers != nil {
			tiers.Declare(set)
		}
		return vm.Null, nil
	}))
}

// declaredModelTierSet checks the magus\modelTiers arguments in callCtx against
// the harnesses reg wired.
func declaredModelTierSet(ctx, callCtx context.Context, sess *buzz.Session, reg *workspace.WorkspaceRegistry, arg func(int) vm.Value) (*tier.Set, error) {
	decl, err := declareModelTiers(callCtx, sess, arg(0), arg(1), arg(2), arg(3), arg(4))
	if err != nil {
		return nil, err
	}
	decl.Site = modelTierSite(ctx)
	if err := checkWiredHarnesses(decl, reg.Harnesses()); err != nil {
		return nil, err
	}
	set, err := tier.NewSet(decl)
	if err != nil {
		return nil, modelTierUnusable(modelTiersMember, "%v", err)
	}
	return set, nil
}

// registerModelTierMatrix binds magus\modelTier onto magus:
//
//	magus\modelTier(fun(req: ModelTierRequest) > Choice? { ... });
//
// A fork calls the function once when the row names neither a tier nor a model; null
// leaves the declared default to decide. The function is kept, not called, here, and only
// by a parse-mode load.
func registerModelTierMatrix(ctx context.Context, rules *retainedRules, obs buzz.DirectObserver, magus vm.Value) {
	registered := false
	magus.MapSet("modelTier", directVal(obs, "magus.modelTier", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		reg, err := modelTierCallSite(ctx, modelTierMember, "the tier a job is assigned")
		if err != nil {
			return vm.Null, err
		}
		if len(args) != 1 || !args[0].IsFun() {
			return vm.Null, modelTierUnusable(modelTierMember,
				"expected one function, fun(req: ModelTierRequest) > any")
		}
		if registered {
			return vm.Null, modelTierUnusable(modelTierMember,
				"already registered in this magusfile, and a workspace has one matrix; fold the second one into the first")
		}
		registered = true
		if rules == nil {
			if reg.ModelTierMatrix() == nil {
				return vm.Null, modelTierUnusable(modelTierMember,
					"registered while a target runs and not when the workspace loaded; register it at the top of the root magusfile")
			}
			return vm.Null, nil
		}
		rules.keep(reg, args[0])
		reg.SetModelTierMatrix(buzzModelTierMatrix(rules, model.TierStateFromContext(ctx), args[0], modelTierSite(ctx)))
		return vm.Null, nil
	}))
}

func modelTierCallSite(ctx context.Context, member, declares string) (*workspace.WorkspaceRegistry, error) {
	if path, ok := interp.ProjectPathFromContext(ctx); ok && path != "" && path != "." {
		return nil, modelTierUnusable(member,
			"called from the magusfile of %s; declare it in the root magusfile, where %s is decided for the whole workspace", path, declares)
	}
	reg := workspace.WorkspaceRegistryFromContext(ctx)
	if reg == nil {
		return nil, magusfileOnlyError(member)
	}
	return reg, nil
}

func modelTierUnusable(member, format string, args ...any) error {
	return types.DiagnosticErrorf(types.ModelTierDeclarationUnusable, "%s: %s", member, fmt.Sprintf(format, args...))
}

// modelTierSite is the magusfile alone: a host call is not told its line.
func modelTierSite(ctx context.Context) string {
	if src := interp.SourceFromContext(ctx); src != nil && len(src.Files) > 0 {
		return filepath.Base(src.Files[0])
	}
	return "magusfile"
}

// checkWiredHarnesses reads the wiring as it stands, so the declaration must follow the
// magus\harness.provider calls it maps.
func checkWiredHarnesses(decl tier.Declaration, wired []string) error {
	var missing []string
	for id := range decl.Hosts {
		if !slices.Contains(wired, id) {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	slices.Sort(missing)
	wiredText := "none"
	if len(wired) > 0 {
		wiredText = strings.Join(wired, ", ")
	}
	return modelTierUnusable(modelTiersMember,
		"hosts maps %s, which the magusfile has not wired with magus\\harness.provider (wired so far: %s); wire it above this call",
		strings.Join(missing, ", "), wiredText)
}

// declareModelTiers calls hosts, bounds and skills once per case and checks identity,
// never a name: tiers is an enum definition, default one of its cases, each hosts key the
// id magus\harness.provider returned. Every problem is MGS1052. The caller sets Site.
func declareModelTiers(ctx context.Context, sess *buzz.Session, tiers, def, hosts, bounds, skills vm.Value) (tier.Declaration, error) {
	enum, cases, ok := tiers.EnumDef()
	if !ok {
		return tier.Declaration{}, modelTierUnusable(modelTiersMember,
			"tiers must be an enum, such as enum ModelTier { routine, bulk, bounded, design, frontier }, cheapest first, got %s", tiers.Kind())
	}
	if len(cases) == 0 {
		return tier.Declaration{}, modelTierUnusable(modelTiersMember, "enum %s declares no cases", enum)
	}
	defEnum, defCase, ok := def.EnumCase()
	if !ok || defEnum != enum || !slices.Contains(cases, defCase) {
		return tier.Declaration{}, modelTierUnusable(modelTiersMember,
			"default must be a case of %s (%s), got %s", enum, strings.Join(cases, ", "), describeValue(def))
	}
	if !bounds.IsFun() {
		return tier.Declaration{}, modelTierUnusable(modelTiersMember,
			"bounds must be a function from a %s to magus\\agent\\ModelTierBounds, got %s", enum, bounds.Kind())
	}
	if !skills.IsFun() {
		return tier.Declaration{}, modelTierUnusable(modelTiersMember,
			"skills must be a function from a %s to magus\\agent\\SkillVariant, got %s", enum, skills.Kind())
	}
	caseValues, err := enumCaseValues(ctx, sess, tiers, cases)
	if err != nil {
		return tier.Declaration{}, modelTierUnusable(modelTiersMember, "reading the cases of %s: %v", enum, err)
	}

	decl := tier.Declaration{
		Enum:    enum,
		Cases:   cases,
		Default: slices.Index(cases, defCase),
		Bounds:  make([]tier.Bounds, len(cases)),
		Skills:  make([]tier.SkillVariant, len(cases)),
	}
	for i, caseValue := range caseValues {
		rv, err := sess.CallValue(ctx, bounds, []vm.Value{caseValue})
		if err != nil {
			return tier.Declaration{}, modelTierUnusable(modelTiersMember, "bounds raised for %s.%s: %v", enum, cases[i], err)
		}
		if decl.Bounds[i], err = decodeTierBounds(enum, cases[i], rv); err != nil {
			return tier.Declaration{}, err
		}
		rv, err = sess.CallValue(ctx, skills, []vm.Value{caseValue})
		if err != nil {
			return tier.Declaration{}, modelTierUnusable(modelTiersMember, "skills raised for %s.%s: %v", enum, cases[i], err)
		}
		if decl.Skills[i], err = decodeSkillVariant(rv); err != nil {
			return tier.Declaration{}, modelTierUnusable(modelTiersMember, "skills for %s.%s: %v", enum, cases[i], err)
		}
	}
	if !hosts.IsNull() {
		if decl.Hosts, err = declareTierHosts(ctx, sess, enum, cases, caseValues, hosts); err != nil {
			return tier.Declaration{}, err
		}
	}
	return decl, nil
}

// declareTierHosts reads a declared hosts map; the caller skips a declaration with none.
func declareTierHosts(ctx context.Context, sess *buzz.Session, enum string, cases []string, caseValues []vm.Value, hosts vm.Value) (map[string][]string, error) {
	if !hosts.IsMap() {
		return nil, modelTierUnusable(modelTiersMember,
			"hosts must be a map from the harness id magus\\harness.provider returns to a function from a %s to a model alias, got %s", enum, hosts.Kind())
	}
	keys, fns := hosts.MapKeyValues(), hosts.MapValues()
	out := make(map[string][]string, len(keys))
	for i, keyValue := range keys {
		key, err := decodeHarnessID(keyValue)
		if err != nil {
			return nil, err
		}
		if _, dup := out[key]; dup {
			return nil, modelTierUnusable(modelTiersMember, "hosts maps harness %s twice", key)
		}
		if !fns[i].IsFun() {
			return nil, modelTierUnusable(modelTiersMember,
				"hosts for %s must be a function from a %s to a model alias, got %s", key, enum, fns[i].Kind())
		}
		aliases := make([]string, len(cases))
		for j, caseValue := range caseValues {
			rv, err := sess.CallValue(ctx, fns[i], []vm.Value{caseValue})
			if err != nil {
				return nil, modelTierUnusable(modelTiersMember, "hosts for %s raised for %s.%s: %v", key, enum, cases[j], err)
			}
			if !rv.IsString() {
				return nil, modelTierUnusable(modelTiersMember,
					"hosts for %s answered %s for %s.%s, and a model alias is a str", key, rv.Kind(), enum, cases[j])
			}
			aliases[j] = rv.AsString()
		}
		out[key] = aliases
	}
	return out, nil
}

// decodeHarnessID reads a hosts key: the harness id magus\harness.provider returns.
func decodeHarnessID(v vm.Value) (string, error) {
	if !v.IsString() {
		return "", modelTierUnusable(modelTiersMember,
			"a hosts key must be the harness id magus\\harness.provider returns, got %s", describeValue(v))
	}
	if strings.TrimSpace(v.AsString()) == "" {
		return "", modelTierUnusable(modelTiersMember, "a hosts key names no harness: the id is empty")
	}
	return v.AsString(), nil
}

func decodeTierBounds(enum, caseName string, v vm.Value) (tier.Bounds, error) {
	fields, ok := v.MapView()
	if !ok {
		return tier.Bounds{}, modelTierUnusable(modelTiersMember,
			"bounds answered %s for %s.%s, and it must answer a magus\\agent\\ModelTierBounds", v.Kind(), enum, caseName)
	}
	var out tier.Bounds
	for _, field := range []struct {
		name string
		into func(int64)
	}{
		{"maxLive", func(n int64) { out.MaxLive = int(n) }},
		{"maxContext", func(n int64) { out.MaxContext = n }},
	} {
		fv, present := fields.MapGet(field.name)
		if !present || fv.IsNull() {
			continue
		}
		if !fv.IsInt() {
			return tier.Bounds{}, modelTierUnusable(modelTiersMember,
				"bounds for %s.%s has a %s %s, and it is an int", enum, caseName, fv.Kind(), field.name)
		}
		field.into(fv.AsInt())
	}
	return out, nil
}

func decodeSkillVariant(v vm.Value) (tier.SkillVariant, error) {
	enum, name, ok := v.EnumCase()
	if !ok || enum != skillVariantEnum {
		return "", fmt.Errorf("%s is not a magus\\agent\\SkillVariant, short or full", describeValue(v))
	}
	variant := tier.SkillVariant(name)
	if !variant.Valid() {
		return "", fmt.Errorf("%q is not a skill variant, and the variants are %s", name, strings.Join(variant.Values(), ", "))
	}
	return variant, nil
}

func describeValue(v vm.Value) string {
	if enum, name, ok := v.EnumCase(); ok {
		return fmt.Sprintf("%s.%s", enum, name)
	}
	return v.Kind()
}

// enumCaseValues reads the cases in sess, the session that holds def: a case is interned
// on its definition, so one made by another session would not outlive that session.
func enumCaseValues(ctx context.Context, sess *buzz.Session, def vm.Value, cases []string) ([]vm.Value, error) {
	var src strings.Builder
	src.WriteString("return [")
	for i, c := range cases {
		if i > 0 {
			src.WriteString(", ")
		}
		fmt.Fprintf(&src, "%s.%s", tierEnumGlobal, c)
	}
	src.WriteString("];")
	sess.SetGlobal(tierEnumGlobal, def)
	list, err := sess.Eval(ctx, src.String())
	sess.SetGlobal(tierEnumGlobal, vm.Null)
	if err != nil {
		return nil, err
	}
	if !list.IsList() || len(list.ListItems()) != len(cases) {
		return nil, fmt.Errorf("expected %d cases, got %s", len(cases), list.Kind())
	}
	return slices.Clone(list.ListItems()), nil
}

// defaultModelTierSet maps each harness in wired whose model rows declare tiers to those
// rows' exact model ids (harnessTierHosts), and no other harness.
func defaultModelTierSet(ctx context.Context, wired []string) (*tier.Set, error) {
	// No registry on this session: it declares nothing into the workspace.
	ctx = workspace.ContextWithRegistry(ctx, nil)
	prelude, err := std.PreludeOption()
	if err != nil {
		return nil, err
	}
	sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithParseCache(parsecache.Shared()), prelude)
	defer sess.Close()
	RegisterMagusNamespace(ctx, sess)
	if err := registerMagusModules(ctx, sess); err != nil {
		return nil, err
	}

	var (
		decl     tier.Declaration
		declared bool
	)
	sess.SetGlobal("declareDefault", vm.DirectValue("declareDefault", func(callCtx context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) != 4 {
			return vm.Null, errors.New("declareDefault: expected the enum, its default, bounds and skills")
		}
		var err error
		decl, err = declareModelTiers(callCtx, sess, args[0], args[1], vm.Null, args[2], args[3])
		declared = err == nil
		return vm.Null, err
	}))
	if err := sess.Exec(ctx, defaultModelTiersSource); err != nil {
		return nil, fmt.Errorf("magus/modeltiers: %w", err)
	}
	if !declared {
		return nil, errors.New("magus/modeltiers: the module declared nothing")
	}
	decl.Site = "magus/modeltiers"
	hosts, err := harnessTierHosts(ctx, decl.Cases, wired)
	if err != nil {
		return nil, fmt.Errorf("magus/modeltiers: %w", err)
	}
	decl.Hosts = hosts
	return tier.NewSet(decl)
}

// buzzModelTierMatrix checks the answer against the declaration in force when it is
// called, since the modelTiers and modelTier calls may come in either order.
func buzzModelTierMatrix(rules *retainedRules, tiers *model.TierState, matrix vm.Value, site string) types.ModelTierMatrix {
	return func(ctx context.Context, req types.ModelTierRequest) (*tier.Assignment, error) {
		if tiers == nil {
			return nil, fmt.Errorf("%s: the load that registered the matrix holds no model tiers", modelTierMember)
		}
		set, err := tiers.Tiers()
		var off *model.TiersOffError
		switch {
		case errors.As(err, &off):
			return nil, fmt.Errorf("%s: the workspace has no model tiers to choose among: %w", modelTierMember, err)
		case err != nil:
			return nil, fmt.Errorf("%s: the default model tier declaration does not load: %w", modelTierMember, err)
		}
		ctx, err = rules.enter(ctx)
		if err != nil {
			return nil, err
		}
		defer rules.leave()
		return callModelTierMatrix(ctx, rules.session, set, matrix, req, site, tier.SourceMatrix)
	}
}

// callModelTierMatrix calls choose in sess and checks its answer against set.
func callModelTierMatrix(ctx context.Context, sess *buzz.Session, set *tier.Set, choose vm.Value, req types.ModelTierRequest, site string, source tier.Source) (choice *tier.Assignment, err error) {
	// The fork runs the matrix inside the store's own write, so a read of the store
	// would wait on itself: every magus\job member raises under a failed snapshot.
	ctx = jobs.WithSnapshot(ctx, jobs.Snapshot{Err: errors.New(
		`magus\job: the job store is read-only inside magus\modelTier: decide from the request and its history`)})
	defer func() {
		if r := recover(); r != nil {
			choice, err = nil, fmt.Errorf("%s: the matrix faulted the interpreter: %v", modelTierMember, r)
		}
	}()
	reqValue := bridge.ObjectModelTierRequest(req, ffi.SessionEnums(ctx, sess, "magus"))
	rv, err := sess.CallValue(ctx, choose, []vm.Value{reqValue})
	if err != nil {
		return nil, fmt.Errorf("%s: the matrix raised: %w", modelTierMember, err)
	}
	return decodeModelTierChoice(set, rv, site, source)
}

// UserModelTierMatrix is the person's matrix: choose, from the module at path.
// tiers names the declaration its answer must be a case of.
func UserModelTierMatrix(path string, tiers func(context.Context) *tier.Set) types.ModelTierMatrix {
	return userModelTierMatrix(path, tiers)
}

// userModelTierMatrix loads path afresh per call and closes it after.
// A daemon holds no session between forks. Every failure is an error.
func userModelTierMatrix(path string, tiers func(context.Context) *tier.Set) types.ModelTierMatrix {
	label := fmt.Sprintf("the user model tier matrix %s", path)
	return func(ctx context.Context, req types.ModelTierRequest) (*tier.Assignment, error) {
		if !filepath.IsAbs(path) || filepath.Ext(path) != ".buzz" {
			return nil, fmt.Errorf("%s: user.model_tier_matrix must be the absolute path of a .buzz module", label)
		}
		set := tiers(ctx)
		if set == nil {
			return nil, fmt.Errorf("%s: the workspace has no model tiers to choose among: magus\\modelTiers(null) turned them off", label)
		}
		// The module declares nothing into the workspace.
		ctx = workspace.ContextWithRegistry(ctx, nil)
		prelude, err := std.PreludeOption()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", label, err)
		}
		sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithParseCache(parsecache.Shared()), prelude)
		defer func() { _ = sess.Close() }()
		RegisterMagusNamespace(ctx, sess)
		if err := registerMagusModules(ctx, sess); err != nil {
			return nil, fmt.Errorf("%s: %w", label, err)
		}
		sess.SetIncludeDirs(append([]string{filepath.Dir(path)}, sess.IncludeDirs()...))
		stem := strings.TrimSuffix(filepath.Base(path), ".buzz")
		if err := sess.Exec(ctx, fmt.Sprintf("import %q as userMatrix;", stem)); err != nil {
			return nil, fmt.Errorf("%s does not load: %w", label, err)
		}
		choose, err := sess.Eval(ctx, `return userMatrix\choose;`)
		if err != nil || !choose.IsFun() {
			return nil, fmt.Errorf("%s exports no choose function: export fun choose(req: ModelTierRequest) > Choice?", label)
		}
		choice, err := callModelTierMatrix(ctx, sess, set, choose, req, path, tier.SourceUserMatrix)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", label, err)
		}
		return choice, nil
	}
}

func decodeModelTierChoice(set *tier.Set, v vm.Value, site string, source tier.Source) (*tier.Assignment, error) {
	if v.IsNull() {
		return nil, nil //nolint:nilnil // documented: nil leaves the declared default to decide
	}
	fields, ok := v.MapView()
	if !ok {
		return nil, fmt.Errorf("%s: the matrix returned %s, not null or an object with tier, skills and reason", modelTierMember, v.Kind())
	}
	tierValue, present := fields.MapGet("tier")
	if !present || tierValue.IsNull() {
		return nil, fmt.Errorf("%s: the matrix's answer has no tier, a case of the model tier enum", modelTierMember)
	}
	_, caseName, ok := tierValue.EnumCase()
	if !ok {
		return nil, fmt.Errorf("%s: the matrix's tier is %s, not a case of the model tier enum", modelTierMember, tierValue.Kind())
	}
	chosen, err := set.Parse(caseName)
	if err != nil {
		return nil, fmt.Errorf("%s: the matrix's tier: %w", modelTierMember, err)
	}
	skillsValue, present := fields.MapGet("skills")
	if !present || skillsValue.IsNull() {
		return nil, fmt.Errorf("%s: the matrix's answer has no skills, a magus\\agent\\SkillVariant", modelTierMember)
	}
	skills, err := decodeSkillVariant(skillsValue)
	if err != nil {
		return nil, fmt.Errorf("%s: the matrix's skills: %w", modelTierMember, err)
	}
	reasonValue, present := fields.MapGet("reason")
	if !present || !reasonValue.IsString() || strings.TrimSpace(reasonValue.AsString()) == "" {
		return nil, fmt.Errorf("%s: the matrix's answer has no reason, and every assignment records why", modelTierMember)
	}
	return &tier.Assignment{
		Name:   chosen.Name(),
		Rank:   chosen.Rank(),
		Skills: skills,
		Source: source,
		Reason: strings.TrimSpace(reasonValue.AsString()),
		Site:   site,
	}, nil
}
