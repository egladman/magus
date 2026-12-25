package proofread

import (
	"slices"
	"testing"
)

func bareDates(text string, kind Kind) []string {
	return matches(JudgeText(text, kind, houseOn), RuleBareDate)
}

func TestBareDateReportsADatedDecision(t *testing.T) {
	got := bareDates(pr("- On 12-23 three exec holds each charged 4 slots."), KindChangeDescription)
	if want := []string{"4:12-23"}; !slices.Equal(got, want) {
		t.Errorf("bare-date findings:\n got %q\nwant %q", got, want)
	}
}

func TestBareDateReportsAnISODateAnywhere(t *testing.T) {
	got := bareDates("pin the key\n\nMeasured 2026-10-11 over the labeled round.", KindCommitMessage)
	if want := []string{"3:2026-10-11"}; !slices.Equal(got, want) {
		t.Errorf("bare-date findings:\n got %q\nwant %q", got, want)
	}
}

func TestBareDateReportsAWordForWhenInASession(t *testing.T) {
	got := bareDates("I ruled that out this morning, since the cap holds.", KindReviewReply)
	if want := []string{"1:this morning"}; !slices.Equal(got, want) {
		t.Errorf("bare-date findings:\n got %q\nwant %q", got, want)
	}

	got = bareDates("We agreed on Monday to drop the flag.", KindReviewReply)
	if want := []string{"1:Monday"}; !slices.Equal(got, want) {
		t.Errorf("bare-date findings on a weekday:\n got %q\nwant %q", got, want)
	}
}

func TestBareDatePassesADateBesideWhatHoldsIt(t *testing.T) {
	for _, text := range []string{
		pr("- On 12-23 ([run](https://example.com/run/1)) the cap cut the queue."),
		pr("- On 12-23 #1270 merged before the cap."),
		pr("- Since 12-23 the cap holds, per ADR 0092."),
		pr("- On 12-23 run out07bf2a379171 cut the queue."),
		pr("- On 12-23 commit 0116caad7 cut the queue."),
	} {
		if got := bareDates(text, KindChangeDescription); got != nil {
			t.Errorf("bare-date on %q = %q, want none", text, got)
		}
	}
}

func TestBareDateReadsARangeAndThePresentAsNoDate(t *testing.T) {
	for _, text := range []string{
		pr("- The cap allows 4-7 changes per run."),
		pr("- Today the key drifts between runs."),
		pr("- An earlier draft kept the old key."),
		pr("- The job runs on 13-40 shards."),
		pr("- Weekday builds stay warm."),
	} {
		if got := bareDates(text, KindChangeDescription); got != nil {
			t.Errorf("bare-date on %q = %q, want none", text, got)
		}
	}
}

func TestBareDateLeavesAQuotedDateAlone(t *testing.T) {
	if got := bareDates(pr(`- The rule refuses "On 12-23 I ruled it out".`), KindChangeDescription); got != nil {
		t.Errorf("bare-date on a quoted date = %q, want none", got)
	}
}

func TestBareDateNeverRunsOnAChangelog(t *testing.T) {
	text := "# Changelog\n\n## 0.4.3 - 2026-12-20\n\n### Fixed\n\n- Since 2026-12-20 the key sorts its inputs.\n"
	if got := bareDates(text, KindChangelog); got != nil {
		t.Errorf("bare-date on a changelog = %q, want none", got)
	}
}

func TestBareDateIsOffByDefault(t *testing.T) {
	found := JudgeText(pr("- On 12-23 three exec holds each charged 4 slots."), KindChangeDescription)
	if got := matches(found, RuleBareDate); got != nil {
		t.Errorf("bare-date with no decisions table = %q, want none", got)
	}
}
