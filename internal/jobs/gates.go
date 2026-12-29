package jobs

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
)

// UnrunGate is a target of the workspace's ci chain whose sources cover files a job may
// write, and which neither the job's check nor any of its postconditions runs.
type UnrunGate struct {
	// Target and Project are what `magus run <target> <project>` takes.
	Target  string `json:"target"  yaml:"target"`
	Project string `json:"project" yaml:"project"`
	// Source is the target's source glob that matched a written file.
	Source string `json:"source"  yaml:"source"`
	// Postcondition is the postcondition that would add the target to the job, ready to put in its postconditions: a
	// form the guard lets the job's worker run. Zero when IntegratorGates.
	Postcondition types.Postcondition `json:"postcondition"    yaml:"postcondition"`
	// IntegratorGates marks a target no form of which the guard lets a worker run, such as
	// the build of magus itself. The integrator runs it, so no postcondition or deviation is asked for.
	IntegratorGates bool `json:"integrator_gates,omitempty" yaml:"integrator_gates,omitempty"`
}

// gradeFunc is the guard's verdict on a check run by the holder of the row being gated.
type gradeFunc func(types.LeaseCheck) CheckVerdict

// gradeWith grades a check as the row with that check, the way [deniedCheckProblems]
// does. A nil grader grades as [noGrader]: no verdict, never a pass.
func gradeWith(grader CheckGrader, root string, row job.Job) gradeFunc {
	if grader == nil {
		grader = func(context.Context, string, job.Job) CheckVerdict {
			return CheckVerdict{NotGraded: noGraderReason}
		}
	}
	return func(c types.LeaseCheck) CheckVerdict {
		raw, err := rawCheck(c)
		if err != nil {
			return CheckVerdict{NotGraded: err.Error()}
		}
		pending := row
		pending.Check = raw
		return grader(context.Background(), root, pending)
	}
}

// gradedPostcondition is postcondition in the form the guard lets the holder run: as given, else without
// default charms. It reports true, with no postcondition, when neither form may run. A verdict that
// reached no conclusion (NotGraded) offers the postcondition as given; [deniedCheckProblems] reports
// the missing grade once for the whole row.
func gradedPostcondition(postcondition types.Postcondition, grade gradeFunc) (types.Postcondition, bool) {
	charmless := postcondition
	charmless.Check.NoDefaultCharms = true
	for _, candidate := range []types.Postcondition{postcondition, charmless} {
		if !grade(candidate.Check).Denied {
			return candidate, false
		}
	}
	return types.Postcondition{}, true
}

// unrunGatesLimit is how many gates a text rendering lists before it counts the rest.
const unrunGatesLimit = 6

// ciTarget is the target the gate is named after, run from the workspace's root project.
const ciTarget = "ci"

// UnrunGates lists the ci chain's targets that read files the row may write and that
// neither its check nor a postcondition runs, in the order ci runs them. It is a note for the
// orchestrator, never a refusal: a job whose check is `go-test .` passes while the linters
// that would have caught its style defects never ran, and the root meets them at the gate.
//
// A chain member of a check or postcondition counts as run, because running the target runs what it
// composes. A target another listed target composes is left out for the same reason, and a
// target RegeneratedOutside already lists is left out because the root regenerates it. A
// script check covers nothing: what it runs is not a target.
//
// A file in a project whose own target reads it gates there, so an
// ancestor's check does not cover it. The ancestor's target gates it too
// when it spells the path out.
//
// Each postcondition is graded by grader before it is offered: the form a worker may run, else
// none, with the gate marked IntegratorGates. A nil grader reaches no verdict, so every postcondition
// is offered as given. A workspace with
// no root project, or one whose root has no ci chain, yields nil.
func UnrunGates(root string, row job.Job, projects []*types.Project, regenerated []RegeneratedOutput, grader CheckGrader) []UnrunGate {
	return unrunGates(root, row, projects, regenerated, gradeWith(grader, root, row)).gates
}

// gateScan is what [unrunGates] finds. Its zero value is a row that writes nothing a ci
// chain reads, or a workspace with no root project.
type gateScan struct {
	// gates are those no check or postcondition runs.
	gates []UnrunGate
	// undecided names each gate an ancestor kept because its owner's targets could not be listed.
	undecided []string
}

