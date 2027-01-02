package guard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

// userPolicyRepair stops applying a broken policy. Only the person types it:
// consent-is-a-persons refuses it to an agent.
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
	if load.SessionRule() != nil {
		return errors.New("it registers magus\\guard.session, and a person's own magus\\guard.command and magus\\guard.write already judge every call wherever it lands")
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
func layeredRule[Req any](ws ruleFunc[Req], byUser func(context.Context, Req, hint.Gate) verdict.Verdict) ruleFunc[Req] {
	return func(ctx context.Context, req Req, facts hint.Gate) (verdict.Verdict, error) {
		slot, _ := ctx.Value(userAnswerKey{}).(*userAnswer)
		var user verdict.Verdict
		asked := userLayerApplies(ctx)
		if asked {
			user = byUser(ctx, req, facts)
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
func judgeByUser[Req any](ctx context.Context, p *userPolicy, seam functionSeam, req Req, facts hint.Gate, pick func(*ruleLoad) ruleFunc[Req]) verdict.Verdict {
	load, err := p.load(ctx)
	if err != nil {
		return p.refusal(seam, err)
	}
	rule := pick(load)
	if rule == nil {
		return verdict.Verdict{}
	}
	got, err := rule(ctx, req, facts)
	if err != nil {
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
		"Ask the person to fix that module, or to stop applying it by typing:\n%s",
		seam, userPolicyKey, config.Filename, p.module, failure, userPolicyRepair)
	if seam == seamStop {
		return verdict.Verdict{Decision: verdict.Advise, Reason: reason, Rule: userUnloadedRule}
	}
	return verdict.Verdict{Decision: verdict.Deny, Reason: reason, Rule: userUnloadedRule}
}

// withUserPolicy layers the policy user.guard_policy names onto deps' worktree rules,
// "" leaving deps as they are.
func withUserPolicy(deps Dependencies, module string) Dependencies {
	if module == "" {
		return deps
	}
	p := &userPolicy{module: module}
	// The person's rules judge every call wherever it lands, as the session's does.
	deps.SessionRule = workspace.SessionRule(layeredRule(ruleFunc[types.SessionRequest](deps.SessionRule),
		func(ctx context.Context, req types.SessionRequest, facts hint.Gate) verdict.Verdict {
			if req.Write != nil {
				return judgeByUser(ctx, p, seamWrite, *req.Write, facts,
					func(l *ruleLoad) ruleFunc[types.WriteRequest] { return ruleFunc[types.WriteRequest](l.WriteRule()) })
			}
			return judgeByUser(ctx, p, seamCommand, *req.Command, facts,
				func(l *ruleLoad) ruleFunc[types.CommandRequest] {
					return ruleFunc[types.CommandRequest](l.CommandRule())
				})
		}))
	deps.SpawnRule = workspace.SpawnRule(layeredRule(ruleFunc[types.SpawnRequest](deps.SpawnRule),
		func(ctx context.Context, req types.SpawnRequest, facts hint.Gate) verdict.Verdict {
			return judgeByUser(ctx, p, seamSpawn, req, facts,
				func(l *ruleLoad) ruleFunc[types.SpawnRequest] { return ruleFunc[types.SpawnRequest](l.SpawnRule()) })
		}))
	deps.StopRule = workspace.StopRule(layeredRule(ruleFunc[types.StopRequest](deps.StopRule),
		func(ctx context.Context, req types.StopRequest, facts hint.Gate) verdict.Verdict {
			return judgeByUser(ctx, p, seamStop, req, facts,
				func(l *ruleLoad) ruleFunc[types.StopRequest] { return ruleFunc[types.StopRequest](l.StopRule()) })
		}))
	return deps
}
