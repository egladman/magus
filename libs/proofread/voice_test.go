package proofread

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// textCase judges text of one kind and keeps only the findings of rule, so
// a case sees what its own rule makes of the text.
type textCase struct {
	name string
	kind Kind
	text string
	want []string
}

// matches renders each finding as `line:match`, the two facts a case pins.
func matches(findings []Finding, rule Rule) []string {
	var out []string

	for _, f := range findings {
		if f.Rule == rule {
			out = append(out, strconv.Itoa(f.Line)+":"+f.Match)
		}
	}

	return out
}

func runTextCases(t *testing.T, rule Rule, cases []textCase) {
	t.Helper()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := matches(JudgeText(tc.text, tc.kind, houseOn), rule)
			if !slices.Equal(got, tc.want) {
				t.Errorf("%s findings:\n got %q\nwant %q", rule, got, tc.want)
			}
		})
	}
}

// pr is a pull request with a title and a lead long enough to pass
// lead-context, followed by body.
func pr(body string) string {
	return "fix(cache): keep the key stable\n" +
		"A cached replay missed whenever two workers raced on the key, so the cache key now " +
		"sorts its inputs before hashing.\n\n" + body
}

func TestReplyVoiceReportsTextAnsweringAnUnseenPrompt(t *testing.T) {
	runTextCases(t, RuleReplyVoice, []textCase{
		{"an opener", KindReference, "This change adds a flag. Here's how it works.", []string{"1:This change", "1:Here's"}},
		{"an opener after a list marker", KindReference, "- I've moved the cache.", []string{"1:I've"}},
		{"this before a verb names the code", KindReference, "This holds the key stable.", nil},
		{"a conversation", KindReference, "The cap is 60 words, as discussed.", []string{"1:as discussed"}},
		{"feedback addressed", KindChangeDescription, pr("- Addresses review feedback on the cap."), []string{"4:Addresses review feedback"}},
		// docs/reference/codes/magusfile/MGS1010.md: the reader asked magus, not the author.
		{"you asked on a page", KindReference, "It is not the run you asked for.", nil},
		{"you asked in a pull request", KindChangeDescription, pr("- Caps the run, as you asked."), []string{"4:you asked"}},
		{"a bold label", KindReference, "- **Status:** Accepted\n- **Cache**: off", []string{"1:**Status:**", "2:**Cache**:"}},
		// changes/README.md: a fragment opens with a bold headline, a sentence.
		{"a changelog headline", KindReference, "- **Breaking: the `exclusive` option, with no replacement.** Delete the key.", nil},
		{"bold mid-item", KindReference, "- Run it **twice**: once cold.", nil},
		{"a heading on a page", KindReference, "# Cache\n\n## Overview\n\nThe cache stores blobs.", nil},
		{"a stock heading in a pull request", KindChangeDescription, pr("## Testing\n\nRan the suite."), []string{"4:Testing"}},
		{"stock headings", KindChangeDescription, pr("## Summary\n\n## Background\n\n## Description:"),
			[]string{"4:Summary", "6:Background", "8:Description:"}},
		// docs/decisions/0008-plain-writing.md names a description's sections.
		{"named sections in a pull request", KindChangeDescription,
			pr("## What changes\n\n## Why this approach\n\n## Evidence\n\n## How we got here\n\n## Not verified\n\n## Reading guide"), nil},
		{"a stock heading in a reply", KindReviewReply, "## Summary\n\nThe map races.", []string{"1:Summary"}},
		{"a stock label", KindChangeDescription, pr("**Test plan**\n\n- Ran the suite."), []string{"4:**Test plan**"}},
		{"a stock label opening a reply", KindReviewReply, "**Summary**\n\nThe map races.", []string{"1:**Summary**"}},
		{"a bold label in a reply", KindReviewReply, "- **Cache:** sorted", []string{"1:**Cache:**"}},
		{"a reply's own voice", KindReviewReply, "I've pushed a fix, as discussed. Here's the trace.", nil},
		{"a quoted opener", KindReference, `The rule refuses "This PR adds" and ` + "`Here's`.", nil},
	})
}