// unrunGates is [UnrunGates] graded by grade.
func unrunGates(root string, row job.Job, projects []*types.Project, regenerated []RegeneratedOutput, grade gradeFunc) gateScan {
	if row.ReadOnly || len(row.Paths.Write) == 0 {
		return gateScan{}
	}
	byPath := map[string]*types.Project{}
	for _, p := range projects {
		byPath[p.Path] = p
	}
	lookup := func(path string) *types.Project { return byPath[path] }
	top := byPath["."]
	if top == nil {
		return gateScan{}
	}

	run := runTargets(row, lookup)
	written := writtenFiles(root, row)
	var (
		found []unrunFound
		scan  gateScan
	)
	listed := map[string]bool{}
	for _, start := range requiredCheckStarts(top, projects, written) {
		_ = types.WalkChain(start, ciTarget, lookup, func(v types.ChainVisit) error {
			if v.Depth == 0 {
				return nil
			}
			for _, note := range undecidedOwners(projects, v, written) {
				scan.undecided = appendUnique(scan.undecided, note)
			}
			for _, owned := range byOwningProject(projects, v, written) {
				key := owned.visit.Key()
				label := fmt.Sprintf("%s:%s", owned.visit.Project.Path, v.Target)
				if run[key] || listed[key] || slices.ContainsFunc(regenerated, func(o RegeneratedOutput) bool { return o.Target == label }) {
					continue
				}
				gate, ok := foundGate(owned, v.Target)
				if !ok {
					continue
				}
				listed[key] = true
				found = append(found, gate)
			}
			return nil
		})
	}

	scan.gates = offeredGates(found, row, lookup, grade)
	return scan
}

// requiredCheckStarts is the root project, then each other project owning a written
// file, once each. CI runs the ci chain of every affected project, not the root's alone.
func requiredCheckStarts(top *types.Project, projects []*types.Project, written []string) []*types.Project {
	starts := []*types.Project{top}
	for _, file := range written {
		if owner := owningProject(projects, file); owner != nil && !slices.Contains(starts, owner) {
			starts = append(starts, owner)
		}
	}
	return starts
}

// foundGate is the gate owned comes to when target reads one of its files.
func foundGate(owned ownedGate, target string) (unrunFound, bool) {
	sources, _ := targetSources(owned.visit.Project, target)
	source, _, ok := sourcedBy(sources, owned.files)
	if !ok {
		return unrunFound{}, false
	}
	return unrunFound{
		gate:  UnrunGate{Target: target, Project: owned.visit.Project.Path, Source: source.String()},
		visit: owned.visit,
	}, true
}

// undecidedOwners names each project owning a file v reads that cannot say
// whether it runs v's target: its spells are unresolved, so v stands in.
func undecidedOwners(projects []*types.Project, v types.ChainVisit, written []string) []string {
	sources, _ := targetSources(v.Project, v.Target)
	var out []string
	for _, file := range written {
		owner := owningProject(projects, file)
		if owner == nil || owner == v.Project || !spellsUnresolved(owner) || slices.Contains(owner.MagusfileTargets, v.Target) {
			continue
		}
		if slices.ContainsFunc(sources, func(g types.Glob) bool { return g.Match(file) }) {
			out = appendUnique(out, fmt.Sprintf("whether project %q runs `%s`: it binds spells it carries unresolved, so `%s %s` gates its files",
				owner.Path, v.Target, v.Target, v.Project.Path))
		}
	}
	return out
}

// spellsUnresolved reports a project whose spell ops cannot be listed.
func spellsUnresolved(p *types.Project) bool {
	return len(p.ResolvedSpells) == 0 && len(p.Spells) > 0
}

// ownedGate is the gate a target over some written files comes to.
type ownedGate struct {
	visit types.ChainVisit
	files []string
}

// splitTargetSources keeps explicit imports separate from local globs.
// Rooting the globs alone loses which project each input names.
func splitTargetSources(p *types.Project, target string) (local, imports []types.Glob, declared bool) {
	sources, declared := targetSources(p, target)
	if !declared {
		return sources, nil, false
	}
	local = sources[:0]
	for i, ref := range p.TargetInputs[target] {
		if ref.Project != "" && ref.Project != p.Path {
			imports = append(imports, sources[i])
		} else {
			local = append(local, sources[i])
		}
	}
	return local, imports, true
}

// byOwningProject splits the files v reads by the project gating each.
// A project whose own target reads a file gates it.
// v keeps a gate as well when it imports the file or spells out its path.
func byOwningProject(projects []*types.Project, v types.ChainVisit, written []string) []ownedGate {
	sources, imports, _ := splitTargetSources(v.Project, v.Target)
	var out []ownedGate
	add := func(gate types.ChainVisit, file string) {
		i := slices.IndexFunc(out, func(o ownedGate) bool { return o.visit.Project == gate.Project })
		if i < 0 {
			out = append(out, ownedGate{visit: gate})
			i = len(out) - 1
		}
		out[i].files = append(out[i].files, file)
	}
	for _, file := range written {
		imported := slices.ContainsFunc(imports, func(g types.Glob) bool { return g.Match(file) })
		if !imported && !slices.ContainsFunc(sources, func(g types.Glob) bool { return g.Match(file) }) {
			continue
		}
		owner := owningProject(projects, file)
		if owner == nil || owner == v.Project || !gatesFile(owner, v.Target, file) {
			add(v, file)
			continue
		}
		gate := v
		gate.Project = owner
		add(gate, file)
		if imported || spellsOutPath(v.Project, sources, file) {
			add(v, file)
		}
	}
	return out
}

