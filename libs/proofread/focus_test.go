package proofread

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func TestFocusRulesShipOff(t *testing.T) {
	shipEvidence(t)

	for _, rule := range []Rule{RuleFocus, RuleDigression, RuleProcedure} {
		if !unmeasured[rule] || weights[rule] != 0 {
			t.Fatalf("%s has no calibration round", rule)
		}

		for _, kind := range kinds {
			for _, c := range focusChecks {
				if c.rule == rule && (options{}).decide(c, spec(kind)) != DecisionOff {
					t.Errorf("%s runs on %s without an explicit decision", rule, kind)
				}
			}
		}
	}
}

func TestFocusShippedBudgetFixtures(t *testing.T) {
	shipEvidence(t)

	comment := strings.Repeat("The cache keys a run on what it reads, so an undeclared input replays a stale verdict.\n", 17)
	assertFindings(t, Judge(Symbol{Name: "Resolve", Doc: comment}, houseOn), []Finding{blockFinding})

	body := strings.Repeat("word word word word word word word word word word. ", 7)
	assertFindings(t, JudgeText(body, KindAgentBrief, houseOn), []Finding{paragraphOver(1, 70)})

	doc := strings.Repeat("one two three four five six seven eight nine ten eleven. ", 5)
	assertRules(t, judgeGo("package p\n\n// "+doc+"\ntype Conformance struct{}\n"))

	long := strings.Repeat("word word end. ", 11)
	assertRules(t, judgeGo(inBody(long)), RuleCodeCommentBudget)
}

func TestFocusReaders(t *testing.T) {
	const copy = "Keep the lock."
	const body = copy + " " + copy

	for _, tc := range []struct {
		kind Kind
		text string
		line int
	}{
		{KindReference, "# Lock\n\n" + body, 3},
		{KindPrinciple, body, 1},
		{KindDocComment, body, 1},
		{KindReviewInline, body, 1},
		{KindChangeDescription, "Lock the queue\n\n" + body, 3},
		{KindAgentBrief, body, 1},
		{KindAgentReply, body, 1},
		{KindDiagnostic, body, 1},
		{KindCodeComment, "package p\nfunc flush() {\n\tx() // " + body + "\n}\n", 3},
	} {
		got := JudgeText(tc.text, tc.kind, WithOnly(RuleFocus), WithLanguage(LanguageGo))
		if len(got) != 1 || got[0].Match != copy || got[0].Line != tc.line {
			t.Errorf("%s: %v", tc.kind, got)
		} else if tc.kind != KindCodeComment && (got[0].Column != len(copy)+2 || got[0].EndColumn != len(body)+1) {
			t.Errorf("%s: wrong occurrence in %+v", tc.kind, got[0])
		}
	}
}

func TestFocusKeepsDistinctFacts(t *testing.T) {
	for _, text := range []string{
		"Separate queues. Separate workers.",
		"Check twice on failure. On failure, check once.",
		"Check twice on failure. Before failure, check two times.",
		"The offset is never above 0. The offset never goes below zero.",
		"The count is never below 0. The count never goes below 1.",
		"The count can go below 0. The count never goes below 0.",
		"The writer calls the reader. The reader calls the writer.",
		"The cache may expire. The cache must expire.",
		"Retry if empty. Retry unless empty.",
		"Wait 1 ms. Wait 1 s.",
		"Use v1. Use v2.",
		"Use `--fast`. Use `--Fast`.",
		"Store `a b`. Store `a  b`.",
		"Retry once. Retry once because the lock may expire.",
		"If offline, the client retries. The client retries only if offline.",
		"If offline, the client never retries. The client retries if never offline.",
		"The pool uses Δ. The pool uses δ.",
		"Keep the lock. Keep the lock?",
		"Read [this](one). Read [this](two).",
		"“Keep it. Keep it.”",
		"`Keep it. Keep it.`",
		"> Keep it. Keep it.",
		"- Keep it.\n- Keep it.",
		"Keep it.\n\nKeep it.",
		"```\nKeep it. Keep it.\n```",
		"# Keep it. Keep it.",
	} {
		if got := JudgeText(text, KindReference, WithOnly(RuleFocus)); len(got) > 0 {
			t.Errorf("%q: %+v", text, got)
		}
	}
}

func TestFocusSpans(t *testing.T) {
	for _, tc := range []struct {
		text, match string
		line, end   int
	}{
		{"If offline, the client retries. The client retries if offline.", "The client retries if offline.", 1, 1},
		{"The client retries when idle. When idle, the client retries.", "When idle, the client retries.", 1, 1},
		{"The pool blocks. In other words, the pool blocks.", "In other words, the pool blocks.", 1, 1},
		{"Keep Δ intact. Keep\u00a0Δ intact.", "Keep\u00a0Δ intact.", 1, 1},
		{"Keep Δ intact.\u00a0Keep Δ intact.", "Keep Δ intact.", 1, 1},
		{"Keep the lock.\nKeep the\nlock.", "Keep the lock.", 2, 3},
		{"On failure, check twice. Check two times on failure.", "Check two times on failure.", 1, 1},
		{"The index never goes above 5. The index is never above 5.", "The index is never above 5.", 1, 1},
	} {
		got := JudgeText(tc.text, KindReference, WithOnly(RuleFocus))
		if len(got) != 1 || got[0].Match != tc.match || got[0].Line != tc.line || got[0].EndLine != tc.end {
			t.Errorf("%q: %+v", tc.text, got)
		}
	}
}