func TestTenseReportsTheFuture(t *testing.T) {
	runTextCases(t, RuleTense, []textCase{
		// docs/scope.md: a refusal stated as a promise.
		{"will", KindReference, "magus will not select a version.", []string{"1:will"}},
		{"won't and it'll", KindReference, "It won't retry, and it'll fail.", []string{"1:won't", "1:it'll"}},
		{"at will", KindReference, "Rebuild at will.", nil},
		{"the author changing code", KindReference, "We added a flag, and I have moved the cache.", nil},
	})
}

func TestChangeActorReportsTheAuthorChangingCodeOnAPage(t *testing.T) {
	got := matches(JudgeText("We added a flag, and I have moved the cache.", KindReference, houseOn), RuleChangeActor)
	if want := []string{"1:We added", "1:I have moved"}; !slices.Equal(got, want) {
		t.Errorf("change-actor findings:\n got %q\nwant %q", got, want)
	}
}

func TestChangeActorLeavesTheProjectsVoiceOnAPage(t *testing.T) {
	text := "We believe a warning is a bug. Our users run it in CI."
	if got := matches(JudgeText(text, KindReference, houseOn), RuleChangeActor); got != nil {
		t.Errorf("change-actor on the project's voice = %q, want none", got)
	}
}

func TestChangeActorNeverRunsOnASignedText(t *testing.T) {
	description := pr("- I fixed the retry, and our patch pins the key.")
	if got := matches(JudgeText(description, KindChangeDescription, houseOn), RuleChangeActor); got != nil {
		t.Errorf("change-actor on a description = %q, want none: a signed text says I", got)
	}

	if got := matches(JudgeText("fix the retry\n\nI fixed the retry.", KindCommitMessage, houseOn), RuleChangeActor); got != nil {
		t.Errorf("change-actor on a commit message = %q, want none", got)
	}

	if got := matches(JudgeText("The cache misses\n\nWe added a flag and it broke.", KindIssue, houseOn), RuleChangeActor); got != nil {
		t.Errorf("change-actor on an issue = %q, want none", got)
	}
}

func TestTenseStillReportsTheFutureInASignedText(t *testing.T) {
	got := matches(JudgeText(pr("- I fixed the retry, and it will hold."), KindChangeDescription, houseOn), RuleTense)
	if want := []string{"4:will"}; !slices.Equal(got, want) {
		t.Errorf("tense findings:\n got %q\nwant %q", got, want)
	}
}

func TestHedgeReportsASoftenerAndLeavesPermissionAlone(t *testing.T) {
	runTextCases(t, RuleHedge, []textCase{
		{"may help", KindReference, "The flag may help a slow runner.", []string{"1:may help"}},
		{"might fix", KindChangeDescription, pr("- This might fix the flake."), []string{"4:might fix"}},
		{"softeners", KindReference, "It aims to be fast and is arguably simpler. Hopefully the change tries to cope.",
			[]string{"1:aims to", "1:arguably", "1:Hopefully", "1:change tries to"}},
		{"code that tries", KindReference, "The retry logic tries to read the script first.", nil},
		{"should probably", KindReference, "You should probably pin it.", []string{"1:should probably"}},
		// docs/concepts/projects.md grants a permission.
		{"may granting permission", KindReference, "A workspace may declare its own spells.", nil},
		{"may stating a contract", KindReference, "The value may be empty.", nil},
		// docs/reference/codes/sandbox/MGS3013.md states a possibility a caller relies on.
		{"might stating a contract", KindReference, "A wait that might still end is never refused.", nil},
		{"may in a permission that names a benefit", KindReference, "Nothing else may make it on your behalf.", nil},
		{"a modal before potentially", KindReference, "This could potentially fix the flake.", []string{"1:could potentially"}},
		{"conceivably", KindChangeDescription, pr("- The key can conceivably collide."), []string{"4:can conceivably"}},
		{"a sentence stating a limit", KindChangeDescription, pr("- Not measured on Linux, where it might help."), nil},
		{"untested", KindChangeDescription, pr("- Untested on Windows; probably fine."), nil},
		{"a limit section", KindChangeDescription, pr("## Not verified\n\n- It might help a slow runner.\n\n## Evidence\n\n- It might help."),
			[]string{"10:might help"}},
		{"a limits heading", KindReference, "## Known limits\n\nIt probably holds.", nil},
		{"a cut bullet", KindChangeDescription, pr("- Cut: the retry, which might help."), nil},
		{"a changed-from-plan bullet", KindChangeDescription, pr("- Changed from plan: it might help."), nil},
		{"a not-done bullet", KindChangeDescription, pr("- Not done: the cache, which might help."), nil},
		{"a not-verified bullet", KindChangeDescription, pr("- Not verified: it might help."), nil},
		{"a cut heading", KindChangeDescription, pr("## Cut\n\n- It might help."), nil},
		{"a changed-from-plan heading", KindChangeDescription, pr("## Changed from plan\n\n- It might help."), nil},
		{"a heading that only starts with cut", KindChangeDescription, pr("## Cutover\n\n- It might help."),
			[]string{"6:might help"}},
		{"a limit opener only exempts its sentence", KindReference, "Not tested on Linux. It probably holds.", []string{"1:probably"}},
	})
}