// spellsOutPath reports whether a source of p reading file names a path
// below p's root, as `libs/**/*.go` does. `**/*.go` is a language default
// that a nested module's files happen to match.
func spellsOutPath(p *types.Project, sources []types.Glob, file string) bool {
	root := 0
	if p.Path != "." {
		root = len(p.Path)
	}
	return slices.ContainsFunc(sources, func(g types.Glob) bool {
		return g.Match(file) && len(job.LiteralPrefix(g.Pattern)) > root
	})
}

// gatesFile reports whether p runs target over file.
func gatesFile(p *types.Project, target, file string) bool {
	if !runsTarget(p, target) {
		return false
	}
	sources, _ := targetSources(p, target)
	return slices.ContainsFunc(sources, func(g types.Glob) bool { return g.Match(file) })
}

// owningProject is the deepest project containing file, nil when none does.
func owningProject(projects []*types.Project, file string) *types.Project {
	var owner *types.Project
	for _, p := range projects {
		inside := p.Path == "." || strings.HasPrefix(file, p.Path+"/")
		if inside && (owner == nil || owner.Path == "." || len(p.Path) > len(owner.Path)) {
			owner = p
		}
	}
	return owner
}

// testOp is the op a spell declares testScope on: the one run that tests a file it claims.
type testOp struct{ spell, op string }

func (t testOp) qualified() string { return fmt.Sprintf("%s::%s", t.spell, t.op) }

// ownCiMembers is each target of p's ci chain that p itself declares. A member another
// project contributes to the chain tests or lints that project, not p.
func ownCiMembers(p *types.Project, lookup func(string) *types.Project) []string {
	var out []string
	visit := func(v types.ChainVisit) error {
		if v.Project == p {
			out = append(out, v.Target)
		}
		return nil
	}
	_ = types.WalkChain(p, ciTarget, lookup, visit) // visit never errs, so neither does the walk
	return out
}

// testOps is the test op of each spell p binds. A spell declaring testScope on no op or on
// several names none ([scopedOps]), the way [NarrowTestScope] reads it.
func testOps(p *types.Project) []testOp {
	var out []testOp
	for _, sp := range p.ResolvedSpells {
		if names := scopedOps(sp); len(names) == 1 {
			out = append(out, testOp{spell: sp.Name(), op: types.Normalize(names[0])})
		}
	}
	return out
}

// ciTestMembers is each target of p's own ci chain whose body invokes t.
func ciTestMembers(p *types.Project, t testOp, lookup func(string) *types.Project) []string {
	return slices.DeleteFunc(ownCiMembers(p, lookup), func(target string) bool {
		return !slices.ContainsFunc(p.TargetSpellOps[target], func(u types.TargetSpellUse) bool {
			return u.Spell == t.spell && slices.ContainsFunc(u.Ops, func(op string) bool { return types.Normalize(op) == t.op })
		})
	})
}

// ModuleChecks maps each project owning a written file to the targets that test or lint it.
// Its ci chain declares them. Lint counts when the chain runs it. Each test op the chain
// invokes counts qualified, and so does each invoking member that composes nothing else. A
// worker may run these over its own write paths beyond its row's checks.
func ModuleChecks(projects []*types.Project, written []string) map[string][]string {
	byPath := map[string]*types.Project{}
	for _, p := range projects {
		byPath[p.Path] = p
	}
	lookup := func(path string) *types.Project { return byPath[path] }
	out := map[string][]string{}
	for _, file := range written {
		p := owningProject(projects, file)
		if p == nil {
			continue
		}
		if _, done := out[p.Path]; done {
			continue
		}
		var targets []string
		if slices.Contains(ownCiMembers(p, lookup), lintTarget) {
			targets = append(targets, lintTarget)
		}
		for _, t := range testOps(p) {
			members := ciTestMembers(p, t, lookup)
			if len(members) == 0 {
				continue
			}
			targets = appendUnique(targets, t.qualified())
			for _, m := range members {
				if len(p.TargetChains[m]) == 0 {
					targets = appendUnique(targets, m)
				}
			}
		}
		out[p.Path] = targets
	}
	return out
}

