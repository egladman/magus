package guard

import (
	"context"
	"fmt"
	"strings"

	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

// buzz-spawn: a command an agent's Buzz program starts is judged as the typed call it
// would be. It advises by default while that judgment is new.

const denyRuleBuzzSpawn denyRuleName = "buzz-spawn"

// judgingSpawnKey marks a context judging a line a Buzz program starts. That line's own
// programs are not read again, so a program that starts magus buzz ends the walk.
type judgingSpawnKey struct{}

// judgeStartedCalls is the graded verdict on the calls command starts beyond its own
// line: each copy it makes, then each line its Buzz programs spawn. A copy's deny wins.
func judgeStartedCalls(ctx context.Context, deps Dependencies, req Request, who hookAttribution, at location, callDir, lease, command string, d Dialect) ShellVerdict {
	v := deps.grade(judgeCopyWrites(ctx, deps, req, who, callDir, lease, command, d))
	if v.Deny != "" {
		return v
	}
	return stronger(v, deps.grade(judgeBuzzSpawns(ctx, deps, req, who, at, callDir, lease, command, d)))
}

// judgeBuzzSpawns judges each line the agent's Buzz programs on command start by asking
// Judge about it as a typed call, without recording anything. The first refusal wins.
// Ungraded: the caller grades it under buzz-spawn.
func judgeBuzzSpawns(ctx context.Context, deps Dependencies, req Request, who hookAttribution, at location, callDir, lease, command string, d Dialect) ShellVerdict {
	if judging, _ := ctx.Value(judgingSpawnKey{}).(bool); judging {
		return ShellVerdict{}
	}
	spawns := measureBuzz(command, d, at, callDir).spawns
	if len(spawns) == 0 {
		return ShellVerdict{}
	}
	// Judged as its own call, so it must not end the outer call's mark of a judgment in
	// progress.
	ctx = context.WithValue(context.WithValue(ctx, judgmentMarkKey{}, judgmentMark{}), judgingSpawnKey{}, true)
	call := Request{
		DryRun: true, Dir: callDir, Lease: lease, PendingRow: req.PendingRow,
		Host: req.Host, Form: req.Form, Session: who.Session, Agent: who.Agent, Window: req.Window,
		Transcript:         who.Transcript,
		ObservesSkillLoads: req.ObservesSkillLoads, Tools: req.Tools, RendersAsk: req.RendersAsk,
	}
	for _, s := range spawns {
		// A computed argv is agent-authoring's and interpreter-script's to refuse.
		if s.Computed {
			continue
		}
		call.Input = s.Line
		v := Judge(ctx, deps, call)
		if v.Decision != verdict.Deny {
			continue
		}
		first, _, _ := strings.Cut(v.Reason, "\n")
		return ShellVerdict{
			Deny: fmt.Sprintf("`%s` in this Buzz program starts `%s`, which is refused typed [%s]: %s", s.Call, elideCommand(s.Line), v.Rule, first),
			Why:  "A command an agent's Buzz program starts is judged as the call it would be typed as, by the same rules.\n" + v.Reason,
			Rule: denyRule{Name: denyRuleBuzzSpawn, Arg: v.Rule},
		}
	}
	return ShellVerdict{}
}