func TestAttributionReportsCreditAndNarrativeButNotTheSubject(t *testing.T) {
	runTextCases(t, RuleAttribution, []textCase{
		{"a generated-with line", KindChangeDescription, pr("Generated with [Claude Code](https://claude.com/claude-code)"),
			[]string{"4:Generated with [Claude"}},
		{"a trailer", KindReference, "Co-Authored-By: someone", []string{"1:Co-Authored-By"}},
		{"a credit-only name", KindReviewReply, "Codex found it. Written by Codex.", []string{"1:Written by Codex"}},
		{"a vendor in a review", KindReviewReply, "OpenAI found it.", []string{"1:OpenAI"}},
		{"a vendor on a page", KindReference, "Written by OpenAI.", nil},
		{"the robot", KindChangeDescription, pr("- Pins the key. 🤖"), []string{"4:🤖"}},
		{"written with an AI", KindReference, "This page was written with an AI assistant.", []string{"1:written with an AI assistant"}},
		{"a conversation", KindReference, "As we saw earlier in this conversation, it fails.", []string{"1:earlier in this conversation"}},
		{"iterations", KindReference, "The cap settled after several iterations.", []string{"1:after several iterations"}},
		{"a tool name in a pull request", KindChangeDescription, pr("- Claude found the race."), []string{"4:Claude"}},
		{"the agent as the worker in a pull request", KindChangeDescription, pr("- The agent found the race."), []string{"4:The agent found"}},
		{"this session in a pull request", KindChangeDescription, pr("- Measured in this session."), []string{"4:this session"}},
		// docs/guides/integrations/agents/leases.md and libs/gopherbuzz/docs/codes/BZZ2001.md.
		{"agents as the subject on a page", KindReference,
			"Every state was written by an agent. The agent found nothing. File imports are unavailable in this session.", nil},
		{"the harness and its paths in a pull request", KindChangeDescription,
			pr("- Wires the Claude Code hooks under `.claude/` and spells/harness/claude-code."), nil},
		{"credit beside the product name", KindChangeDescription,
			"feat: add a Claude Code mod\n\nAdds the mod, written by Claude.", []string{"3:written by Claude"}},
		{"a subagent and a prompt", KindChangeDescription, pr("- Hands the subagent its prompt through the hook."), nil},
		// #577's title and lead name the product as a slug.
		{"a product slug and its files in a pull request", KindChangeDescription,
			"feat: add an opt-in claude-code-mod harness\n\nAdds the claude-code mod and reads CLAUDE.md beside it.", nil},
		{"a tool name in a review reply", KindReviewReply, "Claude found the race in the map writes.", []string{"1:Claude"}},
		{"the agent as the worker in a review reply", KindReviewReply, "The agent found it while testing.",
			[]string{"1:The agent found"}},
		{"the product in a review reply", KindReviewReply, "The claude-code harness reads it from the Claude Code hooks.", nil},
	})
}