// runsTarget reports whether p declares target or a spell it binds does.
func runsTarget(p *types.Project, target string) bool {
	if slices.Contains(p.MagusfileTargets, target) {
		return true
	}
	for _, s := range p.ResolvedSpells {
		if slices.ContainsFunc(s.Targets(), func(op string) bool { return types.Normalize(op) == target }) {
			return true
		}
	}
	return false
}

// offeredGates drops the found gates another found gate composes, and gives each one left
// the postcondition [gradedPostcondition] allows.
func offeredGates(found []unrunFound, row job.Job, lookup func(string) *types.Project, grade gradeFunc) []UnrunGate {
	composed := map[string]bool{}
	for _, u := range found {
		_ = types.WalkChain(u.visit.Project, u.visit.Target, lookup, func(m types.ChainVisit) error {
			if m.Depth > 0 {
				composed[m.Key()] = true
			}
			return nil
		})
	}
	taken := map[string]bool{}
	for _, g := range row.EffectivePostconditions() {
		taken[g.ID] = true
	}
	var out []UnrunGate
	for _, u := range found {
		if composed[u.visit.Key()] {
			continue
		}
		u.gate.Postcondition, u.gate.IntegratorGates = gradedPostcondition(unrunPostcondition(u.gate.Project, u.gate.Target, taken), grade)
		out = append(out, u.gate)
	}
	return out
}

// unrunFound is a gate with the chain visit that found it.
type unrunFound struct {
	gate  UnrunGate
	visit types.ChainVisit
}

// runTargets is the key of every chain member a check or postcondition of row runs.
func runTargets(row job.Job, lookup func(string) *types.Project) map[string]bool {
	run := map[string]bool{}
	checks, err := effectiveChecks(row)
	if err != nil {
		// A row whose checks do not read runs nothing, so every gate is listed as unrun.
		return run
	}
	for _, gc := range checks {
		g := gc.Check
		if gc.Postcondition.Kind != job.PostconditionKindCheck || g.Script != "" || g.Target == "" {
			continue
		}
		p := lookup(cmp.Or(g.Project, "."))
		names := []string{g.Target}
		if _, tail, ok := strings.Cut(g.Target, "::"); ok {
			names = append(names, tail)
		}
		for _, name := range names {
			_ = types.WalkChain(p, name, lookup, func(v types.ChainVisit) error {
				run[v.Key()] = true
				return nil
			})
		}
	}
	return run
}

var nonIDChars = regexp.MustCompile(`[^a-z0-9]+`)

// unrunPostcondition is the postcondition that runs target in project: the target's name, with the project
// after it when it is not the root, and a counter after that when taken already holds the
// id. Two projects can fold to one id ("a/b" and "a-b"), and a target can share its name
// with a postcondition the row holds. The id it returns is added to taken.
func unrunPostcondition(project, target string, taken map[string]bool) types.Postcondition {
	base := target
	if project != "." {
		base += "-" + project
	}
	base = strings.Trim(nonIDChars.ReplaceAllString(strings.ToLower(base), "-"), "-")
	id := base
	for n := 2; taken[id]; n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	taken[id] = true
	return types.Postcondition{Postcondition: job.Postcondition{ID: id, Accept: []job.Basis{job.BasisWitnessed}}.Resolve(), Check: types.LeaseCheck{Target: target, Project: project}}
}

const unrunHeading = "not run by the check or any postcondition, and run by ci over your write paths"

// renderUnrunGates writes gates as the block [Terms] renders. Nothing is written for none.
func renderUnrunGates(w io.Writer, gates []UnrunGate) {
	lines := unrunLines(gates)
	if len(lines) == 0 {
		return
	}
	fmt.Fprintln(w, unrunHeading)
	for _, l := range lines {
		fmt.Fprintf(w, "  %s\n", l)
	}
}

// unrunLines is one line per gate up to unrunGatesLimit, then the postconditions that add the ones
// listed as the JSON a job's postconditions take.
func unrunLines(gates []UnrunGate) []string {
	if len(gates) == 0 {
		return nil
	}
	shown := gates[:min(len(gates), unrunGatesLimit)]
	var (
		lines          []string
		postconditions []types.Postcondition
	)
	for _, g := range shown {
		line := fmt.Sprintf("%s %s (reads %s)", g.Target, g.Project, g.Source)
		if g.IntegratorGates {
			lines = append(lines, line+": the integrator gates it; no worker may run it")
			continue
		}
		lines = append(lines, line)
		postconditions = append(postconditions, g.Postcondition)
	}
	if rest := len(gates) - len(shown); rest > 0 {
		lines = append(lines, fmt.Sprintf("and %d more; -o json lists every one", rest))
	}
	if len(postconditions) == 0 {
		return lines
	}
	if data, err := codecjson.Marshal(postconditions); err == nil {
		lines = append(lines, "postconditions to add: "+string(data))
	}
	return lines
}
