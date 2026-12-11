package guard

import (
	"fmt"

	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/types"
)

// reply is a stop whose last message is text.
func (s *StopRuleSuite) reply(text string, again bool) string {
	return s.stop("Stop", map[string]any{"last_assistant_message": text, "stop_hook_active": again})
}

func (s *StopRuleSuite) TestAReplyHandingOverADeniedCommandIsRefused() {
	v := s.judge(Dependencies{}, s.reply("Run this yourself:\n\n```bash\ngit add -A\n```\n", false))
	s.Contains(v.Reason, "this reply hands the person `git add -A`")
	v.Reason = ""
	s.Equal(verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleBriefCommand)}, v)
}

func (s *StopRuleSuite) TestASecondStopLetsAHandedCommandThrough() {
	v := s.judge(Dependencies{}, s.reply("```bash\ngit add -A\n```\n", true))
	s.NotEqual(verdict.Deny, v.Decision)
}

func (s *StopRuleSuite) TestAHandedBlockShownToForbidItPasses() {
	v := s.judge(Dependencies{}, s.reply("Never run this:\n```bash\ngit add -A\n```\n", false))
	s.NotEqual(verdict.Deny, v.Decision)
}

func (s *StopRuleSuite) TestAHandedAllowedCommandAndProsePass() {
	v := s.judge(Dependencies{}, s.reply("Done. `git add -A` was refused, so:\n\n```bash\ngit status\n```\n", false))
	s.NotEqual(verdict.Deny, v.Decision)
}

// message is the person's next prompt in the fixture's session.
func (s *StopRuleSuite) message() {
	Judge(s.testContext(), Dependencies{}, Request{Host: "claude-code", Session: "8f2c6a1e", Message: true, Input: "thanks, ran it"})
}

func (s *StopRuleSuite) TestTwoHandedBlocksAreRefusedAndNameOneScript() {
	v := s.judge(Dependencies{}, s.reply("First:\n\n```bash\ngit status\n```\n\nThen:\n\n```bash\ngit log -1\n```\n", false))
	s.Contains(v.Reason, "2 shell blocks")
	s.Contains(v.Reason, "magus buzz <script>")
	v.Reason = ""
	s.Equal(verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleReplyBlocks)}, v)
}

func (s *StopRuleSuite) TestOneBlockJoiningStepsPasses() {
	v := s.judge(Dependencies{}, s.reply("```bash\ngit status && git log -1\n```\n", false))
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *StopRuleSuite) TestOneBlockRunningAShellScriptIsRefusedAndNamesBuzz() {
	for _, block := range []string{
		"sh /private/tmp/claude-501/s/1/scratchpad/land.sh",
		"bash hack/dev/bootstrap.sh --fast",
		"/private/tmp/scratchpad/rebase.sh",
	} {
		v := s.judge(Dependencies{}, s.reply(fmt.Sprintf("Run it:\n\n```bash\n%s\n```\n", block), false))
		s.Equal(string(denyRuleReplyBlocks), v.Rule, block)
		s.Contains(v.Reason, "a shell script to run", block)
		s.Contains(v.Reason, "`magus buzz <script> [-- args]`", block)
		s.NotContains(v.Reason, "also pass", block)
	}
}

func (s *StopRuleSuite) TestOneBlockOfSeveralCommandsIsRefused() {
	v := s.judge(Dependencies{}, s.reply("```bash\ngit fetch origin\ngit status\n```\n", false))
	s.Equal(string(denyRuleReplyBlocks), v.Rule, v.Reason)
	s.Contains(v.Reason, "a shell script of 2 commands")
}

func (s *StopRuleSuite) TestOneBlockRunningAScriptWithArgsPasses() {
	v := s.judge(Dependencies{}, s.reply("```bash\n./magus buzz hack/dev/bootstrap-worktree.buzz -- --job j\n```\n", false))
	s.NotEqual(string(denyRuleReplyBlocks), v.Rule, v.Reason)
}

func (s *StopRuleSuite) TestASecondHandingStopIsRefusedUntilThePersonAnswers() {
	s.NotEqual(verdict.Deny, s.judge(Dependencies{}, s.reply("```bash\ngit status\n```\n", false)).Decision)
	v := s.judge(Dependencies{}, s.reply("Next:\n\n```bash\ngit log -1\n```\n", false))
	s.Equal(string(denyRuleReplyBlocks), v.Rule, v.Reason)
	s.Contains(v.Reason, "2 steps handed one at a time")

	s.message()
	v = s.judge(Dependencies{}, s.reply("```bash\ngit log -1\n```\n", false))
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *StopRuleSuite) TestAStopHandingNothingEndsTheSequence() {
	s.judge(Dependencies{}, s.reply("```bash\ngit status\n```\n", false))
	s.judge(Dependencies{}, s.reply("Done.", false))
	v := s.judge(Dependencies{}, s.reply("```bash\ngit log -1\n```\n", false))
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *StopRuleSuite) TestABlockShownToForbidItIsNotCounted() {
	v := s.judge(Dependencies{}, s.reply("Never run this:\n```bash\ngit clean -fdx\n```\nRun this:\n```bash\ngit status\n```\n", false))
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *StopRuleSuite) TestASecondStopLetsHandedBlocksThrough() {
	v := s.judge(Dependencies{}, s.reply("```bash\ngit status\n```\n```bash\ngit log -1\n```\n", true))
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *StopRuleSuite) TestASubagentsHandedBlockLeavesTheRootUnpending() {
	transcript := writeTranscript(s.T())
	s.judge(Dependencies{}, s.stop("SubagentStop", map[string]any{"agent_id": "a05d44b006f8f68af", "agent_transcript_path": transcript,
		"last_assistant_message": "```bash\ngit status\n```\n"}))
	v := s.judge(Dependencies{}, s.reply("```bash\ngit log -1\n```\n", false))
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *StopRuleSuite) TestTheStopRuleReadsTheHandedBlocks() {
	s.judge(Dependencies{}, s.reply("```bash\ngit status\n```\n", true))
	probe := &stopRuleProbe{}
	s.judge(Dependencies{StopRule: probe.rule()}, s.reply("```bash\ngit add -A\n```\n", true))
	req := s.asked(probe)
	s.True(req.ShellBlocksPending)
	s.Equal([]types.ShellBlock{{Text: "git add -A", Decision: verdict.Deny, Rule: "stage-all"}}, req.ShellBlocks)
}

func (s *StopRuleSuite) TestAgentOnlyRulesNeverRefuseAHandedCommand() {
	for _, rule := range []denyRuleName{denyRuleStaleBinary, denyRuleOrchestratorGroundwork, denyRuleLeaseVCS, denyRuleSpawnWaiter, denyRuleNeedsApproval, denyRuleAgentSignOff, denyRuleCredentialVerb} {
		s.True(agentOnlyRule(string(rule)), rule)
	}
	for _, rule := range []denyRuleName{denyRuleRawTool, denyRuleSiblingCheckout, denyRuleOutputPipe, denyRuleStageAll} {
		s.False(agentOnlyRule(string(rule)), rule)
	}
}

func (s *StopRuleSuite) TestARuleNoRowCarriesRefusesAHandedCommand() {
	s.False(agentOnlyRule(workspaceShellPrefix + "root-only"))
	s.False(agentOnlyRule("spawn-not-a-rule"))
}
