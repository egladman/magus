package proofread

import "testing"

const roundaboutLead = "Split a model tier\n\nI want a fork's tier to say only what the work may spend, and a " +
	"separate job kind to say what it may change. Today one tier word carries both.\n"

func TestRoundaboutReportsAnInfinitiveOfTelling(t *testing.T) {
	got := triadMatches(JudgeText(roundaboutLead, KindChangeDescription, WithOnly(RuleRoundabout)))
	want := []string{"to say only what", "to say what", "a separate job kind to say"}

	if !containEach(got, want) || len(got) != len(want) {
		t.Errorf("roundabout matched %q, want %q", got, want)
	}
}

func TestRoundaboutAdvisesAtAnyLength(t *testing.T) {
	found := JudgeText("Split it\n\nA kind to say what it may change.\n", KindChangeDescription, WithOnly(RuleRoundabout))
	if len(found) != 1 || found[0].Decision != DecisionAdvise {
		t.Errorf("roundabout on a 9-word text = %v, want one advise finding", found)
	}
}

func TestRoundaboutPassesTheDirectForm(t *testing.T) {
	for name, text := range map[string]string{
		"finite verbs": "Split a model tier\n\nSplit the tier in two: the tier says what a job may spend, the kind " +
			"says what it may touch (read, write, integrate).\n",
		"a merged body": "Split what a job is\n\nSplit what a job is into the parts the row already holds: the " +
			"tier says what it may spend, the kind says what it changes (read, write, integrate), and its " +
			"postconditions say when it's done.\n",
		"a code span": "Rename it\n\nThe flag `--to say what` stays.\n",
		"a quote":     "Quote it\n\n> a tier to say what it may spend\n",
		"telling apart": "Show names\n\nEvery message showed one name. This makes it hard to tell who said " +
			"what.\n",
	} {
		if got := triadMatches(JudgeText(text, KindChangeDescription, WithOnly(RuleRoundabout))); len(got) != 0 {
			t.Errorf("%s: roundabout matched %q, want nothing", name, got)
		}
	}
}
