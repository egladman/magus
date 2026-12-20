package guard

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
)

// The phrasings these came from are messages people actually sent, verbatim where quoted.
func TestAsksArchitectureMatchesRealPhrasings(t *testing.T) {
	t.Parallel()
	for _, prompt := range []string{
		"make sure this respects our current architecture patterns",
		"respecting the current like application boundaries",
		"why do we need a new package called audit package?",
		"the architecture skill should be able to catch all these crazy imports and the sprawl",
		"What do you need to do with the blast radius stuff?",
		"where should the retry helper live?",
		"Where does this belong",
		"is there an import cycle between job and guard",
		"we have a circular dependency somewhere in internal/",
		"fold the helper into the existing package",
		"extract this into its own module",
		"does this fit our conventions",
		"the coupling between cache and graph is too tight",
		"reorganize internal/ so the layering is obvious",
		"that's a god object now",
		"what's the fan-out of this change",
		"co-locate the tests with the code",
		"the ARCHITECTURAL decision record",
	} {
		assert.Truef(t, asksArchitecture(prompt), "%q is a structure question", prompt)
	}
}

// Seen in transcripts as false positives: the same word meaning an instruction set, or a
// figure to redraw.
func TestAsksArchitectureIgnoresCPUsAndDiagrams(t *testing.T) {
	t.Parallel()
	for _, prompt := range []string{
		"build the release for the arm64 architecture",
		"what is the platform architecture of the CI runner?",
		"which architecture is this binary, amd64?",
		"update the architecture diagram in the docs",
		"redraw the architecture diagrams for the release",
		"fix the flaky cache test",
		"this is important: run the gate",
		"respect the deadline",
	} {
		assert.Falsef(t, asksArchitecture(prompt), "%q is not a structure question", prompt)
	}
	assert.True(t, asksArchitecture("update the architecture diagram, and check the imports"),
		"a cut phrase leaves the rest of the message to match on its own terms")
}

// archSession drives one Claude Code session through Judge: messages, Bash calls, writes and
// skill loads, each from the root (agent "") or a subagent.
type archSession struct {
	t        *testing.T
	at       location
	deps     Dependencies
	session  string
	observes bool
}

func newArchSession(t *testing.T, deps Dependencies, observes bool) archSession {
	t.Helper()
	testkit.Isolate(t)
	root := inWorkspace(t)
	// This fixture isolates skill and message rules on the same edit.
	if deps.Builtins == nil {
		deps.Builtins = map[string]builtin.Setting{}
	}
	deps.Builtins[string(denyRuleAgentAuthoring)] = builtin.Setting{Decision: builtin.Off}
	return archSession{
		t:        t,
		at:       location{cacheDir: t.TempDir(), workspace: root, dir: root},
		deps:     deps,
		session:  "8f2c6a1e-3b7d-4c55-9e0a-5d1f2b9c7e41",
		observes: observes,
	}
}

func (s archSession) judge(event string) verdict.Judgment {
	return Judge(s.testContext(), s.deps, Request{Input: event, Host: "claude-code", Form: "buzz", ObservesSkillLoads: s.observes})
}

func (s archSession) message(text string) verdict.Judgment {
	return Judge(s.testContext(), s.deps, Request{Input: text, Message: true, Host: "claude-code", Form: "buzz", Session: s.session})
}

func (s archSession) head(agentID string) string {
	head := fmt.Sprintf("{\"session_id\":\"%s\",\"hook_event_name\":\"PreToolUse\",", s.session)
	if agentID != "" {
		head += fmt.Sprintf("\"agent_id\":\"%s\",", agentID)
	}
	return head
}

func (s archSession) bash(agentID, command string) verdict.Judgment {
	return s.judge(fmt.Sprintf("%s\"tool_name\":\"Bash\",\"tool_input\":{\"command\":\"%s\"}}", s.head(agentID), command))
}

func (s archSession) write(agentID, path string) verdict.Judgment {
	return s.judge(fmt.Sprintf("%s\"tool_name\":\"Write\",\"tool_input\":{\"file_path\":\"%s\",\"content\":\"package x\\n\"}}", s.head(agentID), path))
}

func (s archSession) load(agentID, skill string) {
	s.t.Helper()
	require.Equal(s.t, verdict.Defer, s.judge(fmt.Sprintf("%s\"tool_name\":\"Skill\",\"tool_input\":{\"skill\":\"%s\"}}", s.head(agentID), skill)).Decision)
}

