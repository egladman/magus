package guard

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/types"
)

// Rules that require a skill to have been READ before an act magus cannot correct
// afterwards. The mechanism is shared; what each rule chooses is which act and which skill.
//
// The case for the shape, measured rather than assumed: across 2,147 session transcripts
// the only skills that ever loaded were the ones a hook demanded. A skill reachable by
// description alone sat at zero, however well the description was written. So a convention
// worth keeping gets an enforcement point, which is the conclusion internal/guard/dir.go
// reached and the one this workspace's own agent instructions already record.
//
// The cost is real and bounds how many of these there should be: each one spends an
// agent's first action on reading, and a deny common enough to be routine is one people
// learn to route around. Three exist. The third is architecture-before-skill.
// The new-directory advisory named its skill in every session that met it.
// The skill still went unloaded. A fourth needs evidence of the same kind.
//
// A load counts for the AGENT that made it, not its session. A skill read into a parent's
// context is not in its child's, so a session-wide mark let every subagent pass on a brief
// it never saw. The markers go through a gate keyed by hookAttribution.skillsKey.

// skillMarker keys a session marker on a skill NAME, so the guard can ask "has this session
// loaded that" without reading the host's transcript.
//
// A marker rather than a lookup in the host's session store: the store is per host, and the
// guard is forbidden from branching on host vocabulary. A marker is magus's own file,
// written by the same gate every advisory uses, and the host's only contribution is telling
// magus that a skill was loaded at all.
func skillMarker(reported string) hint.MarkerKind {
	name := skillNameFromHost(reported)
	if name == "" {
		return ""
	}
	return hint.MarkerKind("skill-" + name)
}

// isSkillName reports whether name is shaped like a skill magus could ship.
//
// A MarkerKind is a FILENAME COMPONENT (hint.MarkerKind says so, and hint.MarkerPath
// interpolates it into filepath.Join without hashing it), and every other kind in the
// tree is a compile-time constant. This one is not: it arrives as a skill name in the
// host's own envelope, so it is the one place a caller outside magus chooses part of a
// path magus then creates directories under, exclusively creates a file at, and sweeps
// with os.Remove. `../` in that name reaches all three outside the advisories directory.
//
// Rejecting beats sanitizing. A name outside this charset cannot name a skill that
// exists: magus's own are lowercase words joined by dashes, and agent.MustSkill resolves
// against the shipped catalog at init. So refusing to record one loses nothing real, and
// the gate it feeds stays denied, which is the correct answer for a skill that did not
// load. Mapping bad characters onto good ones would instead mint a marker that CLEARS a
// gate on input nobody can account for.
func isSkillName(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
		default:
			return false
		}
	}
	return true
}

// skillNameFromHost reduces what a host reported to the bare skill name, or "" when
// nothing in it can be one.
//
// Hosts namespace. A plugin-installed skill arrives as `some-plugin:magus-buzz-lang`,
// and a strict charset alone would reject it, record nothing, and leave the gate denied
// with the reader doing exactly what the message asked. So the last segment is what gets
// matched: it is the skill's own name in every namespaced form, and it still has to pass
// isSkillName, which is what keeps a traversing segment out of the path.
//
// Splitting on ":" and not on "/": a slash is the separator this is defending against,
// and accepting it here would hand back the traversal by the front door.
func skillNameFromHost(reported string) string {
	name := reported
	if i := strings.LastIndex(name, ":"); i >= 0 {
		name = name[i+1:]
	}
	if !isSkillName(name) {
		return ""
	}
	return name
}

// recordSkillLoad marks a skill as loaded for the agent markers is keyed on, and reports
// whether that agent now carries the mark.
//
// NOT MarkFired's own return, which answers "was it already there": a second load of the
// same skill is an ordinary thing for a session to do, and reporting false for it would
// read as a failure to record.
func recordSkillLoad(markers hint.Gate, name string) bool {
	if name == "" || markers.Session() == "" {
		return false
	}
	markers.MarkFired(skillMarker(name))
	loaded := markers.AlreadyFired(skillMarker(name))
	if loaded && skillNameFromHost(name) == retrospectiveSkill.String() {
		markers.MarkFired(retrospectiveOffered)
	}
	return loaded
}

// skillGate spans the repository's checkouts, since an agent keeps its context between
// them. It is empty without a workspace.
func (at location) skillGate(ctx context.Context, who hookAttribution) hint.Gate {
	if at.cacheDir == "" || at.skillCopy != "" || at.workspace == "" {
		return hint.NewGate(cmp.Or(at.skillCopy, at.cacheDir), who.skillsKey())
	}
	gate, err := sessions.SkillGate(at.workspace, who.skillsKey())
	if err == nil {
		return gate
	}
	slog.WarnContext(ctx, "a skill load counts in this checkout alone, as the repository's state directory did not resolve", attr.Error(err), attr.Component("magus shell"))
	return hint.NewGate(at.cacheDir, who.skillsKey())
}

