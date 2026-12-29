package proofread

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func sweepFindings(t *testing.T, path, text string) []Finding {
	t.Helper()

	if filepath.Ext(path) == ".md" {
		return JudgeText(text, KindReference, WithOnly(RuleFocus, RuleDigression))
	}

	language, ok := PathLanguage(path)
	if !ok {
		t.Fatalf("unsupported input path %q", path)
	}

	return JudgeText(text, KindCodeComment, WithLanguage(language),
		WithOnly(RuleFocus, RuleDigression, RuleCodeCommentBudget, RuleCodeCommentSentence))
}

func TestReaderControls(t *testing.T) {
	for _, path := range []string{"sample.md", "sample.go", "sample.ts", "sample.tsx", "sample.buzz"} {
		t.Run(path, func(t *testing.T) {
			judge := func(body string) []Finding {
				if path != "sample.md" {
					body = "// " + body + "\n"
				}

				return sweepFindings(t, path, body)
			}

			assertRules(t, judge("Keep the lock. Release the lock."))
			assertRules(t, judge("Keep the lock. Keep the lock."), RuleFocus)
			assertRules(t, judge("Open the file. To digress, winter is cold. Close the file."), RuleDigression)

			long := strings.Repeat("word ", 25) + "end."
			block := strings.Repeat("word ", 20) + "end. " + strings.Repeat("term ", 20) + "stop. " +
				strings.Repeat("part ", 20) + "done."

			if path == "sample.md" {
				assertRules(t, judge(long))
				assertRules(t, judge(block))

				return
			}

			assertRules(t, judge(long), RuleCodeCommentSentence)
			assertRules(t, judge(block), RuleCodeCommentBudget)
		})
	}
}

// TestReaderSweep reads one path and its complete text per JSON line.
// The path selects the reader. Only the supplied text is judged.
func TestReaderSweep(t *testing.T) {
	data, err := os.ReadFile("testdata/sweep.jsonl")
	if errors.Is(err, os.ErrNotExist) {
		t.Skip("supply testdata/sweep.jsonl to replay the inputs")
	}

	if err != nil {
		t.Fatal(err)
	}

	seen := make(map[string]bool)
	total := make(map[Rule]int)

	for line := range bytes.Lines(data) {
		var row struct {
			Path string
			Text *string
		}

		if err := json.Unmarshal(line, &row); err != nil {
			t.Fatalf("line %d: %v", len(seen)+1, err)
		}

		if row.Path == "" || row.Text == nil || seen[row.Path] {
			t.Fatalf("line %d needs a unique path and text, got path %q", len(seen)+1, row.Path)
		}

		seen[row.Path] = true
		lines := make(map[Rule][]int)

		for _, hit := range sweepFindings(t, row.Path, *row.Text) {
			lines[hit.Rule] = append(lines[hit.Rule], hit.Line)
			total[hit.Rule]++
		}

		if len(lines) > 0 {
			t.Logf("%s %v", row.Path, lines)
		}
	}

	if len(seen) == 0 {
		t.Fatal("empty input file")
	}

	t.Logf("%d files, findings by rule %v", len(seen), total)
}

// judgeCase judges Doc alone on a symbol whose name trips no rule, so a case
// sees only the findings its doc earns.
type judgeCase struct {
	name string
	doc  string
	want []Finding
}

func runJudgeCases(t *testing.T, cases []judgeCase) {
	t.Helper()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertFindings(t, Judge(Symbol{Name: "Resolve", Doc: tc.doc}, houseOn), tc.want)
		})
	}
}

// houseOn turns every house rule on at [DecisionDeny], so a case judges by
// every rule as this repository does.
var houseOn = WithDecisions(houseDecisions(DecisionDeny))

func houseDecisions(d Decision) map[Rule]Decision {
	out := map[Rule]Decision{}

	for _, c := range checks {
		if isHouse(c.rule) {
			out[c.rule] = d
		}
	}

	return out
}

// isGraded reports whether r's check is graded.
func isGraded(r Rule) bool {
	return everyDecision(r, DecisionAdvise)
}

