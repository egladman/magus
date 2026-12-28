package proofread

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// CheckVoiceIntent returns an empty reason only for recognized surface
// edits. Comparing the ordered payload protects conditions, names, links
// and negation. Unrecognized paraphrases require review.
func CheckVoiceIntent(p VoicePair) string {
	if p.Locale != "en" {
		return "unsupported locale"
	}

	if strings.TrimSpace(p.A) == "" || strings.TrimSpace(p.B) == "" ||
		!utf8.ValidString(p.A) || !utf8.ValidString(p.B) {
		return "missing or invalid text"
	}

	a, askA := requestBody(p.A)
	b, askB := requestBody(p.B)
	switch {
	case askA != askB:
		return "check whether the request changed"
	case a != b:
		return "check the action, facts and qualifications"
	default:
		return ""
	}
}

var requestStart = regexp.MustCompile(`(?i)^((?:could|would|can) you )?(?:please )?(` + actionWords + `) `)

// A final mark attached to a URL, number or identifier can be data.
var safeEnding = regexp.MustCompile(`(?:^| )[a-zA-Z]+[.!?]$`)

// requestBody allows a single request to switch between a bare imperative
// and a polite question. It changes case only on the recognized action.
// Periods and exclamations may alternate. Questions stay questions unless
// the entire request frame matches.
func requestBody(text string) (string, bool) {
	s := strings.TrimSpace(text)
	m := requestStart.FindStringSubmatchIndex(s)
	plain := s
	if safeEnding.MatchString(s) {
		plain = s[:len(s)-1]
	}

	if m == nil || (m[2] >= 0) != strings.HasSuffix(s, "?") {
		if strings.HasSuffix(s, "?") {
			return s, false
		}

		return plain, false
	}

	tail := plain[m[5]:]
	if strings.ContainsAny(tail, ".?!\n") || strings.TrimSpace(tail) == "" {
		return s, false
	}

	return strings.ToLower(s[m[4]:m[5]]) + tail, true
}
