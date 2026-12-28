package proofread

import (
	"fmt"
	"testing"
)

func TestEvaluateVoicePairs(t *testing.T) {
	var train []VoiceTrial
	for i, l := range voiceExamples() {
		train = append(train, VoiceTrial{VoiceLabel: l, Conversation: fmt.Sprint(i), Order: int64(i)})
	}

	first := VoiceTrial{
		VoiceLabel: VoiceLabel{
			VoicePair: VoicePair{"en", "chat", "Run 3 jobs.", "Please run 3 jobs."},
			Question:  "warmth", Source: "reader", Answer: "B",
		},
		Conversation: "later", Order: 10,
	}
	second := first
	second.B = "Please run 4 jobs."
	second.Unwanted, second.Changed = true, true
	third := first
	third.Answer = "unsure"
	third.B = "Run three jobs."

	report, err := EvaluateVoicePairs(train, []VoiceTrial{first, second, third}, 1, 0.7, "more")
	m := report.Model
	if err != nil || m.Messages != 3 || m.Scored != 2 || m.Correct != 2 || m.Suggestions != 1 ||
		m.Unwanted != 0 || m.Changed != 0 || m.Brier <= 0 || m.Brier > 0.09 ||
		report.Phrases.Unwanted != 1 || report.Phrases.Changed != 1 || report.Silent.Suggestions != 0 {
		t.Fatalf("%+v: %v", report, err)
	}

	count := 0
	for _, bin := range m.Calibration {
		count += bin.Count
		if bin.Estimate >= 0.3 || bin.ObservedA != 0 {
			t.Errorf("bad calibration bin %+v", bin)
		}
	}
	if count != m.Scored {
		t.Errorf("counted %d predictions in %d scores", count, m.Scored)
	}

	second.Conversation = train[0].Conversation
	third.Order = 1
	for _, leak := range []VoiceTrial{second, third} {
		if _, err := EvaluateVoicePairs(train, []VoiceTrial{leak}, 1, 0.7, "more"); err == nil {
			t.Error("leaked conversation or time period")
		}
	}
}
