package proofread

import (
	"strings"
	"testing"
)

func TestSentenceCapReportsALongSentenceInAShortDescription(t *testing.T) {
	long := strings.Repeat("the cache reads the key ", 10) + "before it writes."
	text := "Read the key\n\n" + long + "\n"

	found := JudgeText(text, KindChangeDescription, WithOnly(RuleSentenceCap))
	if len(found) != 1 || found[0].Decision != DecisionAdvise || found[0].Line != 3 ||
		!strings.Contains(found[0].Message, "this one has 53") {
		t.Errorf("sentence-cap = %+v, want one advise finding on line 3 counting 53 words", found)
	}
}

func TestSentenceCapPassesASentenceAtTheCap(t *testing.T) {
	for name, text := range map[string]string{
		"45 words":  "Read the key\n\n" + strings.Repeat("the cache reads the key ", 8) + "the cache reads it first.\n",
		"a heading": "Read the key\n\n## " + strings.Repeat("the cache reads the key ", 10) + "\n\nIt reads it.\n",
		"two sentences": "Read the key\n\n" + strings.Repeat("the cache reads the key ", 6) + "first. " +
			strings.Repeat("the cache writes the key ", 6) + "last.\n",
	} {
		if found := JudgeText(text, KindChangeDescription, WithOnly(RuleSentenceCap)); len(found) != 0 {
			t.Errorf("%s: sentence-cap = %+v, want nothing", name, found)
		}
	}
}
