package guard

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/types"
)

// The SPLIT-RUN advisory: `magus run` (and `magus affected`) takes one target and many
// projects, so the same target run twice on two different project sets is usually the one
// call typed as two. On one line, chained-run combines compatible stages.
//
// ACROSS TWO CALLS, Evaluate sees one line at a time and remembers nothing between them,
// so this rung reads and writes a per-session fact instead: the target and project set of
// the last magus run/affected invocation. gradeScopeDrift's touched-projects file is the
// precedent for this, on the SAME `facts` gate guard.go already keys on the caller's facts
// (FactsKey) rather than its rendered text, so no new store is needed.

// splitRunWindow bounds how far apart two calls may be and still read as one mistake
// rather than two unrelated runs. Ten minutes covers a rushed pair of back-to-back tool
// calls in one turn -- the shape this catches -- without tying together two runs of the
// same target hours apart in a long session, which is ordinary repeated work rather than
// a split that should have been one call.
const splitRunWindow = 10 * time.Minute

// factsLastRun names the file holding the last magus run/affected invocation this session
// made. A marker KIND rather than a notice, like advisoryTouchedProjects beside it, so
// hint.MarkerPath keys it on the same hashed session id and the retention sweep that runs
// beside the advisory markers reaps it too.
const factsLastRun hint.MarkerKind = "run-invocation"

// splitRunSep joins a recorded invocation's fields. Not a comma: a project path or a
// charm list never carries this byte, where either could carry a comma.
const splitRunSep = "\x1f"

// lastRunFact is one recorded magus run/affected invocation, plus how long ago it was
// recorded.
type lastRunFact struct {
	verb     string
	id       string // canonical target identity: name, or name:charm,charm
	raw      string // the target token as typed, for rendering a faithful command back
	projects []string
	age      time.Duration
}

// gradeSplitRun compares the current command's magus run/affected invocation against the
// one this session last recorded, and reports the advice owed for a same-target,
// different-project pair inside the window.
//
// It records the CURRENT call unconditionally, whatever it decides: the next call must
// compare against this one, not a stale pair, the same reasoning scopeDrift.record()
// documents for touched-projects.
//
// Silent on every uncertainty: no cache dir, a line that is not a single magus
// run/affected call, or a target
// string the target grammar rejects.
func gradeSplitRun(facts hint.Gate, command string) (advice, bool) {
	if facts.CacheDir() == "" {
		return advice{}, false
	}
	cmds, parsed := ParseCommands(command)
	if !parsed {
		return advice{}, false
	}
	verb, raw, projects, found := singleMagusRunInvocation(cmds)
	if !found {
		return advice{}, false
	}
	id, idOK := targetIdentity(raw)
	if !idOK {
		return advice{}, false
	}
	path := hint.MarkerPath(facts.CacheDir(), facts.Session(), factsLastRun)
	prev, hadPrev := readLastRun(path)
	writeLastRun(path, verb, id, raw, projects)
	if !hadPrev || prev.age > splitRunWindow || prev.verb != verb || prev.id != id {
		return advice{}, false
	}
	if slices.Equal(sortedCopy(prev.projects), sortedCopy(projects)) {
		// The same call again: nothing to combine.
		return advice{}, false
	}
	cmdA := renderMagusCommand(prev.verb, prev.raw, prev.projects)
	cmdB := renderMagusCommand(verb, raw, projects)
	combined := renderMagusCommand(verb, raw, mergeProjects(prev.projects, projects))
	return splitRunAdvice(cmdA, cmdB, combined), true
}

// The session fact stores only a verb, target and projects. Skip calls whose
// flags or forwarded arguments would disappear from the combined command.
func singleMagusRunInvocation(cmds []hint.Invocation) (verb, raw string, projects []string, ok bool) {
	for _, c := range cmds {
		stage, found := readRunStage(c)
		if !found {
			continue
		}
		local := len(stage.flags) == 0 || len(stage.flags) == 1 && stage.root == "."
		if ok || !local || slices.Contains(c.Args, "--") || c.Name != "magus" {
			return "", "", nil, false
		}
		verb, raw, projects, ok = stage.verb, stage.target, stage.projects, true
	}
	return verb, raw, projects, ok
}

// splitRunAdvice names both original commands and the one call that already covers them.
// It leads with the replacement, this file's convention for text that carries a command:
// the reader chose to keep going and is owed the runnable answer first.
func splitRunAdvice(cmdA, cmdB, combined string) advice {
	return advice{
		Say: fmt.Sprintf("magus workspace: `%s` runs both in one invocation, with one workspace load and one scheduler.", combined),
		Why: fmt.Sprintf("`%s` and `%s` run the same target on separate projects. One invocation runs them in parallel "+
			"where the graph allows and in order when one project reads another's outputs.", cmdA, cmdB),
	}
}

// renderMagusCommand renders one magus run/affected invocation as the reader would type it,
// target and charms exactly as given.
func renderMagusCommand(verb, target string, projects []string) string {
	args := append([]string{target}, projects...)
	if verb == "affected" {
		return hint.Affected.With(args...)
	}
	return hint.Run.With(args...)
}

// mergeProjects unions two project sets, A's order first, deduplicated: the combined
// command a caller reads back should name each project once.
func mergeProjects(a, b []string) []string {
	out := slices.Clone(a)
	for _, p := range b {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

func sortedCopy(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}

// targetIdentity canonicalizes a target token (name plus charms) the way isGateCommand's
// ParseTarget call does, so `lint` and `lint:rw` compare as different targets and charm
// order never does (`lint:a,b` and `lint:b,a` are the same target).
func targetIdentity(raw string) (string, bool) {
	t, err := types.ParseTarget(raw)
	if err != nil {
		return "", false
	}
	if len(t.Charms) == 0 {
		return t.Name, true
	}
	charms := sortedCopy(t.Charms)
	return fmt.Sprintf("%s:%s", t.Name, strings.Join(charms, ",")), true
}

// readLastRun reads the fact file at path, and how long ago it was written (the file's
// own mtime, rather than a stored timestamp: one fewer field to parse and keep in sync
// with the write).
func readLastRun(path string) (lastRunFact, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return lastRunFact{}, false
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return lastRunFact{}, false
	}
	parts := strings.Split(string(body), splitRunSep)
	if len(parts) < 3 {
		return lastRunFact{}, false
	}
	fact := lastRunFact{verb: parts[0], id: parts[1], raw: parts[2], age: time.Since(info.ModTime())}
	if len(parts) > 3 {
		fact.projects = parts[3:]
	}
	return fact, true
}

// writeLastRun overwrites the fact file with the current invocation. Best-effort, like
// scopeDrift.record(): a set magus cannot write means the rule speaks again later, the
// smaller failure.
func writeLastRun(path, verb, id, raw string, projects []string) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	fields := append([]string{verb, id, raw}, projects...)
	_ = os.WriteFile(path, []byte(strings.Join(fields, splitRunSep)), 0o644)
}
