package proofread

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
)

func voiceExamples() []VoiceLabel {
	var labels []VoiceLabel
	for _, noun := range []string{"desk", "bin", "guide", "table", "oven", "switch", "shelf", "bowl"} {
		p := VoicePair{"en", "chat", "Please check the " + noun + ".", "Check the " + noun + "."}
		labels = append(labels, VoiceLabel{p, "warmth", "reader", "A"})
	}

	return labels
}

func testVoiceModel(t testing.TB) VoiceModel {
	t.Helper()
	model, err := FitVoicePairs(voiceExamples(), 1, 0.7)
	if err != nil {
		t.Fatal(err)
	}

	return model
}

func TestVoicePairsFreeze(t *testing.T) {
	labels := voiceExamples()
	labels[0].Answer = "tie"
	labels[1].Answer = "unsure"
	m, err := FitVoicePairs(labels, 1, 0.7)
	if err != nil || m.Decisive != 6 || m.Ties != 1 || m.Unsure != 1 {
		t.Fatalf("fit %+v: %v", m, err)
	}

	raw, err := json.Marshal(m)
	if err != nil || strings.Contains(string(raw), "bowl") || strings.Contains(string(raw), "Please") {
		t.Fatalf("frozen model %s: %v", raw, err)
	}

	var frozen VoiceModel
	if err := json.Unmarshal(raw, &frozen); err != nil {
		t.Fatal(err)
	}

	p := VoicePair{"en", "chat", "Check the oven.", "Please check the oven."}
	out, err := frozen.Compare(p, "more")
	if err != nil || !out.SuggestB || out.ProbabilityA == nil || *out.ProbabilityA >= 0.3 {
		t.Fatalf("warmth %+v: %v", out, err)
	}

	// With six identical contrasts the gradient vanishes at w = 6 P(B).
	if math.Abs(frozen.Weights["please"]-6*(*out.ProbabilityA)) > 1e-7 {
		t.Fatalf("wrong logistic optimum %+v", frozen)
	}

	var sum float64
	for _, c := range out.Cues {
		sum += c.LogOdds
	}
	if 1/(1+math.Exp(-sum)) != *out.ProbabilityA {
		t.Errorf("contributions do not recover the probability")
	}

	p.A, p.B = p.B, p.A
	reverse, err := m.Compare(p, "less")
	if err != nil || !reverse.SuggestB || math.Abs(*reverse.ProbabilityA+*out.ProbabilityA-1) > 1e-12 {
		t.Fatalf("reversal %+v: %v", reverse, err)
	}
}

func TestVoicePairsConsent(t *testing.T) {
	labels := voiceExamples()
	for _, q := range []string{"warmth", "directness", "blame", "excitement", "preference"} {
		for i := range labels {
			labels[i].Question = q
			if q == "preference" {
				labels[i].Source = "author"
			}
		}

		m, err := FitVoicePairs(labels, 1, 0.7)
		if err != nil {
			t.Fatal(err)
		}

		for _, dir := range []string{"off", "score", "more"} {
			out, err := m.Compare(labels[0].VoicePair, dir)
			if err != nil || out.SuggestB || (out.ProbabilityA == nil) != (dir == "off") {
				t.Errorf("%s %s: %+v %v", q, dir, out, err)
			}
		}

		labels[0].Source = "author"
		if q == "preference" {
			labels[0].Source = "reader"
		}
		if _, err := FitVoicePairs(labels, 1, 0.7); err == nil {
			t.Errorf("accepted wrong source for %s", q)
		}
		labels[0].Source = labels[1].Source
	}
}

