package proofread

import "testing"

func TestPredictAsides(t *testing.T) {
	labels := []string{"plain", "parentheses", "exclude", "plain", "parentheses", "plain", "parentheses",
		"plain", "parentheses", "plain", "parentheses"}
	p, err := PredictAsides(labels, 1, 1, 10)
	if err != nil || !p.Ready || p.Alpha != 6 || p.Beta != 6 || p.Low != 2 || p.High != 8 {
		t.Fatalf("%+v %v", p, err)
	}

	for _, group := range [][]string{labels[:8], append(labels, "unsure")} {
		if p, err := PredictAsides(group, 1, 1, 10); p.Ready || err != nil {
			t.Fatalf("should abstain: %+v %v", p, err)
		}
	}

	if lo, hi := asideRange(1, 1, 100); lo != 5 || hi != 95 {
		t.Errorf("uniform predictive law: [%d, %d]", lo, hi)
	}

	if lo, hi := asideRange(10000, 1, 10000); lo < 9900 || hi != 10000 {
		t.Errorf("extreme predictive law: [%d, %d]", lo, hi)
	}

	if _, err := PredictAsides(labels, 0, 1, 10); err == nil {
		t.Error("zero shape")
	}
	if _, err := PredictAsides([]string{"code"}, 1, 1, 10); err == nil {
		t.Error("invalid label")
	}
}