// requireArchitectureDeny checks the decision and the rule. A repeat deny in one session is
// shortened to a line and a ref, so the reason's text is checked once, on the first.
func requireArchitectureDeny(t *testing.T, v verdict.Judgment, msgAndArgs ...any) {
	t.Helper()
	require.Equal(t, []string{string(verdict.Deny), string(denyArchitectureUnbriefed)}, []string{string(v.Decision), v.Rule}, msgAndArgs...)
}

// requireArchitectureAdvice checks that a read is advised and never refused.
func requireArchitectureAdvice(t *testing.T, v verdict.Judgment, msgAndArgs ...any) {
	t.Helper()
	require.Equal(t, []string{string(verdict.Advise), string(denyArchitectureUnbriefed)}, []string{string(v.Decision), v.Rule}, msgAndArgs...)
}

func TestArchitectureUnbriefedDeniesAfterAStructureMessage(t *testing.T) {
	s := newArchSession(t, strict(testDependencies()), true)

	assert.NotEqual(t, verdict.Deny, s.bash("", "ls").Decision, "no structure question, nothing to read first")

	v := s.message("does this respect our current architecture patterns?")
	assert.Equal(t, verdict.Defer, v.Decision, "a message is recorded, never judged")
	assert.Empty(t, v.Context, "and nothing is said back")

	v = s.bash("", "ls")
	requireArchitectureAdvice(t, v, "a read of the workspace is advised, never refused")
	assert.Contains(t, v.Context,
		"acting on an architecture question before the magus-architecture-review skill loaded; load Skill(magus-architecture-review), then retry.")
	v = s.write("", "notes.txt")
	requireArchitectureDeny(t, v, "a write waits on the load")
	assert.Contains(t, v.Reason, "acting on an architecture question before the magus-architecture-review skill loaded")

	s.load("", architectureSkill.String())
	assert.NotEqual(t, verdict.Deny, s.bash("", "ls").Decision, "the load clears the gate")
}

func TestArchitectureUnbriefedIgnoresAnOrdinaryMessage(t *testing.T) {
	s := newArchSession(t, strict(testDependencies()), true)
	s.message("fix the flaky cache test")
	assert.NotEqual(t, verdict.Deny, s.bash("", "ls").Decision)
}

func TestArchitectureUnbriefedStandsDownWhereLoadsAreNotObserved(t *testing.T) {
	s := newArchSession(t, strict(testDependencies()), false)
	s.message("why do we need a new package called audit package?")
	assert.NotEqual(t, verdict.Deny, s.bash("", "ls").Decision,
		"a wiring that reports no loads could never clear it")
}

func TestArchitectureUnbriefedClearsOnTheFullTwin(t *testing.T) {
	s := newArchSession(t, strict(testDependencies()), true)
	s.message("check the blast radius of this")
	s.load("", agent.FullTwinName(architectureSkill.String()))
	assert.NotEqual(t, verdict.Deny, s.bash("", "ls").Decision)
}

// A load counts for the context it was read into. A parent's load leaves its subagent
// unbriefed, and a subagent's load leaves its parent unbriefed.
func TestArchitectureUnbriefedCountsLoadsPerAgent(t *testing.T) {
	s := newArchSession(t, strict(testDependencies()), true)
	s.message("respecting the current like application boundaries")

	s.load("", architectureSkill.String())
	assert.NotEqual(t, verdict.Deny, s.bash("", "ls").Decision, "the root loaded it")
	requireArchitectureDeny(t, s.write("a1b2c3", "notes.txt"), "the parent's load is not the child's")

	s.load("a1b2c3", architectureSkill.String())
	assert.NotEqual(t, verdict.Deny, s.write("a1b2c3", "notes.txt").Decision, "the child loaded it itself")
	requireArchitectureDeny(t, s.write("d4e5f6", "notes.txt"), "a sibling is briefed by its own load only")
}

func TestASubagentLoadDoesNotBriefItsParent(t *testing.T) {
	s := newArchSession(t, strict(testDependencies()), true)
	s.message("the architecture skill should be able to catch all these crazy imports and the sprawl")
	s.load("a1b2c3", architectureSkill.String())
	requireArchitectureDeny(t, s.write("", "notes.txt"))
}

func TestArchitectureUnbriefedGatesANewDirectory(t *testing.T) {
	s := newArchSession(t, strict(testDependencies()), true)

	v := s.write("", filepath.Join("kvdir", "kvdir.go"))
	requireArchitectureDeny(t, v, "creating a directory draws a boundary whatever was asked")
	assert.Contains(t, v.Reason, "creating the new directory `kvdir`")

	assert.NotEqual(t, verdict.Deny, s.write("", "main.go").Decision, "a file in an existing directory is not a boundary")

	s.load("", architectureSkill.String())
	v = s.write("", filepath.Join("kvdir", "kvdir.go"))
	assert.Equal(t, verdict.Advise, v.Decision)
	assert.NotContains(t, v.Context, "load the magus-architecture-review")
	assert.Contains(t, v.Context, "guard index is unavailable", "loading the skill cannot answer a placement question")
}

