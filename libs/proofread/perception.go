package proofread

import (
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Each feature is binary. Repeating punctuation or a greeting never earns
// additional weight. Keep the alternatives and names in the same order.
var pairCues = [...]string{
	"please", "request", "directive", "thanks", "enthusiasm", "exclamation", "blame", "observation",
}

const actionWords = "(?:add|check|close|drain|fix|open|read|remove|review|run|send|share|start|stop|test|update|wait|write)"

var (
	cuePattern = regexp.MustCompile(`(?im)\b(please)\b|\b((?:could|would|can) you)\b|^\s*(` + actionWords +
		`)\b|\b(thanks|thank you)\b|\b(great|excited|wonderful)\b|(!)|\b(you forgot|you broke)\b|\b(i can['’]t find)\b`)
	// Skip quoted and code spans. A stray delimiter makes authorship unclear.
	foreignText = regexp.MustCompile("(?m)^[ \\t]*>[^\\n]*|\x60\x60\x60(?s:.*?)\x60\x60\x60|\x60[^\x60]*\x60|" +
		`"[^"]*"|“[^”]*”|‘(?:[^’]|’[\pL\pN])*’|(?:^|\s)'(?:[^'\n]|'[\pL\pN])*'|["“”‘]` + "|\x60")
)

type cueSpan struct{ start, end int }

type observations [len(pairCues)]cueSpan

func attachedLetter(s string, start, end int) bool {
	left, _ := utf8.DecodeLastRuneInString(s[:start])
	right, _ := utf8.DecodeRuneInString(s[end:])

	return unicode.IsLetter(left) || unicode.IsLetter(right) || unicode.IsMark(left) || unicode.IsMark(right)
}

func observeEnglish(s string) (observations, bool) {
	var seen observations
	if !utf8.ValidString(s) || strings.TrimSpace(s) == "" {
		return seen, false
	}

	if spans := foreignText.FindAllStringIndex(s, -1); len(spans) > 0 {
		masked := []byte(s)
		for _, span := range spans {
			if utf8.RuneCountInString(s[span[0]:span[1]]) == 1 {
				return seen, false
			}

			for j := span[0]; j < span[1]; j++ {
				masked[j] = ' '
			}
		}

		s = string(masked)
	}

	for _, groups := range cuePattern.FindAllStringSubmatchIndex(s, -1) {
		for i := range seen {
			start, end := groups[2*i+2], groups[2*i+3]
			if start >= 0 && seen[i].end == 0 && (s[start] == '!' || !attachedLetter(s, start, end)) {
				seen[i] = cueSpan{start, end}
			}
		}
	}

	return seen, strings.TrimSpace(s) != ""
}

func pairContrast(p VoicePair) (pairVector, observations, observations, bool) {
	a, okA := observeEnglish(p.A)
	b, okB := observeEnglish(p.B)
	var x pairVector
	for j := range x {
		if a[j].end != 0 {
			x[j]++
		}
		if b[j].end != 0 {
			x[j]--
		}
	}

	return x, a, b, okA && okB
}

// VoiceCue records a feature's signed contribution to log odds for A.
// Start and End are half-open byte offsets in the named side of the pair.
type VoiceCue struct {
	Side, Feature string
	Start, End    int
	LogOdds       float64
}

// VoiceComparison separates a reader or author estimate from permission to
// suggest B. ProbabilityA is conditional on a decisive choice. It is absent
// without evidence. Reason explains why no suggestion was offered.
type VoiceComparison struct {
	ProbabilityA *float64
	Cues         []VoiceCue
	IntentRisk   string
	SuggestB     bool
	Reason       string
}

// Compare scores this model's question. Direction is "more" or "less" of
// that quality, "score" for no advice, or "off" to skip even extraction.
// No score overrules a changed fact, request or condition.
func (m VoiceModel) Compare(p VoicePair, direction string) (VoiceComparison, error) {
	var out VoiceComparison
	switch direction {
	case "off":
		out.Reason = "disabled"
		return out, nil
	case "more", "less", "score":
	default:
		return out, fmt.Errorf("unknown direction %q", direction)
	}

	if err := m.validate(); err != nil {
		return out, err
	}

	if p.Locale != m.Locale || p.Setting != m.Setting {
		out.Reason = "no model for this locale and setting"
		return out, nil
	}

	out.IntentRisk = CheckVoiceIntent(p)
	x, a, b, ok := pairContrast(p)
	if !ok || m.Decisive < minChoices {
		out.Reason = "insufficient authored text or decisive labels"
		return out, nil
	}

	var score float64
	for i, name := range pairCues {
		delta := x[i] * m.Weights[name]
		if delta == 0 {
			continue
		}

		side, span := "A", a[i]
		if x[i] < 0 {
			side, span = "B", b[i]
		}
		out.Cues = append(out.Cues, VoiceCue{side, name, span.start, span.end, delta})
		score += delta
	}

	if len(out.Cues) == 0 {
		out.Reason = "no supported difference"
		return out, nil
	}

	prob := 1 / (1 + math.Exp(-score))
	out.ProbabilityA = &prob
	towardB := 1 - prob
	if direction == "less" {
		towardB = prob
	}

	switch {
	case out.IntentRisk != "":
		out.Reason = out.IntentRisk
	case direction == "score":
		out.Reason = "score only"
	case towardB < m.Threshold:
		out.Reason = "alternative does not meet the requested threshold"
	default:
		out.SuggestB = true
	}

	return out, nil
}
