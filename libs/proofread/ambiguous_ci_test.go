package proofread

import "testing"

func TestAmbiguousCI(t *testing.T) {
	const rule Rule = "ambiguous-ci-word"
	for _, tc := range []struct {
		kind Kind
		text string
		line int
	}{
		{KindAgentBrief, "---\ndescription: Watch CI.\n---\n", 2},
		{KindAgentBrief, "Read GitHub Actions. Then check\nCI.", 2},
		{KindAgentCompact, "Fix ci, then push.", 1},
		{KindSkillTemplate, "Run it.{{if .Full}} Check CI.{{end}}", 1},
		{KindSkillTemplate, "Run it.{{if .Full}} Check host CI.{{else}} Check CI.{{end}}", 1},
		{KindSkillTemplate, "Check CI.", 1},
		{KindAgentBrief, "Check host CI. Run magus affected ci. Check the CI target.", 0},
		{KindAgentBrief, "Read .github/ci.yml on feat/ci-1a. Run `npm ci`.", 0},
		{KindReference, "Check CI.", 0},
		{KindReviewReply, "Check CI.", 0},
	} {
		got := JudgeText(tc.text, tc.kind, houseOn, WithOnly(rule))
		if tc.line == 0 && len(got) == 0 {
			continue
		}

		if tc.line == 0 || len(got) != 1 || got[0].Rule != rule || got[0].Line != tc.line {
			t.Errorf("%s %q: want line %d, got %+v", tc.kind, tc.text, tc.line, got)
		}
	}
}