func TestANewDirectoryStillAdvisesWhereLoadsAreNotObserved(t *testing.T) {
	s := newArchSession(t, strict(testDependencies()), false)
	v := s.write("", filepath.Join("kvdir", "kvdir.go"))
	assert.Equal(t, []string{string(verdict.Advise), string(advisoryNewSourceDir)}, []string{string(v.Decision), v.Rule})
	assert.Contains(t, v.Context, "guard index is unavailable")

	populate(t, s.at.workspace, "kvdir", "reader.other")
	v = s.write("", "kvdir/reader_test.other")
	assert.Contains(t, v.Context, "reader_test.other")
	assert.NotContains(t, v.Context, "Name it against")
	assert.NotContains(t, s.write("", "kvdir/reader.other").Context, "Placement")
	assert.NotContains(t, s.write("", "kvdir/fixtures/input.other").Context, "Placement")
}

// Shipped default: a workspace that sets nothing is told once, and never refused.
func TestArchitectureUnbriefedAdvisesOnceWhenSetToAdvise(t *testing.T) {
	s := newArchSession(t, advising(testDependencies(), string(denyArchitectureUnbriefed)), true)
	s.message("where should the retry helper live?")

	v := s.bash("", "ls")
	assert.Equal(t, []string{string(verdict.Advise), string(denyArchitectureUnbriefed)}, []string{string(v.Decision), v.Rule})
	assert.Contains(t, v.Context, "magus-architecture-review")
	assert.NotEqual(t, string(denyArchitectureUnbriefed), s.bash("", "ls").Rule, "said once per session")
}

func TestAMessageIsNeverRecordedOnADryRun(t *testing.T) {
	s := newArchSession(t, strict(testDependencies()), true)
	v := Judge(s.testContext(), s.deps, Request{Input: "check the blast radius", Message: true, DryRun: true,
		Host: "claude-code", Form: "buzz", Session: s.session})
	assert.Equal(t, verdict.Defer, v.Decision)
	assert.NotEqual(t, verdict.Deny, s.bash("", "ls").Decision)
}

func TestArchitectureUnbriefedFiresOnlyOnAProbeOfSource(t *testing.T) {
	s := newArchSession(t, strict(testDependencies()), true)
	s.message("does this respect our current architecture patterns?")

	assert.NotEqual(t, verdict.Deny, s.bash("", "wc -l main.go").Decision, "counting lines probes no structure")
	assert.NotEqual(t, verdict.Deny, s.bash("", "cat /var/memory/MEMORY.md").Decision, "a memory file is outside the workspace")
	assert.NotEqual(t, verdict.Deny, s.bash("", "ls /var/memory").Decision, "so is a listing of its directory")
	requireArchitectureAdvice(t, s.bash("", "grep -rn handler ."), "a search of the workspace reads its structure")
	assert.NotEqual(t, verdict.Deny, s.bash("", "ls internal").Decision, "a listing of it is advised once, never refused")
}

func TestArchitectureUnbriefedIgnoresAgentSkillDirectories(t *testing.T) {
	s := newArchSession(t, strict(testDependencies()), true)
	s.message("does this respect our current architecture patterns?")
	for _, command := range []string{
		"cat .agents/skills/magus-multi-agent/SKILL.md",
		"ls .opencode/skills",
		"grep -rn job .agents",
	} {
		assert.Equal(t, verdict.Defer, s.bash("", command).Decision, command)
	}
	requireArchitectureAdvice(t, s.bash("", "ls internal"), "source is still advised")
}

func TestArchitectureUnbriefedNeverDeniesARead(t *testing.T) {
	s := newArchSession(t, strict(testDependencies()), true)
	s.message("does this respect our current architecture patterns?")
	for _, command := range []string{
		"cat docs/design/refusals.md",
		"cat internal/guard/guard.go",
		"sed -n 1,20p internal/guard/guard.go",
		"head -5 docs/design.md",
		"ls internal",
		"grep -rn handler .",
	} {
		assert.NotEqual(t, verdict.Deny, s.bash("", command).Decision, command)
	}
}