func TestVoicePairsAbstain(t *testing.T) {
	m := testVoiceModel(t)
	for _, p := range []VoicePair{
		{"und", "chat", "Check the bin.", "Please check the bin."},
		{"en", "checklist", "Check the bin.", "Please check the bin."},
		{"en", "chat", "One.", "Two."},
		{"en", "chat", "Check the bin.", "“Please check the bin.”"},
		{"en", "chat", "Check the bin.", "“Please check the bin."},
	} {
		out, err := m.Compare(p, "more")
		if err != nil || out.ProbabilityA != nil || out.Reason == "" || out.SuggestB {
			t.Errorf("%+v: %+v %v", p, out, err)
		}
	}

	model, err := FitVoicePairs(voiceExamples()[:5], 1, 0.7)
	if err != nil {
		t.Fatal(err)
	}
	out, err := model.Compare(voiceExamples()[0].VoicePair, "less")
	if err != nil || out.ProbabilityA != nil || out.SuggestB {
		t.Fatalf("sparse model %+v %v", out, err)
	}
}

func TestVoicePairsBoundaries(t *testing.T) {
	for _, alter := range []func(*VoiceModel){
		func(m *VoiceModel) { m.Version = "other" },
		func(m *VoiceModel) { m.Threshold = math.NaN() },
		func(m *VoiceModel) { m.Penalty = 0 },
		func(m *VoiceModel) { m.Weights["please"] = math.Inf(1) },
		func(m *VoiceModel) { delete(m.Weights, "please") },
		func(m *VoiceModel) { m.Ties = -1 },
	} {
		m := testVoiceModel(t)
		alter(&m)
		if _, err := m.Compare(voiceExamples()[0].VoicePair, "more"); err == nil {
			t.Errorf("accepted malformed model %+v", m)
		}
	}
}

func TestVoicePairsSetting(t *testing.T) {
	chat := testVoiceModel(t)
	labels := voiceExamples()
	for i := range labels {
		labels[i].Setting = "checklist"
		labels[i].Answer = "B"
	}

	list, err := FitVoicePairs(labels, 1, 0.7)
	if err != nil {
		t.Fatal(err)
	}
	if list.Weights["directive"] <= 0 || chat.Weights["directive"] >= 0 {
		t.Errorf("expected opposing response to directives: %v %v", list.Weights, chat.Weights)
	}

	labels[0].Setting = "chat"
	if _, err := FitVoicePairs(labels, 1, 0.7); err == nil {
		t.Error("mixed settings")
	}
}

func TestVoicePairsIndependentFeatures(t *testing.T) {
	var labels []VoiceLabel
	for range 10000 {
		labels = append(labels, VoiceLabel{VoicePair{"en", "chat", "Thanks!", "Thanks."}, "warmth", "reader", "A"})
	}
	for range 6 {
		labels = append(labels, VoiceLabel{VoicePair{"en", "chat", "Please do it.", "Do it."}, "warmth", "reader", "A"})
	}

	m, err := FitVoicePairs(labels, 1, 0.7)
	if err != nil {
		t.Fatal(err)
	}

	w := m.Weights["please"]
	if math.Abs(w-6/(1+math.Exp(w))) > 1e-7 {
		t.Errorf("frequent punctuation distorted a separate feature: %v", w)
	}
}

func TestVoicePairsAuthorship(t *testing.T) {
	for _, s := range []string{
		"He said 'I can't find it, you forgot!'",
		"He said ‘I can’t find it, you forgot!’",
		"“Please!”", "pleaseé", "έplease",
	} {
		seen, _ := observeEnglish(s)
		if seen != (observations{}) {
			t.Errorf("spurious cues in %q: %+v", s, seen)
		}
	}

	for _, p := range []VoicePair{
		{"en", "chat", "Open https://example.org/a!", "Open https://example.org/a."},
		{"en", "chat", "Run tests. Stop.", "Could you run tests. Stop?"},
		{"en", "chat", "Send code 123!", "Send code 123."},
	} {
		if risk := CheckVoiceIntent(p); risk == "" {
			t.Errorf("allowed ambiguous payload edit %+v", p)
		}
	}
}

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

func BenchmarkVoicePairs(b *testing.B) {
	m := testVoiceModel(b)
	for _, n := range []int{1, 16, 256} {
		tail := strings.Repeat(" the status of this job", n)
		p := VoicePair{"en", "chat", "Check" + tail + ".", "Please check" + tail + "."}
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if out, err := m.Compare(p, "more"); err != nil || !out.SuggestB {
					b.Fatalf("%+v %v", out, err)
				}
			}
		})
	}
}
