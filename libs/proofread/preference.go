package proofread

import (
	"fmt"
	"math"
	"strings"
)

// VoicePair compares an original A and an alternative B in one setting.
// Locale must be "en". Setting is a stable category such as "chat", "review"
// or "checklist". Use separate settings for directives and requests for help.
type VoicePair struct {
	Locale, Setting string
	A, B            string
}

// VoiceLabel is one deliberately collected judgment about a pair. Answer is
// "A", "B", "tie" (both or neither), or "unsure" (insufficient context).
// Only an independent reader can label warmth, excitement, directness or
// blame. Only the author can label preference.
type VoiceLabel struct {
	VoicePair
	Question, Source, Answer string
}

// VoiceModel freezes a penalized Bradley-Terry fit for one question in one
// setting. JSON stores no messages. The version identifies the English features
// and solver. Do not mutate the model during comparison.
type VoiceModel struct {
	Version, Locale, Setting string
	Question, Source         string
	Penalty, Threshold       float64
	Decisive, Ties, Unsure   int
	Uninformative            int
	Weights                  map[string]float64
}

const (
	voiceVersion = "proofread.pair/en-v1"
	minChoices   = 6
)

func (m VoiceModel) validate() error {
	if m.Version != voiceVersion || m.Locale != "en" || m.Setting == "" {
		return fmt.Errorf("voice comparison needs version %q, locale en and a setting", voiceVersion)
	}

	switch m.Question {
	case "preference":
		if m.Source != "author" {
			return fmt.Errorf("preference requires an author label")
		}
	case "warmth", "excitement", "directness", "blame":
		if m.Source != "reader" {
			return fmt.Errorf("%s requires independent reader labels", m.Question)
		}
	default:
		return fmt.Errorf("unknown voice question %q", m.Question)
	}

	if !(m.Penalty >= 0.01 && m.Penalty <= 100 && m.Threshold > 0.5 && m.Threshold < 1) {
		return fmt.Errorf("want penalty in [0.01,100] and probability threshold in (0.5,1)")
	}

	if min(m.Decisive, m.Ties, m.Unsure, m.Uninformative) < 0 || len(m.Weights) != len(pairCues) {
		return fmt.Errorf("invalid counts or feature count")
	}

	for _, name := range pairCues {
		if w, ok := m.Weights[name]; !ok || math.IsInf(w, 0) || math.IsNaN(w) {
			return fmt.Errorf("missing or invalid coefficient for %s", name)
		}
	}

	return nil
}

func (m VoiceModel) checkLabel(l VoiceLabel) error {
	if l.Setting != m.Setting || l.Locale != m.Locale || l.Question != m.Question || l.Source != m.Source {
		return fmt.Errorf("label does not match setting, locale, question and source")
	}

	switch l.Answer {
	case "A", "B", "tie", "unsure":
		return nil
	}

	return fmt.Errorf("unknown answer %q", l.Answer)
}

// FitVoicePairs fits decisive pairs with differing cues. Penalty multiplies
// half the squared norm in the summed logistic loss. Threshold controls
// advice. Separate settings let the same cue have opposite effects.
func FitVoicePairs(labels []VoiceLabel, penalty, threshold float64) (VoiceModel, error) {
	if len(labels) == 0 {
		return VoiceModel{}, fmt.Errorf("supply judgments for one question")
	}

	l := labels[0]
	m := VoiceModel{
		Version: voiceVersion, Locale: l.Locale, Setting: l.Setting, Question: l.Question,
		Source: l.Source, Penalty: penalty, Threshold: threshold, Weights: make(map[string]float64),
	}
	for _, key := range pairCues {
		m.Weights[key] = 0
	}
	if err := m.validate(); err != nil {
		return VoiceModel{}, err
	}

	rows := make([]pairVector, 0, len(labels))
	for i, label := range labels {
		if err := m.checkLabel(label); err != nil {
			return VoiceModel{}, fmt.Errorf("label %d: %w", i, err)
		}

		switch label.Answer {
		case "tie":
			m.Ties++
			continue
		case "unsure":
			m.Unsure++
			continue
		}

		x, _, _, ok := pairContrast(label.VoicePair)
		if !ok || x == (pairVector{}) {
			m.Uninformative++
			continue
		}

		if label.Answer == "B" {
			for j := range x {
				x[j] = -x[j]
			}
		}

		rows = append(rows, x)
	}

	m.Decisive = len(rows)
	if m.Decisive >= minChoices {
		weights, err := fitChoices(rows, penalty)
		if err != nil {
			return VoiceModel{}, err
		}
		for i, w := range weights {
			m.Weights[pairCues[i]] = w
		}
	}

	return m, nil
}

type pairVector [len(pairCues)]float64

func (x pairVector) dot(y pairVector) float64 {
	var sum float64
	for i := range x {
		sum += x[i] * y[i]
	}

	return sum
}

// fitChoices uses damped Newton steps. The penalty keeps the Hessian
// positive definite even when two features always occur together.
func fitChoices(rows []pairVector, penalty float64) (pairVector, error) {
	var w pairVector
	for range 100 {
		var h [len(pairCues)]pairVector
		var g pairVector
		for j := range w {
			g[j] = -penalty * w[j]
			h[j][j] = penalty
		}

		for _, x := range rows {
			miss := 1 / (1 + math.Exp(x.dot(w)))
			for j, v := range x {
				if v == 0 {
					continue
				}

				g[j] += miss * v
				scale := v * miss * (1 - miss)
				for k := range x {
					h[j][k] += scale * x[k]
				}
			}
		}

		step := solveChoiceStep(h, g)
		// Cap the change of any row's log odds. Each contrast is in
		// {-1,0,1}, so its absolute change cannot exceed the sum of absolute steps.
		var distance float64
		for _, d := range step {
			distance += math.Abs(d)
		}
		if distance < 1e-9 {
			return w, nil
		}
		for j := range w {
			w[j] += step[j] / max(1, distance)
		}
	}

	return pairVector{}, fmt.Errorf("voice fit did not converge")
}

// solveChoiceStep eliminates the lower triangle before back substitution.
// The positive definite matrix has positive pivots in feature order.
func solveChoiceStep(h [len(pairCues)]pairVector, g pairVector) pairVector {
	for j := range g {
		for k := j + 1; k < len(g); k++ {
			factor := h[k][j] / h[j][j]
			for i := j; i < len(g); i++ {
				h[k][i] -= factor * h[j][i]
			}
			g[k] -= factor * g[j]
		}
	}

	for j := len(g) - 1; j >= 0; j-- {
		for k := j + 1; k < len(g); k++ {
			g[j] -= h[j][k] * g[k]
		}
		g[j] /= h[j][j]
	}

	return g
}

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
