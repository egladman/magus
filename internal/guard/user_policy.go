package guard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/guard/steps"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/secrets"
	"github.com/egladman/magus/types"
)

// decidedByUser is the side a person's own policy answers as.
const decidedByUser = "user"

// userRulePrefix namespaces the rules of a person's own policy. A workspace rule name is
// kebab-case, so it never spells this prefix.
const userRulePrefix = "user:"

// userUnloadedRule is the rule a call is refused under while the person's policy cannot
// judge.
const userUnloadedRule = userRulePrefix + "unloaded"

const userPolicyKey = "user.guard_policy"

// userPolicyRepair stops applying a broken policy. It loads no guard policy, so it runs
// while the module is broken, and the user layer lets it through.
const userPolicyRepair = "magus config set --global key=" + userPolicyKey + ",value="

// userPolicy is a person's own guard rules: the Buzz module user.guard_policy names. It
// registers through magus\guard.command, spawn, write and stop, as a root magusfile does,
// and loads on the first call a seam judges.
type userPolicy struct {
	module string
	loaded onceAnswer[*ruleLoad]
}

// load evaluates the module on its own, as LoadWorkspaceRules evaluates a root magusfile.
func (p *userPolicy) load(ctx context.Context) (*ruleLoad, error) {
	return p.loaded.get(ctx, func(ctx context.Context) (*ruleLoad, error) {
		if !filepath.IsAbs(p.module) {
			return nil, fmt.Errorf("%q is not an absolute path", p.module)
		}
		if _, err := os.Stat(p.module); err != nil {
			return nil, err
		}
		if !interp.Available() {
			return nil, &types.EngineNotLinkedError{Op: "load " + userPolicyKey}
		}
		load := &ruleLoad{WorkspaceRegistry: workspace.NewWorkspaceRegistry(), steps: &steps.Group{}}
		resolver, err := recorder.NewSecretResolver()
		if err != nil {
			return nil, err
		}
		lctx := secrets.WithResolver(interp.WithGuardRules(load.within(ctx)), resolver)
		lctx = interp.WithProjectPath(lctx, ".")
		src := &interp.Source{Dir: filepath.Dir(p.module), Files: []string{p.module}, Engine: "buzz"}
		if _, err := interp.Parse(lctx, src); err != nil {
			return nil, err
		}
		return load, onlyAddsRules(load)
	})
}

// onlyAddsRules refuses what a person's policy may not hold. Settings and levels can lower
// a built-in; shell and step rules have no user side. A module with no rule reads as
// protection that is not there.
func onlyAddsRules(load *ruleLoad) error {
	var refused []string
	if len(load.Builtins()) > 0 {
		refused = append(refused, `magus\guard.builtins`)
	}
	if load.Profile() != "" {
		refused = append(refused, `magus\guard.profile`)
	}
	if len(load.ShellRules()) > 0 {
		refused = append(refused, `magus\guard.shell`)
	}
	if len(load.steps.Kinds()) > 0 {
		refused = append(refused, `magus\guard.step`)
	}
	if len(refused) > 0 {
		return fmt.Errorf("it registers %s, and a person's policy only adds magus\\guard.command, spawn, write and stop rules", strings.Join(refused, ", "))
	}
	if load.CommandRule() == nil && load.SpawnRule() == nil && load.WriteRule() == nil && load.StopRule() == nil {
		return errors.New(`it registers no magus\guard.command, spawn, write or stop rule`)
	}
	return nil
}

// userLayerApplies reports whether a person's policy judges under ctx: a call `magus
// shell` judges for a hook or a terminal. Grades, the server, the queue and the SDK never
// read it.
func userLayerApplies(ctx context.Context) bool {
	if isDryRun(ctx) {
		return false
	}
	switch recorder.EntryPointFromContext(ctx) {
	case job.EntryPointHook, job.EntryPointCLI:
		return true
	case job.EntryPointMCP, job.EntryPointRPC, job.EntryPointServer:
		return false
	}
	return false
}

// userAnswer is what the user layer said about one call, filled by a layered rule for
// askWorkspaceRules to merge as its own side.
type userAnswer struct {
	// wrapped is set once a layered rule ran; workspace is whether it wraps a workspace rule.
	wrapped, workspace bool
	// asked is whether the user layer judged the call.
	asked  bool
	answer verdict.Verdict
}

type userAnswerKey struct{}

func withUserAnswer(ctx context.Context) (context.Context, *userAnswer) {
	u := &userAnswer{}
	return context.WithValue(ctx, userAnswerKey{}, u), u
}

// ruleFunc is the shape every function seam's rule shares.
type ruleFunc[Req any] func(context.Context, Req, hint.Gate) (verdict.Verdict, error)