// assertFindings reads a want with no Decision as its rule's declared one and
// an advise want with no Weight as its rule's, and fills in each want's code
// and page. A want with no Column checks no position, and one with no
// Replacements checks none, so a case pins only what it tests.
func assertFindings(t *testing.T, got, want []Finding) {
	t.Helper()

	got, want = slices.Clone(got), slices.Clone(want)
	for i := range want {
		if want[i].Column == 0 && i < len(got) {
			got[i].Column, got[i].EndLine, got[i].EndColumn = 0, 0, 0
		}

		if want[i].Replacements == nil && i < len(got) {
			got[i].Replacements = nil
		}

		if want[i].Decision == 0 {
			want[i].Decision = DecisionDeny
			if isGraded(want[i].Rule) {
				want[i].Decision = DecisionAdvise
			}
		}

		if want[i].Decision == DecisionAdvise && want[i].Weight == 0 {
			want[i].Weight = weights[want[i].Rule]
		}

		want[i].Code = ruleTexts[want[i].Rule].code
		want[i].URL = ruleBase + string(want[i].Rule) + "/"
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("findings:\n got %#v\nwant %#v", got, want)
	}
}

// ruleNames lists the rules cs runs, in order. tone_test.go and slop_test.go
// pin the order inside [toneChecks] and [slopChecks].
func ruleNames(cs []check) []Rule {
	out := make([]Rule, len(cs))
	for i, c := range cs {
		out[i] = c.rule
	}

	return out
}

func TestRulesListsEveryRuleInReportOrder(t *testing.T) {
	want := slices.Concat([]Rule{
		RuleCommentBlock, RuleCommentSentence, RuleFiller, RuleTerms,
		RuleAside, RuleHistory, RuleDocStub,
		RuleLeadContext, RuleReplyVoice, RuleTense, RuleChangeActor, RuleHedge, RuleAttribution,
		RuleTerseSentence, RuleTerseParagraph, RuleWordy, RuleBareRule, RuleAmbiguousCI,
		RuleSecondPerson, RuleStepVerb, RuleFirstPerson, RuleThirdPerson, RuleBareDate, RuleCondescension,
		RuleRestates, RuleCommentBudget, RuleBlockBudget, RuleBannedWord,
		RuleCodeCommentBudget, RuleCodeCommentSentence, RuleBanner, RuleCommentHistory, RuleProvenance,
		RuleDocPath, RuleCommentCaps, RuleCommentFirstPerson,
	}, ruleNames(toneChecks), ruleNames(slopChecks), ruleNames(markupChecks), ruleNames(messageChecks), ruleNames(commitChecks),
		ruleNames(helpChecks), ruleNames(issueChecks), ruleNames(densityChecks), ruleNames(reviewChecks),
		ruleNames(reviewKindChecks), ruleNames(suppressChecks), ruleNames(agentReplyChecks), ruleNames(toolChecks), ruleNames(listChecks), []Rule{RuleVoiceDrift, RuleUniform},
		ruleNames(compactChecks), ruleNames(skillChecks), []Rule{RuleTemplate, RuleGrade}, ruleNames(triadChecks), ruleNames(nextChecks),
		ruleNames(roundaboutChecks), ruleNames(sentenceCapChecks), ruleNames(parenthesesChecks), ruleNames(focusChecks))

	if got := Rules(); !reflect.DeepEqual(got, want) {
		t.Errorf("Rules() = %q, want %q", got, want)
	}
}

func TestFindingsCarryTheColumnsOfTheirMatch(t *testing.T) {
	const text = "# Title\n\nRead it prior to a run.\n"

	assertFindings(t, JudgeText(text, KindReference, WithOnly(RuleWordy)), []Finding{{
		Rule: RuleWordy, Message: "Write 'before', not 'prior to'.", Match: "prior to",
		Line: 3, Column: 9, EndLine: 3, EndColumn: 17,
	}})

	for _, f := range Judge(Symbol{Name: "Run", Doc: "Run reads it prior to a run."}, WithOnly(RuleWordy)) {
		if f.Line != 0 || f.Column != 0 || f.EndLine != 0 || f.EndColumn != 0 {
			t.Errorf("a doc comment's finding has a position in no file: %+v", f)
		}
	}
}