func handleSkillEvent(ctx context.Context, deps Dependencies, req Request, env hookRequest, who hookAttribution) (done, expand bool) {
	if env.NothingToJudge && env.UnjudgedTool == "" {
		if req.DryRun {
			return true, false
		}
		if env.Who.Event == string(types.HookPointCompact) {
			if !req.Observe && !who.conflictingCaller && who.Host != "" && who.Session != "" {
				resetRetrospective(ctx, hookLocation(ctx, deps).skillGate(ctx, who))
			}
			return true, false
		}
	}
	if env.LoadedSkill == "" || req.DryRun {
		return false, false
	}
	recordSkillLoad(hookLocation(ctx, deps).skillGate(ctx, who), env.LoadedSkill)
	return false, req.ObservesSkillLoads && !req.Observe && (env.Read != "" || env.skillEvent)
}

var retrospectiveSkill = agent.MustSkill("magus-workspace-rules")

const retrospectiveOffered hint.MarkerKind = "retrospective"

// A compacted context can use another reminder. The durable record of
// what the agent actually read and all authorization gates stay intact.
func resetRetrospective(ctx context.Context, markers hint.Gate) {
	if markers.CacheDir() == "" || markers.Session() == "" {
		return
	}
	path := hint.MarkerPath(markers.CacheDir(), markers.Session(), retrospectiveOffered)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		slog.WarnContext(ctx, "could not reset the session review reminder", attr.Error(err), attr.Component("magus shell"))
	}
}

// A session review is a read. Offer the evidence workflow once per agent,
// leaving denials, approvals and already loaded skills alone.
func offerRetrospective(markers hint.Gate, workspace, command string, d Dialect, v *verdict.Judgment) {
	if v.Decision != verdict.Defer && v.Decision != verdict.Advise {
		return
	}
	if markers.Session() == "" || markers.CacheDir() == "" || !reviewsSession(command, d) {
		return
	}
	load := fmt.Sprintf("load Skill(%s)", retrospectiveSkill.String())
	dest := "<skills-dir>"
	if file := installedSkillFile(workspace, retrospectiveSkill); file != "" {
		load += " or read " + file
		dest = filepath.ToSlash(filepath.Dir(filepath.Dir(file)))
	}
	text := fmt.Sprintf("To trace decisions and review guard denials, %s. If scripts are missing, preview the install with `%s %s --force --dry-run`.", load, hint.AgentInstall.String(), dest)
	if advice := markers.Once(retrospectiveOffered, text); advice != "" {
		v.Decision = verdict.Advise
		if v.Context != "" {
			v.Context += "\n\n"
		}
		v.Context += advice
	}
}

func reviewsSession(command string, d Dialect) bool {
	calls, ok := ParseCommandsDialect(command, d)
	if !ok {
		return false
	}
	for _, call := range calls {
		if !isMagusInvocation(call) || magusHelpRequest(call.Args) {
			continue
		}
		words := magusSubcommandWords(call.Args)
		if len(words) >= 3 && words[0] == "session" && words[1] == "show" {
			return true
		}
		if len(words) < 2 || words[0] != "buzz" || magusFlag(call.Args, "check", "e", "t", "test") {
			continue
		}
		// Keep -C when the script is relative to the skill directory.
		args := call.Args
		if args[0] != "buzz" {
			args = words
		}
		if file, run := buzzScriptFile(args); run {
			dir := filepath.Dir(file)
			if filepath.Base(dir) == "script" && filepath.Base(filepath.Dir(dir)) == retrospectiveSkill.String() {
				return true
			}
		}
	}
	return false
}

// Offer context after grading. A skill load and an offer of more context
// are separate events, and the offer cannot authorize a read.
func offerSkillContext(ctx context.Context, at location, env hookRequest, who hookAttribution, v *verdict.Judgment) {
	if v.Decision != verdict.Defer && v.Decision != verdict.Advise {
		return
	}
	name := skillNameFromHost(env.LoadedSkill)
	if name == "" || who.Agent == "" || who.Session == "" || who.conflictingCaller {
		return
	}
	markers := at.skillGate(ctx, who)
	key := agentMarkerKind("expanded-skill-", name)
	if markers.AlreadyFired(key) {
		return
	}
	binding := boundJob(who, at)
	if binding.Job == "" || binding.Gone {
		return
	}
	row, ok := leaseRow(ctx, at, binding.Job)
	if !ok || !row.State.Editing() || row.ModelTier == nil || row.ModelTier.Skills != tier.SkillVariantFull {
		return
	}
	// An installed path may identify the skill. Only the embedded
	// catalog can supply the text.
	if env.Read != "" {
		skills, err := agent.LoadHarnessSkills(ctx, at.workspace, who.Host)
		if err != nil || !slices.ContainsFunc(skills.Paths, func(dir string) bool {
			return env.Value == filepath.Join(at.workspace, dir, name, "SKILL.md")
		}) {
			return
		}
	}
	body, err := expandedSkill(name)
	if err != nil {
		body = fmt.Sprintf("magus could not render the expanded guidance for %s: %s", name, err)
	}
	if body == "" || markers.MarkFired(key) || !markers.AlreadyFired(key) {
		return
	}
	v.Decision = verdict.Advise
	if v.Context != "" {
		v.Context += "\n\n"
	}
	v.Context += body
}