// A write outside the workspace asks for no skill. A read-only agent
// keeps its Skill tool, so it is asked like any other.
func TestSkillDemandsSkipWritesNoSkillCouldBrief(t *testing.T) {
	s := newArchSession(t, strict(testDependencies()), true)
	s.message("does this respect our current architecture patterns?")
	report := filepath.Join(t.TempDir(), "scratchpad", "report.md")
	scratchpad := s.write("", report)
	assert.Equal(t, []string{string(verdict.Defer), ""}, []string{string(scratchpad.Decision), scratchpad.Rule}, "a scratchpad report is outside the workspace")
	requireArchitectureDeny(t, s.write("", "notes.txt"), "a write inside the workspace still waits on the load")

	scout := func(path string) verdict.Judgment {
		return s.judge(fmt.Sprintf(`{"session_id":%q,"hook_event_name":"PreToolUse","agent_id":"s9","agent_type":"magus-scout","tool_name":"Write","tool_input":{"file_path":%q,"content":"x\n"}}`, s.session, path))
	}
	requireArchitectureDeny(t, scout("notes.txt"), "a read-only agent can load the skill, so it is asked")
}

// A deleted declaration adds no structure. A replacement still does.
func TestDeletingDeclarationsIsNotArchitecture(t *testing.T) {
	t.Parallel()
	assert.True(t, removesOnly(writeFields{OldText: "var unusedEmbed = 1\n"}), "a deleted declaration")
	assert.True(t, removesOnly(writeFields{Edits: []textEdit{
		{OldText: "var a = 1\n"}, {OldText: "var b = 2\n", NewText: "\n"},
	}}), "every edit deletes")
	assert.False(t, removesOnly(writeFields{OldText: "var a = 1\n", NewText: "var b = 2\n"}), "a replacement adds text")
	assert.False(t, removesOnly(writeFields{Edits: []textEdit{{OldText: "var a = 1\n"}, {OldText: "x", NewText: "y"}}}), "one edit adds text")
	assert.False(t, removesOnly(writeFields{Content: "package x\n"}), "a whole-file write adds content")
	assert.False(t, removesOnly(writeFields{}), "an empty write removes nothing")
}

func TestSkillsKeyNestsTheAgentUnderItsSession(t *testing.T) {
	t.Parallel()
	root := hookAttribution{Host: "claude-code", Form: "buzz", Session: "s1"}
	child := root
	child.Agent = "a/1"
	assert.Equal(t, root.factsKey(), root.skillsKey(), "the root's loads are the session's, as they always were")
	assert.Equal(t, "claude-code/s1/agent/a%2F1", child.skillsKey())
	assert.NotEqual(t, child.callerKey(), child.skillsKey())
	assert.Empty(t, hookAttribution{Host: "claude-code", Agent: "a1"}.skillsKey(), "no session keys nothing")
}

// ArchitectureVocabularySuite pins words that alone ask no structure question.
type ArchitectureVocabularySuite struct {
	suite.Suite
}

func TestArchitectureVocabularySuite(t *testing.T) {
	suite.Run(t, new(ArchitectureVocabularySuite))
}

func (s *ArchitectureVocabularySuite) TestBareDomainsAndLayersAskNothing() {
	s.False(asksArchitecture("drop the unread vars from the image layers and the domain list"))
}

type ArchitectureJobReadSuite struct {
	suite.Suite
	session archSession
}

func TestArchitectureJobReadSuite(t *testing.T) {
	suite.Run(t, new(ArchitectureJobReadSuite))
}

func (s *ArchitectureJobReadSuite) SetupTest() {
	s.session = newArchSession(s.T(), strict(testDependencies()), true)
	s.session.message("does this respect our current architecture patterns?")
}

func (s *ArchitectureJobReadSuite) TestDescribeJobIsNotAProbe() {
	s.NotEqual(verdict.Deny, s.session.bash("", "./magus describe job scratch-workspace-guard").Decision)
}

func (s *ArchitectureJobReadSuite) TestDescribeJobInAnotherCheckoutIsNotAProbe() {
	s.NotEqual(verdict.Deny, s.session.bash("", "cd internal && ./magus describe job scratch-workspace-guard").Decision)
}

func (s *ArchitectureJobReadSuite) TestDescribeJobBesideASourceListingStillIs() {
	requireArchitectureAdvice(s.T(), s.session.bash("", "./magus describe job scratch-workspace-guard; ls internal"))
}

func (s *ArchitectureJobReadSuite) TestASearchOfTheWorkspaceStillIs() {
	requireArchitectureAdvice(s.T(), s.session.bash("", "grep -rn handler ."))
}

func (s archSession) testContext() context.Context {
	return withSecrets(WithLocation(s.t.Context(), s.at.cacheDir, s.at.workspace, s.at.dir))
}
