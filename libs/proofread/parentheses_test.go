package proofread

import (
	"strings"
	"testing"
)

// parenVoice is an author whose change descriptions set an aside in
// parentheses 1 to 3 times per 100 words.
func parenVoice() *Voice {
	var windows Windows
	for i := range 20 {
		windows = append(windows, map[Feature]float64{
			"punctuation.paren": 1 + float64(i%3), "punctuation.comma": 5,
		})
	}

	return &Voice{APIVersion: VoiceSchema, Kinds: map[Kind]VoiceStats{
		KindChangeDescription: {Texts: 40, Words: 6000, Windows: windows},
	}}
}

// plainDraft is a description of over 200 words with no parentheses.
var plainDraft = "Read the key\n\n" + strings.Repeat("The cache reads the key before it writes, so a second "+
	"worker sees the old entry. ", 15) + "\n"

func TestFewParenthesesReportsADraftWithNone(t *testing.T) {
	found := JudgeText(plainDraft, KindChangeDescription, WithOnly(RuleFewParentheses), WithVoice(parenVoice()))
	if len(found) != 1 || found[0].Decision != DecisionAdvise || found[0].Code != "PRF1042" ||
		!strings.Contains(found[0].Message, "0 parentheses per 100 words") {
		t.Errorf("few-parentheses = %+v, want one advise finding coded PRF1042", found)
	}
}

func TestFewParenthesesPassesAnAuthorsRate(t *testing.T) {
	asides := strings.Replace(plainDraft, "the old entry.", "the old entry (never half of one).", 3)
	if got := JudgeText(asides, KindChangeDescription, WithOnly(RuleFewParentheses), WithVoice(parenVoice())); len(got) != 0 {
		t.Errorf("few-parentheses on a draft with asides = %+v, want nothing", got)
	}
}

func TestFewParenthesesAbstains(t *testing.T) {
	none := parenVoice()
	stats := none.Kinds[KindChangeDescription]
	for range 5 {
		stats.Windows = append(stats.Windows, map[Feature]float64{"punctuation.paren": 0, "punctuation.comma": 5})
	}
	none.Kinds[KindChangeDescription] = stats

	for name, opts := range map[string][]Option{
		"with no voice":                          nil,
		"an author whose 5th percentile is none": {WithVoice(none)},
	} {
		if got := JudgeText(plainDraft, KindChangeDescription, append(opts, WithOnly(RuleFewParentheses))...); len(got) != 0 {
			t.Errorf("%s: few-parentheses = %+v, want nothing", name, got)
		}
	}

	short := "Read the key\n\nThe cache reads the key before it writes.\n"
	if got := JudgeText(short, KindChangeDescription, WithOnly(RuleFewParentheses), WithVoice(parenVoice())); len(got) != 0 {
		t.Errorf("few-parentheses under 200 words = %+v, want nothing", got)
	}
}

func TestJudgeSetPoolsShortDraftsForFewParentheses(t *testing.T) {
	var drafts []string
	for range 14 {
		drafts = append(drafts, "The cache reads the key before it writes, so a second worker sees the old entry.")
	}

	got, judged := JudgeSet(drafts, KindChangeDescription, WithVoice(parenVoice()), WithOnly(RuleFewParentheses))
	if !judged || len(got) != 1 || got[0].Rule != RuleFewParentheses {
		t.Errorf("JudgeSet = %+v, %v, want one few-parentheses finding over the pooled drafts", got, judged)
	}
}