func expandedSkill(name string) (string, error) {
	catalog := agent.Default(types.KnowledgeAPIVersion)
	defs, err := catalog.EmbeddedSkills()
	if err != nil {
		return "", err
	}
	for _, def := range defs {
		if def.Name == name {
			skill, err := catalog.Render(def, tier.SkillVariantFull)
			return skill.Body, err
		}
	}
	return "", nil
}

// skillLoaded reports whether the host reported this agent loading the named skill.
func skillLoaded(markers hint.Gate, skill agent.SkillRef) bool {
	return markers.AlreadyFired(skillMarker(skill.String()))
}

// denyUntilSkillLoaded is the shared verdict body: act is what the caller was about to do,
// carries says what the skill holds that the act needs, and skill is what to load.
//
// observesSkillLoads is the difference between a rule and a trap, and it is the caller's to
// pass rather than something this can detect. Only a host whose wiring reports skill loads
// can ever satisfy one of these rules.
//
// Three lines, like every other deny here: what happened, why it matters, what to do.
func denyUntilSkillLoaded(markers hint.Gate, observesSkillLoads bool, workspace string, skill agent.SkillRef, act, carries string) string {
	if !observesSkillLoads {
		return ""
	}
	// No session pointer means no marker can be keyed, so every call in every session would
	// share one bucket: the first denies and the rest pass, which is worse than not asking.
	if markers.Session() == "" {
		return ""
	}
	// No cache dir means no marker can be WRITTEN. hint.Gate refuses to write one and
	// reports every kind unfired, so the load a reader performs records nothing and the
	// next attempt is denied in the same three lines. locateHook returns an empty
	// location whenever the envelope's cwd sits outside a workspace or the cache dir will
	// not resolve, so this is reachable rather than theoretical.
	//
	// It is the same trap observesSkillLoads exists to avoid, arriving by another road: a
	// deny the reader cannot clear by doing what it asks. Standing down is the only honest
	// answer in both.
	if markers.CacheDir() == "" {
		return ""
	}
	if skillLoaded(markers, skill) {
		return ""
	}
	// A skill that no declared location carries cannot be loaded, however the reader tries,
	// so the remedy is the install that puts it there. Observed 2026-09-17: installed copies
	// predating a rename lacked this skill, the deny kept naming it, and the host listed it
	// the turn after `magus agent install` ran.
	if dest, missing := missingSkillInstall(workspace, skill); missing {
		return fmt.Sprintf("%s before the %s skill loaded, and it is not installed in %s; run `%s %s --force`.\n%s\nThen load Skill(%s) and retry.",
			act, skill.String(), dest, hint.AgentInstall.String(), dest, carries, skill.String())
	}
	load := fmt.Sprintf("load Skill(%s)", skill.String())
	if file := installedSkillFile(workspace, skill); file != "" {
		load += " or read " + file
	}
	return fmt.Sprintf("%s before the %s skill loaded; %s, then retry.\n%s", act, skill.String(), load, carries)
}

func installedSkillFile(workspace string, skill agent.SkillRef) string {
	if workspace == "" {
		return ""
	}
	files, err := filepath.Glob(filepath.Join(workspace, ".*", "skills", skill.String(), "SKILL.md"))
	if err != nil || len(files) == 0 {
		return ""
	}
	slices.Sort(files)
	rel, err := filepath.Rel(workspace, files[0])
	if err != nil {
		return ""
	}
	return filepath.ToSlash(rel)
}

// missingSkillInstall reports a workspace-relative skill directory that holds a magus install
// but not this skill, which is the shape a stale install takes. A workspace with no install
// at all reports nothing: that reader loads skills from somewhere magus does not know about,
// and telling them to install would be a guess.
//
// It looks under `<root>/.*/skills`, the one layout every host magus installs for shares,
// rather than through harness descriptors: a workspace may declare its harnesses as spells
// the descriptor loader does not read, and the guard may not name a host.
func missingSkillInstall(workspace string, skill agent.SkillRef) (string, bool) {
	if workspace == "" {
		return "", false
	}
	dirs, err := filepath.Glob(filepath.Join(workspace, ".*", "skills"))
	if err != nil {
		return "", false
	}
	slices.Sort(dirs)
	for _, dir := range dirs {
		if !hasMagusSkill(dir) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, skill.String(), "SKILL.md")); os.IsNotExist(err) {
			rel, relErr := filepath.Rel(workspace, dir)
			if relErr != nil {
				return "", false
			}
			return filepath.ToSlash(rel), true
		}
	}
	return "", false
}

func hasMagusSkill(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		return e.IsDir() && strings.HasPrefix(e.Name(), "magus-")
	})
}