func TestFillerWidensForWrittenTextOnly(t *testing.T) {
	runTextCases(t, RuleFiller, []textCase{
		{"the wider list", KindReference, "It actually uses a robust, very seamless cache to leverage blobs.",
			[]string{"1:robust", "1:very", "1:seamless", "1:leverage"}},
		{"actually opening a sentence", KindReference, "Actually, the store is files.", []string{"1:Actually"}},
		{"actually stating a contrast", KindReference,
			"It reports what the cache actually did. Wait for the process to actually exit.", nil},
		{"just meaning merely", KindReference, "The store is just files. Just run it.", []string{"1:just", "1:Just"}},
		{"just carrying meaning", KindReference,
			"It claims memory, not just cores. Read the CA you just installed. It extracts just the binary.", nil},
		{"just comparing or dating", KindReference, "That is just as true for commits that were just squashed.", nil},
		{"the very one", KindReference, "It names the very commit.", nil},
		{"a doc keeps its list", KindDocComment, "It actually uses a robust cache.", nil},
	})
}

func TestLeadContextReportsADescriptionWithoutAReasonFirst(t *testing.T) {
	runTextCases(t, RuleLeadContext, []textCase{
		{"a lead naming the goal", KindChangeDescription, pr("- Sorts the inputs."), nil},
		// #525 and #520 opened with a section heading.
		{"a heading", KindChangeDescription, "fix: x\n## Summary\n\nSorts the inputs.", []string{"2:## Summary"}},
		{"a list", KindChangeDescription, "fix: x\n- Sorts the inputs.", []string{"2:- Sorts the inputs."}},
		{"code", KindChangeDescription, "fix: x\n```sh\nmagus run\n```", []string{"2:```sh"}},
		{"an opener", KindChangeDescription, "fix: x\n\nThis PR sorts the inputs before hashing, because two workers raced on the key.",
			[]string{"3:This PR"}},
		// #514, the shortest lead among the 60 measured, carries its reason in 14 words.
		{"a short lead", KindChangeDescription, "fix: x\nSorts the inputs before hashing.", []string{"2:"}},
		{"no description", KindChangeDescription, "fix: x\n\n", []string{"0:"}},
		{"a page has no lead", KindReference, "# Cache\n\n- one", nil},
	})
}

func TestLeadContextAdvisesALeadThatOpensOnADefect(t *testing.T) {
	cases := []struct {
		name string
		text string
		want []Finding
	}{
		// #570 before and after its rewrite.
		{"a defect", "perf: x\nThe server's warm caches lagged behind edits, so the first query rebuilt the graph inline.", []Finding{{
			Rule: RuleLeadContext, Decision: DecisionAdvise, Match: "lagged", Line: 2,
			Message: "The lead opens on the defect 'lagged': open with what the change sets out to do and give the " +
				"defect as the reason, as in " + leadExample,
		}}},
		{"an outcome", "perf: x\nThe first query after an edit now answers from a graph that is already current.", nil},
		{"a defect named as the reason", "perf: x\nThe first query answers from a current graph, which no longer " +
			"rebuilds inline. Until now it failed under load.", nil},
		{"intent first", "perf: x\nMake the first query after an edit answer from a current graph. The warm " +
			"caches lagged behind edits, so that query paid for the rebuild inline.", nil},
		{"a defect with the intent in the next sentence", "perf: x\nThe warm caches lagged behind edits. " +
			"Goal: answer the first query from a graph that is already current.", nil},
		{"a defect with the intent in the same sentence", "perf: x\nThe warm caches lagged behind edits, so that " +
			"the first query rebuilt the graph inline every time.", nil},
		{"a defect with the intent two sentences on", "perf: x\nThe warm caches lagged behind edits. The first " +
			"query rebuilt the graph inline. It is meant to answer from a current graph.", []Finding{{
			Rule: RuleLeadContext, Decision: DecisionAdvise, Match: "lagged", Line: 2,
			Message: "The lead opens on the defect 'lagged': open with what the change sets out to do and give the " +
				"defect as the reason, as in " + leadExample,
		}}},
		{"an outcome-only lead", "perf: x\nThe first query after an edit answers from a graph that is already current.", nil},
		// The lead restates the title and names no intent.
		{"a lead restating the title", "perf: rebuild the graph on edit\nThe graph never rebuilt on edit and failed " +
			"under load for every user.", []Finding{{
			Rule: RuleLeadContext, Decision: DecisionAdvise, Match: "never", Line: 2,
			Message: "The lead opens on the defect 'never': open with what the change sets out to do and give the " +
				"defect as the reason, as in " + leadExample,
		}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertFindings(t, JudgeText(tc.text, KindChangeDescription, WithOnly(RuleLeadContext)), tc.want)
		})
	}
}

