package proofread

import (
	"fmt"
	"math"
)

// AsidePrediction is the equal-tailed 90% predictive range for the count
// of asides in parentheses in a future batch of comparable opportunities.
// Alpha and Beta describe the posterior. The range applies only when Ready.
type AsidePrediction struct {
	Opportunities, Parenthesized int
	Alpha, Beta                  float64
	Low, High                    int
	Ready                        bool
}

// PredictAsides takes one manual label per comparable message. Use "plain"
// or "parentheses" for optional asides and "exclude" for everything else,
// including code, citations and requirements. Any "unsure" or fewer than
// ten opportunities withholds the range.
func PredictAsides(labels []string, alpha, beta float64, future int) (AsidePrediction, error) {
	var out AsidePrediction
	if !(alpha > 0 && beta > 0 && !math.IsInf(alpha+beta, 0)) || future < 1 || future > 10000 {
		return out, fmt.Errorf("want positive finite prior counts and a batch of 1 to 10000")
	}

	unsure := false
	for i, label := range labels {
		switch label {
		case "parentheses":
			out.Parenthesized++
			out.Opportunities++
		case "plain":
			out.Opportunities++
		case "unsure":
			unsure = true
		case "exclude":
		default:
			return AsidePrediction{}, fmt.Errorf("unknown aside label at %d", i)
		}
	}

	out.Alpha = alpha + float64(out.Parenthesized)
	out.Beta = beta + float64(out.Opportunities-out.Parenthesized)
	if unsure || out.Opportunities < 10 {
		return out, nil
	}

	out.Ready = true
	out.Low, out.High = asideRange(out.Alpha, out.Beta, future)

	return out, nil
}

// Compute adjacent beta-binomial log ratios. Subtracting the peak
// before normalization avoids underflow when zero is unlikely.
func asideRange(a, b float64, n int) (int, int) {
	mass := make([]float64, n+1)
	var peak float64
	for j := range n {
		mass[j+1] = mass[j] + math.Log(float64(n-j)) - math.Log(float64(j+1)) +
			math.Log(a+float64(j)) - math.Log(b+float64(n-j-1))
		peak = max(peak, mass[j+1])
	}

	var total float64
	for i, v := range mass {
		mass[i] = math.Exp(v - peak)
		total += mass[i]
	}

	var cumulative float64
	low := -1
	for i, v := range mass {
		cumulative += v
		if low < 0 && cumulative >= 0.05*total {
			low = i
		}
		if cumulative >= 0.95*total {
			return low, i
		}
	}

	return low, n
}
