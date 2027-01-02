package guard

import (
	"context"
	"fmt"
	"path"
	"sync"

	"github.com/egladman/magus/types"
)

// phaseTargetPolicies is the trail's name for the read of the knowledge store's record of
// the workspace's target policies.
const phaseTargetPolicies = "target_policy_record"

// The notes declaredPolicies gives when the record could not answer, so a verdict says how
// it read the declarations instead of falling back unseen.
const (
	policyOpenedNote = "The knowledge store holds no current record of this workspace's target policies, " +
		"so the guard opened the workspace to read them; `magus graph build` records them again."
	policyUnreadNote = "The knowledge store holds no current record of this workspace's target policies, " +
		"and the workspace did not open, so no target policy was read; `magus graph build` records them."
)

// declaredPolicies is what the workspace at root declares: the knowledge store's record
// while it is provably current, else the index of the workspace opened through workspace.
// note is "" when the record answered and says which fallback ran otherwise; err is why
// neither could answer.
func declaredPolicies(ctx context.Context, deps Dependencies, root string, workspace func() (types.WorkspaceRepository, error)) (ix types.TargetPolicyIndex, note string, err error) {
	if ix, ok := deps.targetPolicies(ctx, root); ok {
		return ix, "", nil
	}
	if workspace == nil {
		return types.TargetPolicyIndex{}, policyUnreadNote, errNoDependency
	}
	ws, err := workspace()
	if err != nil {
		return types.TargetPolicyIndex{}, policyUnreadNote, err
	}
	note = policyOpenedNote
	if deps.RecordTargetPolicies != nil {
		if err := deps.RecordTargetPolicies(ctx, root, ws); err != nil {
			note = fmt.Sprintf("%s It could not be recorded for the next judgment: %v.", note, err)
		}
	}
	return types.IndexTargetPolicies(ws), note, nil
}

// declaredIndex is declaredPolicies' answer, kept on a location so a judgment reads it once.
type declaredIndex struct {
	ix   types.TargetPolicyIndex
	note string
}

// lazyPolicies reads what the workspace at root declares the first time a rule asks.
func lazyPolicies(ctx context.Context, deps Dependencies, root string) func() declaredIndex {
	return sync.OnceValue(func() declaredIndex {
		if root == "" {
			return declaredIndex{}
		}
		ix, note, _ := declaredPolicies(ctx, deps, root, lazyWorkspace(ctx, deps, root))
		return declaredIndex{ix: ix, note: note}
	})
}

// declared is what at's workspace declares, empty for a location no workspace holds.
func (at location) declared() declaredIndex {
	if at.policies == nil {
		return declaredIndex{}
	}
	return at.policies()
}

// runPolicyNote is the note at's target policies were read with when line runs a magus
// target, whose verdict reads them, and "" for any other line.
func runPolicyNote(line string, at location) string {
	cmds, ok := ParseCommands(line)
	if !ok {
		return ""
	}
	for _, c := range cmds {
		if !isMagusInvocation(c) {
			continue
		}
		if _, ok := parseTargetRun(c); ok {
			return at.declared().note
		}
	}
	return ""
}

// withPolicyNote is text with note appended as its own sentence, text alone for no note.
func withPolicyNote(text, note string) string {
	if note == "" {
		return text
	}
	return fmt.Sprintf("%s %s", text, note)
}

// runProjects are the projects r runs in: the ones it names, else the one its directory
// selects, else the root.
func runProjects(r targetRun) []string {
	if len(r.projects) > 0 {
		out := make([]string, len(r.projects))
		for i, p := range r.projects {
			out[i] = path.Clean(p)
		}
		return out
	}
	if r.cwdProject != "" {
		return []string{r.cwdProject}
	}
	return []string{"."}
}

// runPolicy is the policy r's target declares in the first project r runs in that declares
// one, and false when none does.
func runPolicy(ix types.TargetPolicyIndex, r targetRun) (types.TargetPolicy, bool) {
	name := targetName(r.target)
	for _, project := range runProjects(r) {
		if project == "/" {
			// Every project: the first that declares a policy for the target answers.
			for _, t := range ix.Targets {
				if t.Target == name {
					return t, true
				}
			}
			continue
		}
		if pol, ok := ix.Lookup(types.TargetRef{Project: project, Target: name}); ok {
			return pol, true
		}
	}
	return types.TargetPolicy{}, false
}

// runRelinks reports a run whose target declares the binary it replaces.
func runRelinks(ix types.TargetPolicyIndex, r targetRun) bool {
	pol, ok := runPolicy(ix, r)
	return ok && r.verb == "run" && pol.Relinks != ""
}

// runIntegrates reports a run whose target an integrator runs.
func runIntegrates(ix types.TargetPolicyIndex, r targetRun) bool {
	pol, ok := runPolicy(ix, r)
	return ok && pol.Integrates != ""
}
