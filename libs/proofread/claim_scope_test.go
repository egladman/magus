package proofread

import "testing"

func TestClaimKeepsEvidenceInItsSentence(t *testing.T) {
	runDecisionCases(t, RuleClaim, []textCase{
		{"next sentence", KindReviewReply, "Startup drops to 260ms. See [run](https://example.com).", []string{"1:260ms:advise"}},
		{"previous sentence", KindReviewReply, "Δ [run](https://example.com). Startup drops to 260ms.", []string{"1:260ms:advise"}},
		{"bare URL before", KindReviewReply, "See https://example.com. Startup drops to 260ms.", []string{"1:260ms:advise"}},
		{"autolink after", KindReviewReply, "Startup drops to 260ms. See <https://example.com>.", []string{"1:260ms:advise"}},
		{"same sentence", KindReviewReply, "Δ [run](https://example.com) reports startup at 260ms.", nil},
		{"wrapped citation", KindReviewReply, "Startup drops to 260ms\n(https://example.com).", nil},
		{"same item", KindReviewReply, "- Startup drops to 260ms.\n  See [run](https://example.com).", nil},
		{"separate item", KindReviewReply, "- Startup drops to 260ms.\n- See [run](https://example.com).", []string{"1:260ms:advise"}},
		{"hidden", KindReviewReply, "Startup drops to 260ms <!-- https://example.com -->.", []string{"1:260ms:advise"}},
		{"inline code", KindReviewReply, "Startup drops to 260ms. See `run`.", []string{"1:260ms:advise"}},
	})
}

func TestClaimFiniteSample(t *testing.T) {
	runDecisionCases(t, RuleClaim, []textCase{
		{"guarantee", KindReviewReply, "The test passed 50 of 50 local runs, so it can never flake again.",
			[]string{"1:never flake again:advise"}},
		{"scope in item", KindReviewReply, "- `Smoke` passed 12 trials, so it always works. See #123.",
			[]string{"1:always works:advise"}},
		{"cited", KindReviewReply, "`Smoke` passed 12 trials, therefore it works on all platforms.",
			[]string{"1:on all platforms:advise"}},
		{"bounded", KindReviewReply, "`Smoke` passed 12 of 12 local runs.", nil},
		{"requirement", KindReviewReply, "`Smoke` passed 12 trials, so it must always run before release.", nil},
		{"limit", KindReviewReply, "Not measured on Linux, where `Smoke` passed 12 trials, so it always works.", nil},
		{"separate", KindReviewReply, "`Smoke` passed 12 trials. The server must always ack.", nil},
		{"quoted", KindReviewReply, "`Smoke` passed 12 trials. The old wording was “it never fails”.", nil},
	})
}

func TestClaimLeavesMentionsAndInstructions(t *testing.T) {
	shipEvidence(t)

	for _, text := range []string{
		"The old label said “latency rose from 7 ms to 4 ms in production.”",
		"- `Smoke` ran 12 trials. The suite is mandatory, so it always runs.",
		"We saw failures in 12 trials, so always close the pool.",
		"A failure occurred in 12 trials, so never reuse the handle.",
		"The report said “we ran 12 trials, so it always works.”",
	} {
		if got := JudgeText(text, KindReviewReply, WithOnly(RuleClaim)); len(got) > 0 {
			t.Errorf("%q: %+v", text, got)
		}
	}
}

func TestClaimStatedDirection(t *testing.T) {
	runDecisionCases(t, RuleClaim, []textCase{
		{"up", KindReviewReply, "Median latency rose from 12.5ms to 8ms (`bench`).", []string{"1:rose from 12.5ms to 8ms:advise"}},
		{"down", KindReviewReply, "The queue shrank from 14 requests to 21 requests.", []string{"1:shrank from 14 requests to 21 requests:advise"}},
		{"different units", KindReviewReply, "`bench` fell from 1 s to 980 ms.", nil},
		{"unit case", KindReviewReply, "`bench` fell from 1 MB to 980 kB.", nil},
		{"different dimensions", KindReviewReply, "`bench` fell from 2 ms to 10 requests.", nil},
		{"trailing decimal", KindReviewReply, "`bench` fell from 1.20 s to 1.2 s.", nil},
		{"consistent", KindReviewReply, "`bench` increased from 1.1% to 2.1%.", nil},
		{"not asserted", KindReviewReply, "Not verified whether `bench` rose from 7 ms to 4 ms.", nil},
		{"quoted", KindReviewReply, "The old label said \"latency rose from 7 ms to 4 ms\".", nil},
	})
}