func TestDigressionNeedsEvidence(t *testing.T) {
	runDecisionCases(t, RuleDigression, []textCase{
		{"interrupt", KindReference, "Drain the queue. On an unrelated note, the site has a new font. Restart the worker.",
			[]string{"1:On an unrelated note, the site has a new font.:advise"}},
		{"resume", KindDocComment, "Invalidate before unlock. Locks are a common concurrency primitive. Invalidate before unlock.",
			[]string{"1:Locks are a common concurrency primitive.:advise"}},
		{"reason", KindReference, "Drain the queue. Otherwise the lock expires. Restart the worker.", nil},
		{"example", KindGuide, "Drain the queue. For example, stop the producer. Check the queue.", nil},
		{"cause", KindGuide, "Pause ingestion. Locks are a common cause of delays. Resume ingestion.", nil},
		{"background", KindGuide, "Pause ingestion. Queues have a rich history. Resume after the migration.",
			[]string{"1:Queues have a rich history.:advise"}},
		{"rationale", KindGuide, "Pause ingestion. Queues have a long history of failing here, so drain them first. Resume after the migration.", nil},
		{"shared subject", KindGuide, "Compare the locks. Locks come in many forms. Choose locks by workload.", nil},
		{"no return", KindReference, "Stop the worker. On an unrelated note, restart the router.", nil},
	})
}

func TestFocusStandalonePolicy(t *testing.T) {
	shipEvidence(t)

	var config struct {
		Kinds map[string]KindDecl `json:"kinds"`
	}

	if err := json.Unmarshal([]byte(`{"kinds":{"runbook":{"reader":{"format":"markdown"},
		"rules":{"focus":"advise","digression":"advise","procedure":"advise","claim":"advise"}}}}`), &config); err != nil {
		t.Fatal(err)
	}

	specs, err := DeclareKinds(config.Kinds)
	if err != nil {
		t.Fatal(err)
	}

	for rule, text := range map[Rule]string{
		RuleFocus:      "Drain the queue. Drain the queue.",
		RuleDigression: "Drain the queue. On an unrelated note, the font changed. Restart the service.",
		RuleProcedure:  "Wait for a while.",
		RuleClaim:      "Latency dropped to 20ms.",
	} {
		got := JudgeText(text, "runbook", WithKinds(specs...))
		if len(got) != 1 || got[0].Rule != rule || got[0].Decision != DecisionAdvise {
			t.Errorf("%s: %+v", rule, got)
		}

		if got := JudgeText(text, "runbook", WithKinds(specs...), WithDecisions(map[Rule]Decision{rule: DecisionOff})); len(got) > 0 {
			t.Errorf("%s stayed on: %+v", rule, got)
		}
	}
}

func BenchmarkLocalEvidence(b *testing.B) {
	for _, n := range []int{128, 256, 512, 1024} {
		for _, tc := range []struct {
			rule Rule
			kind Kind
			unit string
		}{
			{RuleFocus, KindReference, "Wait 5 ms. "},
			{RuleClaim, KindReviewReply, "The median fell from 12 ms to 7 ms (#123). "},
		} {
			body := strings.Repeat(tc.unit, n)
			b.Run(string(tc.rule)+"/"+strconv.Itoa(n), func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(body)))
				for b.Loop() {
					_ = JudgeText(body, tc.kind, WithOnly(tc.rule))
				}
			})
		}
	}
}

func TestFocusProtectsEveryLineOfAMatch(t *testing.T) {
	for _, tc := range []struct {
		body string
		want string
	}{
		{"Wait 5 ms. Wait 5 ms.", "5 ms"},
		{"Wait 5 ms. Wait\n5 ms.", "5 ms"},
		{"Wait 15 ms before more work. Wait 15 ms\nbefore more work.", "15 ms"},
		{"Wait 5 ms before restarting. Wait\n5 ms before\nrestarting.", "5 ms"},
		{"Wait 1 s then 2 s then 3 s. Wait 1 s\nthen 2 s\nthen 3 s. Wait 4 s.", "1 s,2 s,3 s"},
	} {
		got := JudgeText(tc.body, KindReference, WithOnly(RuleFocus), WithDecisions(map[Rule]Decision{RuleFocus: DecisionDeny}))
		if len(got) != 1 || got[0].Decision != DecisionAdvise || strings.Join(spanTexts(got[0].Protected), ",") != tc.want {
			t.Errorf("%q: %+v", tc.body, got)
		}
	}
}

func BenchmarkFocusScoring(b *testing.B) {
	for _, n := range []int{1, 10, 100, 1000} {
		text := strings.Repeat("Keep the Δ queue open. Keep the Δ queue closed.\n", n)
		raw := strings.Split(text, "\n")
		in := input{spec: spec(KindGuide), source: raw, prose: readProse(raw, false)}
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(text)))
			for b.Loop() {
				for _, c := range focusChecks {
					_ = c.judge(in)
				}
			}
		})
	}
}

func BenchmarkFocus(b *testing.B) {
	for _, n := range []int{1, 10, 100, 1000} {
		text := strings.Repeat("Keep the Δ queue open. Keep the Δ queue closed. ", n)
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(text)))
			for b.Loop() {
				_ = JudgeText(text, KindGuide, WithOnly(RuleFocus, RuleDigression, RuleProcedure))
			}
		})
	}
}