func TestJudgeTextOptionsChooseTheRules(t *testing.T) {
	const text = "Simply ask the sub-agent.\n"

	filler := Finding{Rule: RuleFiller, Message: "Drop 'Simply': state the fact.", Match: "Simply", Line: 1}
	terms := Finding{Rule: RuleTerms, Message: "Write 'subagent', not 'sub-agent'.", Match: "sub-agent", Line: 1}

	advisedTerms := terms
	advisedTerms.Decision = DecisionAdvise

	cases := []struct {
		name string
		opts []Option
		want []Finding
	}{
		{"house style is off by default", nil, []Finding{filler}},
		{"a table turns a house rule on", []Option{WithDecisions(map[Rule]Decision{RuleTerms: DecisionDeny})},
			[]Finding{filler, terms}},
		{"a table sets the decision", []Option{WithDecisions(map[Rule]Decision{RuleTerms: DecisionAdvise})},
			[]Finding{filler, advisedTerms}},
		{"a table turns a rule off", []Option{WithDecisions(map[Rule]Decision{RuleFiller: DecisionOff})}, nil},
		{"only", []Option{houseOn, WithOnly(RuleTerms)}, []Finding{terms}},
		{"only leaves an off rule off", []Option{WithOnly(RuleTerms)}, nil},
		{"a later table adds to the first", []Option{
			houseOn, WithDecisions(map[Rule]Decision{RuleTerms: DecisionOff}),
		}, []Finding{filler}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertFindings(t, JudgeText(text, KindReference, tc.opts...), tc.want)
		})
	}
}

// A table that names a rule sets every finding's decision, the ones the rule
// marked to advise itself included; with no table, the rule's mark stands.
func TestDecisionsOverrideWhatARuleMarked(t *testing.T) {
	const text = "perf: x\nThe server's warm caches lagged behind edits, so the first query rebuilt the graph inline."

	marked := func(opts ...Option) []Decision {
		var out []Decision

		for _, f := range JudgeText(text, KindChangeDescription, append(opts, WithOnly(RuleLeadContext))...) {
			out = append(out, f.Decision)
		}

		return out
	}

	if got := marked(); !slices.Equal(got, []Decision{DecisionAdvise}) {
		t.Errorf("with no table: got %q, want advise", got)
	}

	if got := marked(WithDecisions(map[Rule]Decision{RuleLeadContext: DecisionDeny})); !slices.Equal(got,
		[]Decision{DecisionDeny}) {
		t.Errorf("with deny in the table: got %q, want deny", got)
	}
}

func TestCatalogDocumentsEveryRuleWithAUniqueCode(t *testing.T) {
	codes := map[string]Rule{}

	for _, doc := range Catalog() {
		switch {
		case doc.Catches == "" || doc.Why == "":
			t.Errorf("%s: no catches or why", doc.Name)
		case len(doc.Code) != 7 || doc.Code[:3] != "PRF":
			t.Errorf("%s: code %q is not PRF and four digits", doc.Name, doc.Code)
		case codes[string(doc.Code)] != "":
			t.Errorf("%s: code %s is %s's", doc.Name, doc.Code, codes[string(doc.Code)])
		}

		codes[string(doc.Code)] = doc.Name

		for _, k := range doc.Kinds {
			if d := doc.Decisions[k]; doc.House && d != DecisionOff || !doc.House && d == DecisionOff {
				t.Errorf("%s on %s: default %q, house %v", doc.Name, k, d, doc.House)
			}
		}

		if got, want := prf.URL(doc.Code), ruleBase+string(doc.Name)+"/"; got != want {
			t.Errorf("%s: url %q, want %q", doc.Name, got, want)
		}
	}

	if len(codes) != len(Rules()) || len(ruleTexts) != len(Rules()) {
		t.Errorf("%d codes and %d texts for %d rules", len(codes), len(ruleTexts), len(Rules()))
	}
}

func TestJudgeReportsInRuleOrderThenTextOrder(t *testing.T) {
	s := Symbol{
		Name: "valueOf",
		Doc:  "It used to read a sub-agent - basically twice. It simply rereads a Sub-agent.",
	}

	want := []Finding{
		{Rule: RuleFiller, Message: "Drop 'basically': state the fact.", Match: "basically"},
		{Rule: RuleFiller, Message: "Drop 'simply': state the fact.", Match: "simply"},
		{Rule: RuleTerms, Message: "Write 'subagent', not 'sub-agent'.", Match: "sub-agent"},
		{Rule: RuleTerms, Message: "Write 'subagent', not 'Sub-agent'.", Match: "Sub-agent"},
		{Rule: RuleAside, Message: asideMessage, Match: "sub-agent - basically"},
		{
			Rule:    RuleHistory,
			Message: `Comment narrates a change ("used to"); describe the code as it stands and leave its history to the commit message.`,
			Match:   "used to",
		},
	}

	assertFindings(t, Judge(s, houseOn), want)
}