// layeredRule is the worktree side's rule with a person's policy beside it. The person's
// rule runs first, so a slow workspace rule cannot spend its time. With no userAnswer on
// ctx, the stricter answer is returned.
func layeredRule[Req any](p *userPolicy, seam functionSeam, ws ruleFunc[Req], pick func(*ruleLoad) ruleFunc[Req], repaired func(Req) bool) ruleFunc[Req] {
	return func(ctx context.Context, req Req, facts hint.Gate) (verdict.Verdict, error) {
		slot, _ := ctx.Value(userAnswerKey{}).(*userAnswer)
		var user verdict.Verdict
		asked := userLayerApplies(ctx)
		if asked {
			user = judgeByUser(ctx, p, seam, req, facts, pick, repaired)
		}
		if slot != nil {
			slot.wrapped, slot.workspace, slot.asked, slot.answer = true, ws != nil, asked, user
		}
		var got verdict.Verdict
		var err error
		if ws != nil {
			got, err = ws(ctx, req, facts)
		}
		if slot == nil && asked && err == nil {
			got = verdict.Stricter(got, user)
		}
		return got, err
	}
}

// judgeByUser is the person's answer on seam, reported under userRulePrefix. A module that
// does not load, and a rule that fails, refuse the call rather than pass it unjudged.
func judgeByUser[Req any](ctx context.Context, p *userPolicy, seam functionSeam, req Req, facts hint.Gate, pick func(*ruleLoad) ruleFunc[Req], repaired func(Req) bool) verdict.Verdict {
	load, err := p.load(ctx)
	if err != nil {
		if repaired != nil && repaired(req) {
			return verdict.Verdict{}
		}
		return p.refusal(seam, err)
	}
	rule := pick(load)
	if rule == nil {
		return verdict.Verdict{}
	}
	got, err := rule(ctx, req, facts)
	if err != nil {
		if repaired != nil && repaired(req) {
			return verdict.Verdict{}
		}
		return p.refusal(seam, fmt.Errorf("its %s rule failed: %w", seam.member(), err))
	}
	if got.Decision == verdict.Defer || got.Decision == "" {
		return verdict.Verdict{}
	}
	got.Rule = userRulePrefix + cmp.Or(got.Rule, string(seam))
	return got
}

// refusal is the verdict while the person's policy cannot judge: what failed, the key and
// file naming the module, and the repair. A stop is advised instead, since refusing it
// holds the session open.
func (p *userPolicy) refusal(seam functionSeam, failure error) verdict.Verdict {
	reason := fmt.Sprintf("magus guard: your own guard policy could not judge this %s: %s in $XDG_CONFIG_HOME/magus/%s names %s, and %v.\n"+
		"Fix that module, or stop applying it with this line, which runs while the module is broken:\n%s",
		seam, userPolicyKey, config.Filename, p.module, failure, userPolicyRepair)
	if seam == seamStop {
		return verdict.Verdict{Decision: verdict.Advise, Reason: reason, Rule: userUnloadedRule}
	}
	return verdict.Verdict{Decision: verdict.Deny, Reason: reason, Rule: userUnloadedRule, Hint: userPolicyRepair}
}

// isUserPolicyRepair reports whether req runs the repair line alone.
func isUserPolicyRepair(req types.CommandRequest) bool {
	if len(req.Commands) != 1 || req.Commands[0].Program != hint.DefaultBinaryName {
		return false
	}
	want := []string{"--global", "config", "key=" + userPolicyKey + ",value=", "set"}
	got := slices.Sorted(slices.Values(req.Commands[0].Args))
	return slices.Equal(got, want)
}

// withUserPolicy layers the policy user.guard_policy names onto deps' worktree rules,
// "" leaving deps as they are.
func withUserPolicy(deps Dependencies, module string) Dependencies {
	if module == "" {
		return deps
	}
	p := &userPolicy{module: module}
	deps.CommandRule = workspace.CommandRule(layeredRule(p, seamCommand, ruleFunc[types.CommandRequest](deps.CommandRule),
		func(l *ruleLoad) ruleFunc[types.CommandRequest] {
			return ruleFunc[types.CommandRequest](l.CommandRule())
		}, isUserPolicyRepair))
	deps.SpawnRule = workspace.SpawnRule(layeredRule(p, seamSpawn, ruleFunc[types.SpawnRequest](deps.SpawnRule),
		func(l *ruleLoad) ruleFunc[types.SpawnRequest] { return ruleFunc[types.SpawnRequest](l.SpawnRule()) }, nil))
	deps.WriteRule = workspace.WriteRule(layeredRule(p, seamWrite, ruleFunc[types.WriteRequest](deps.WriteRule),
		func(l *ruleLoad) ruleFunc[types.WriteRequest] { return ruleFunc[types.WriteRequest](l.WriteRule()) }, nil))
	deps.StopRule = workspace.StopRule(layeredRule(p, seamStop, ruleFunc[types.StopRequest](deps.StopRule),
		func(l *ruleLoad) ruleFunc[types.StopRequest] { return ruleFunc[types.StopRequest](l.StopRule()) }, nil))
	return deps
}