func TestLeadContextOwnsTheLeadsOpenerAndHeading(t *testing.T) {
	got := JudgeText("fix: x\n## Summary\n\nThis PR sorts the inputs.\n\n## Testing", KindChangeDescription, houseOn)

	want := []string{"lead-context 2", "reply-voice 4", "reply-voice 6"}

	var rules []string
	for _, f := range got {
		rules = append(rules, string(f.Rule)+" "+strconv.Itoa(f.Line))
	}

	if !slices.Equal(rules, want) {
		t.Errorf("findings:\n got %q\nwant %q", rules, want)
	}
}

func TestFirstPersonReportsTheAuthorOutsideAnAuthorsNote(t *testing.T) {
	runTextCases(t, RuleFirstPerson, []textCase{
		{"I, me and my", KindReference, "I keep my cache. It suits me.", []string{"1:I", "1:my", "1:me"}},
		{"a guide", KindGuide, "Run the build. I run it twice.", []string{"1:I"}},
		{"inside an author's note", KindGuide, "Run the build.\n\n> [!AUTHOR]\n> I run it twice, on my laptop.", nil},
		{
			"after the note ends", KindReference,
			"> [!AUTHOR]\n> I run it twice.\n\nI do not.", []string{"4:I"},
		},
		{"a plain blockquote is no note", KindReference, "> [!NOTE]\n> I run it twice.", []string{"2:I"}},
		{"a quoted question", KindGuide, "It answers \"how do I build this?\"", nil},
		{"code and compounds", KindReference, "Set `my-flag` to bound I/O; it is I-cache-bound, the works-on-my-machine case.", nil},
		{"a quote across lines", KindReference, "It answers \"what does my diff\ntouch\" at once.", nil},
		{"a heading asks as the reader", KindReference, "## How do I build only what changed?\n\nRun `magus affected`.", nil},
		{"a link's text", KindReference, "Read [I think our tools are the problem](blog/tools.md).", nil},
		{"a principle speaks as its author", KindPrinciple, "I want magus to hold still.", nil},
	})
}

const laterBody = "fix(cache): keep the key stable\nThe key drifted between runs.\n\n- The key sorts its inputs.\n\n" +
	"## Later\n\n- `magus diff` will read the new key.\n\n## Considerations\n\n- It will cost a copy.\n"

func TestFutureSectionsLetLaterSpeakOfLaterWork(t *testing.T) {
	got := matches(JudgeText(laterBody, KindChangeDescription, houseOn, WithFutureSections("later")), RuleTense)
	if !slices.Equal(got, []string{"12:will"}) {
		t.Errorf("tense findings = %q, want only the Considerations line", got)
	}
}

func TestWithoutFutureSectionsEveryFutureIsReported(t *testing.T) {
	got := matches(JudgeText(laterBody, KindChangeDescription, houseOn), RuleTense)
	if !slices.Equal(got, []string{"8:will", "12:will"}) {
		t.Errorf("tense findings = %q, want both lines", got)
	}
}

