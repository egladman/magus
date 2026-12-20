package proofread

import (
	"strings"
	"testing"
)

func skillOnly(body string, rule Rule) []Finding {
	return JudgeText(body, KindSkillTemplate, WithOnly(rule))
}

func TestSkillDescriptionBudgetCountsOnlyListedDescriptions(t *testing.T) {
	long := wordRun(maxDescriptionWords + 1)
	set := "---\nname: a\ndescription: {{if .Full}}" + long + "{{else}}Run it.{{end}}\n---\n" +
		"---\nname: b\ndescription: " + long + "\n---\n"

	assertFindings(t, skillOnly(set, RuleSkillDescriptionBudget), []Finding{{
		Rule: RuleSkillDescriptionBudget, Decision: DecisionAdvise, Line: 7,
		Message: "Cut the description to 100 words (it has 101): it loads into every session whether or " +
			"not the skill is used.",
	}})
}

func TestSkillSetDescriptionBudgetCountsEachListingOnce(t *testing.T) {
	entry := func(name string, words int) string {
		return "---\nname: " + name + "\ndescription: \"" + wordRun(words) + "\"\n---\n"
	}

	cases := []struct {
		name, body string
		want       []Finding
	}{
		{
			"past the budget",
			entry("mid", 800) + entry("big", 1000) + entry("small", 301),
			[]Finding{{
				Rule: RuleSkillSetDescriptionBudget, Decision: DecisionAdvise,
				Message: "Cut the set's descriptions to 2100 words (they have 2101): every one loads into every " +
					"session. The largest are big 1000, mid 800, small 301.",
			}},
		},
		{"at the budget", entry("big", 1000) + entry("mid", 800) + entry("small", 300), nil},
		{"one skill", entry("only", 90), nil},
		{"no frontmatter", "# X\n\nRun it.\n", nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertFindings(t, skillOnly(tc.body, RuleSkillSetDescriptionBudget), tc.want)
		})
	}
}

func TestInstructionPositionJudgesOnlyALongFullForm(t *testing.T) {
	filler := strings.Repeat(wordRun(9)+" end.\n\n", minPositionWords/10)

	cases := []struct {
		name, body string
		want       []Finding
	}{
		{
			"past the middle of a long full form", "# X\n\n" + filler + "You must run it.\n",
			[]Finding{{
				Rule: RuleInstructionPosition, Decision: DecisionAdvise, Line: 2*minPositionWords/10 + 3,
				Message: "Move the first must or never up: it sits 99% of the way into a 1505-word body, past " +
					"the middle a weaker model reads least.",
			}},
		},
		{"near the top", "# X\n\nYou must run it.\n\n" + filler, nil},
		{"a short full form", "# X\n\nRun it.\n\nYou must run it.\n", nil},
		{"only in the short form", "# X\n\n" + filler + "{{if .Full}}Run it.{{else}}You must run it.{{end}}\n", nil},
		{"no instruction", "# X\n\n" + filler, nil},
		{"a must in code", "# X\n\n" + filler + "Run `must`.\n", nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertFindings(t, skillOnly(tc.body, RuleInstructionPosition), tc.want)
		})
	}
}
