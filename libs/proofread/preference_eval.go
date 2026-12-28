package proofread

import (
	"fmt"
	"strings"
)

// VoiceTrial adds an opaque conversation key and a chronological order to
// a label. Unwanted and Changed are independent human judgments of offering
// B and changing meaning. Supply them even for alternatives never offered.
type VoiceTrial struct {
	VoiceLabel
	Conversation      string
	Order             int64
	Unwanted, Changed bool
}

// VoiceBin compares the average estimate of choosing A with the observed
// frequency. A bin with no decisive predictions supplies no estimate.
type VoiceBin struct {
	Count               int
	Estimate, ObservedA float64
}

// VoiceMetrics counts decisions and their cost. Divide Suggestions,
// Unwanted or Changed by Messages for per-message rates. Agreement and
// Brier use only Scored decisive pairs. A zero denominator has no estimate.
type VoiceMetrics struct {
	Messages, Decisive, Scored int
	Correct, Suggestions       int
	Unwanted, Changed          int
	Brier                      float64
	Calibration                [10]VoiceBin
}

// VoiceEvaluation compares recommendations with silence and a fixed
// phrase list. The latter offers B whenever B introduces "please" or
// "could you". Neither baseline estimates probabilities.
type VoiceEvaluation struct {
	Model, Silent, Phrases VoiceMetrics
}

func (v *VoiceMetrics) record(t VoiceTrial, suggest bool, probability *float64) {
	v.Messages++
	if suggest {
		v.Suggestions++
		if t.Unwanted {
			v.Unwanted++
		}
		if t.Changed {
			v.Changed++
		}
	}

	if t.Answer != "A" && t.Answer != "B" {
		return
	}

	v.Decisive++
	if probability == nil {
		return
	}

	v.Scored++
	target := 0.0
	if t.Answer == "A" {
		target = 1
	}

	bin := &v.Calibration[min(9, int(10*(*probability)))]
	bin.Count++
	bin.Estimate += (*probability - bin.Estimate) / float64(bin.Count)
	bin.ObservedA += (target - bin.ObservedA) / float64(bin.Count)

	d := *probability - target
	if d > -0.5 && d < 0.5 {
		v.Correct++
	}

	v.Brier += (d*d - v.Brier) / float64(v.Scored)
}

// EvaluateVoicePairs fits on earlier conversations and evaluates later
// ones. It rejects overlaps and mixed settings. Run it again on short
// replies as a separate test cohort with the same training set.
func EvaluateVoicePairs(train, test []VoiceTrial, penalty, threshold float64, direction string) (VoiceEvaluation, error) {
	var report VoiceEvaluation
	if len(train) == 0 || len(test) == 0 {
		return report, fmt.Errorf("need training and test conversations")
	}

	last := train[0].Order
	seen := make(map[string]bool)
	labels := make([]VoiceLabel, len(train))
	for i, row := range train {
		if row.Conversation == "" {
			return report, fmt.Errorf("missing training conversation at %d", i)
		}
		labels[i] = row.VoiceLabel
		seen[row.Conversation] = true
		last = max(last, row.Order)
	}

	model, err := FitVoicePairs(labels, penalty, threshold)
	if err != nil {
		return report, err
	}

	for i, row := range test {
		if row.Conversation == "" || seen[row.Conversation] || row.Order <= last {
			return VoiceEvaluation{}, fmt.Errorf("test pair %d needs a separate, later conversation", i)
		}
		if err := model.checkLabel(row.VoiceLabel); err != nil {
			return VoiceEvaluation{}, err
		}

		out, err := model.Compare(row.VoicePair, direction)
		if err != nil {
			return VoiceEvaluation{}, err
		}

		report.Model.record(row, out.SuggestB, out.ProbabilityA)
		report.Silent.record(row, false, nil)
		report.Phrases.record(row, politeOpening(row.B) && !politeOpening(row.A), nil)
	}

	return report, nil
}

func politeOpening(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))

	return strings.HasPrefix(s, "please ") || strings.HasPrefix(s, "could you ")
}
