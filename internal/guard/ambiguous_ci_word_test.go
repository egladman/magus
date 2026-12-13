package guard

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/text/ambiguity"
)

func TestAssumesCIWord(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		"./magus affected ci",
		"magus run ci .",
		"magus --root /ws affected ci",
		"gh run list",
		"gh pr checks",
		"act -l",
		"cat .github/workflows/ci.yaml",
		"rg fail .github/workflows",
	} {
		assert.Truef(t, assumesCIWord(line), "%q picks magus ci or host CI/CD", line)
	}
	for _, line := range []string{
		"./magus affected list",
		"./magus run test .",
		"gh pr view",
		"cat README.md",
		"ls",
	} {
		assert.Falsef(t, assumesCIWord(line), "%q picks neither", line)
	}
}

func TestAmbiguousCIWordDeniesAssumingCall(t *testing.T) {
	s := newArchSession(t, strict(testDependencies()), true)

	assert.NotEqual(t, verdict.Deny, s.bash("", "./magus affected ci").Decision, "no ambiguous ci word yet")

	v := s.message("get ci passing")
	assert.Equal(t, verdict.Defer, v.Decision, "a message is recorded, never judged")

	v = s.bash("", "./magus affected ci")
	require.Equal(t, []string{string(verdict.Deny), string(denyRuleAmbiguousCIWord)}, []string{string(v.Decision), v.Rule})
	assert.Contains(t, v.Reason, "ambiguous")

	v = s.bash("", "gh run list")
	require.Equal(t, []string{string(verdict.Deny), string(denyRuleAmbiguousCIWord)}, []string{string(v.Decision), v.Rule})

	v = s.write("", ".github/workflows/ci.yaml")
	require.Equal(t, []string{string(verdict.Deny), string(denyRuleAmbiguousCIWord)}, []string{string(v.Decision), v.Rule})

	assert.NotEqual(t, verdict.Deny, s.bash("", "./magus affected list").Decision, "a non-ci call is untouched")

	v = s.message("I mean affected ci, the magus gate")
	assert.Equal(t, verdict.Defer, v.Decision)

	assert.NotEqual(t, verdict.Deny, s.bash("", "./magus affected ci").Decision, "a clarifying message clears the gate")
}

func TestGitHubCIClearsTheWord(t *testing.T) {
	t.Parallel()
	assert.False(t, ambiguity.CI("check GitHub CI") >= 0)
	assert.True(t, ambiguity.CI("check ci") >= 0)
}

func TestAmbiguousCIWordDenialNamesClearingPhrases(t *testing.T) {
	s := newArchSession(t, strict(testDependencies()), true)
	s.message("get ci passing")
	v := s.bash("", "./magus affected ci")
	require.Equal(t, verdict.Deny, v.Decision)
	assert.Contains(t, v.Reason, "`magus ci`")
	assert.Contains(t, v.Reason, "`GitHub Actions`")
	assert.Contains(t, v.Reason, "question dialog")
}

func TestAmbiguousCIWordStaysClearWhenMessageClarifies(t *testing.T) {
	s := newArchSession(t, strict(testDependencies()), true)

	v := s.message(`we need to get "affected ci" passing`)
	assert.Equal(t, verdict.Defer, v.Decision)

	assert.NotEqual(t, verdict.Deny, s.bash("", "./magus affected ci").Decision,
		"a message that already names the magus target never arms the rule")
}

type CIWordTypedOnlySuite struct {
	suite.Suite
}

func TestCIWordTypedOnly(t *testing.T) {
	suite.Run(t, new(CIWordTypedOnlySuite))
}

func (s *CIWordTypedOnlySuite) TestANameHoldingCIIsNotTheWord() {
	s.False(ambiguity.CI("ci-1a-cache = local_53d93076 (needs the user)") >= 0)
	s.False(ambiguity.CI("on feat/ci-1a-cache-477871") >= 0)
	s.False(ambiguity.CI("read .github/ci.yml") >= 0)
	s.False(ambiguity.CI("the job my-ci finished") >= 0)
}

func (s *CIWordTypedOnlySuite) TestTheBareWordStillArms() {
	s.True(ambiguity.CI("is ci green.") >= 0)
	s.True(ambiguity.CI("`ci` failed") >= 0)
	s.True(ambiguity.CI("ci, then push") >= 0)
}

func (s *CIWordTypedOnlySuite) TestAHostReminderNeverArms() {
	session := newArchSession(s.T(), strict(testDependencies()), true)
	session.message("<system-reminder>\nLinked sessions now: ci-1a-cache = local_53d9 (needs the user). Is ci red?\n</system-reminder>\n\n" +
		"<side-sessions-event>fix ci now</side-sessions-event>")
	s.NotEqual(verdict.Deny, session.bash("", "gh pr checks").Decision, "text the host wrapped is not the person's")
}

func (s *CIWordTypedOnlySuite) TestTypedTextBesideAReminderStillArms() {
	session := newArchSession(s.T(), strict(testDependencies()), true)
	session.message("<system-reminder>\nnothing here\n</system-reminder>\nget ci passing")
	s.Equal(string(denyRuleAmbiguousCIWord), session.bash("", "gh pr checks").Rule)
}

func (s *CIWordTypedOnlySuite) TestPersonTypedDropsAnUnclosedEnvelope() {
	s.Equal("ask ", personTyped("ask <task-notification>ci failed"))
	s.Equal("keep <b>this</b>", personTyped("keep <b>this</b>"))
}