func TestAFutureSectionEndsAtTheNextHeadingOfItsLevel(t *testing.T) {
	got := futureLines([]string{"## Later", "- a", "### Detail", "- b", "## Next", "- c"}, []string{"Later"})
	if !got[2] || !got[3] || !got[4] || got[5] || got[6] {
		t.Errorf("futureLines = %v, want lines 2 to 4", got)
	}
}

// triadVoice is a voice whose change descriptions run to p95 triads per 1000
// words.
func triadVoice(p95 float64) *Voice {
	return &Voice{APIVersion: VoiceSchema, Kinds: map[Kind]VoiceStats{
		KindChangeDescription: {Ranges: map[Feature]Range{"triads_per_1000": {P95: p95, Windows: 9}}},
	}}
}

const twoTriads = "Read the cache\n\nThe loader reads the cache, the graph, and the log.\n\n" +
	"It also checks size, age and owner before it writes anything.\n"

const threeTriads = twoTriads + "\nThe writer locks the file, the index and the journal.\n"

func TestTriadHoldsAnAuthorWhoWritesSeriesToTheirOwnRate(t *testing.T) {
	got := JudgeText(twoTriads, KindChangeDescription, WithOnly(RuleTriad), WithVoice(triadVoice(200)))

	if len(got) != 0 {
		t.Errorf("triad = %v, want none within the author's own rate", got)
	}
}

func TestTriadReportsPastTheAuthorsOwnRateAndSaysSo(t *testing.T) {
	got := JudgeText(threeTriads, KindChangeDescription, WithOnly(RuleTriad), WithVoice(triadVoice(70)))

	if len(got) != 3 || !strings.Contains(got[0].Message, "Your own texts of this length allow 2") {
		t.Errorf("triad = %v, want three findings naming the author's allowance of 2", got)
	}
}

func TestTriadKeepsItsDefaultUnderAVoiceThatWritesFewer(t *testing.T) {
	got := JudgeText(twoTriads, KindChangeDescription, WithOnly(RuleTriad), WithVoice(triadVoice(1)))

	if len(got) != 2 || strings.Contains(got[0].Message, "Your own texts") {
		t.Errorf("triad = %v, want the default two findings with no voice note", got)
	}
}

func TestTriadKeepsItsDefaultWhenTheVoiceHasNoRange(t *testing.T) {
	v := &Voice{APIVersion: VoiceSchema, Kinds: map[Kind]VoiceStats{KindChangeDescription: {}}}

	if got := JudgeText(twoTriads, KindChangeDescription, WithOnly(RuleTriad), WithVoice(v)); len(got) != 2 {
		t.Errorf("triad = %v, want the default two findings", got)
	}
}

func TestBuildVoiceKeepsARangeOfEachFeatureItsWindowsMeasure(t *testing.T) {
	r, ok := authorVoice(t).Kinds[KindChangeDescription].Ranges["opener_class_entropy"]

	if !ok || r.Windows < minRangeWindows || r.P5 > r.P95 {
		t.Errorf("opener_class_entropy range = %+v, %v, want one from %d windows or more", r, ok, minRangeWindows)
	}
}

func TestBuildVoiceKeepsNoRangeUnderTheWordFloor(t *testing.T) {
	v, err := BuildVoice(map[Kind][]string{KindIssue: {"The cache misses on a cold start. It warms after one run."}})
	if err != nil {
		t.Fatal(err)
	}

	if got := v.Kinds[KindChangeDescription].Ranges; got != nil {
		t.Errorf("Ranges = %v, want none under %d words", got, MinVoiceWords)
	}
}

func TestReadRangeFeatureReadsNoUnknownFeature(t *testing.T) {
	if _, ok := readRangeFeature(Shape{Words: 10}, "typos"); ok {
		t.Error("readRangeFeature read a feature no range is kept of")
	}
}