func TestJudgeFindsNothingInAnEmptyDoc(t *testing.T) {
	assertFindings(t, Judge(Symbol{Name: "Resolve", Owner: "Client"}), nil)
}

func TestProseLinesDropCodeAndKeepListItems(t *testing.T) {
	doc := "  Intro line.\n" +
		"  wraps here.\n" +
		"\n" +
		"    preformatted - code\n" +
		"\n" +
		"  - an item\n" +
		"    continues\n" +
		"  ```\n" +
		"  fenced - code\n" +
		"  ```\n" +
		"  After the fence."

	want := []proseLine{
		{text: "Intro line.", line: 1, start: 0, opens: true, paragraph: true},
		{text: "wraps here.", line: 2, start: 0},
		{text: "- an item", line: 6, start: 2, opens: true, paragraph: true, item: true},
		{text: "  continues", line: 7, start: 2},
		{text: "After the fence.", line: 11, start: 0, opens: true, paragraph: true},
	}

	if got := proseLines(doc); !reflect.DeepEqual(got, want) {
		t.Errorf("proseLines:\n got %#v\nwant %#v", got, want)
	}
}

// TestProseLinesOpenAnItemPerMarkerLine pins that each line opening with a
// marker is its own item, and that a spaced hyphen later in the line, inside a
// backtick span or not, opens nothing.
func TestProseLinesOpenAnItemPerMarkerLine(t *testing.T) {
	doc := "Rules are derived:\n    - one property;\n   - the next - here `a  - b`"

	want := []proseLine{
		{text: "Rules are derived:", line: 1, start: 0, opens: true, paragraph: true},
		{text: "    - one property;", line: 2, start: 6, opens: true, paragraph: true, item: true},
		{text: "   - the next - here `a  - b`", line: 3, start: 5, opens: true, item: true},
	}

	if got := proseLines(doc); !reflect.DeepEqual(got, want) {
		t.Errorf("proseLines:\n got %#v\nwant %#v", got, want)
	}
}

// TestProseLinesOpenAParagraphWhereAListStartsAndEnds pins Vale's text scope
// for a list with no blank line around it: the list is one paragraph, apart
// from the lines on either side, and only its first item opens it.
func TestProseLinesOpenAParagraphWhereAListStartsAndEnds(t *testing.T) {
	doc := "Lead:\n  - one\n    wraps\n  - two\nAfter the list."

	want := []proseLine{
		{text: "Lead:", line: 1, start: 0, opens: true, paragraph: true},
		{text: "  - one", line: 2, start: 4, opens: true, paragraph: true, item: true},
		{text: "    wraps", line: 3, start: 4},
		{text: "  - two", line: 4, start: 4, opens: true, item: true},
		{text: "After the list.", line: 5, start: 0, opens: true, paragraph: true},
	}

	if got := proseLines(doc); !reflect.DeepEqual(got, want) {
		t.Errorf("proseLines:\n got %#v\nwant %#v", got, want)
	}
}

func TestDecisionTextRoundTrips(t *testing.T) {
	for d, name := range map[Decision]string{0: "", DecisionOff: "off", DecisionAdvise: "advise", DecisionDeny: "deny"} {
		got, err := json.Marshal(map[string]Decision{"d": d})
		if err != nil {
			t.Fatal(err)
		}

		if want := fmt.Sprintf(`{"d":%q}`, name); string(got) != want {
			t.Errorf("Marshal(%s) = %s, want %s", d, got, want)
		}

		var back map[string]Decision
		if err := json.Unmarshal(got, &back); err != nil {
			t.Fatal(err)
		}

		if back["d"] != d {
			t.Errorf("round trip of %s gave %s", d, back["d"])
		}
	}
}

func TestDecisionTextRefusesUnknown(t *testing.T) {
	var d Decision
	if err := json.Unmarshal([]byte(`"block"`), &d); err == nil || err.Error() != `unknown decision "block": want off, advise or deny` {
		t.Errorf("Unmarshal(block) = %v", err)
	}

	if _, err := Decision(9).MarshalText(); err == nil || err.Error() != "proofread decision 9 is not off, advise or deny" {
		t.Errorf("MarshalText(9) = %v", err)
	}
}
