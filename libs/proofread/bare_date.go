package proofread

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// RuleBareDate reports a date, or a word for when in a working session
// something happened, in a signed text. A sentence holding a link, a record,
// an issue or a run passes.
const RuleBareDate Rule = "bare-date"

var (
	// datingWord makes the month-day after it a date: "on 12-23", "ruled
	// 12-23". Without one, "4-7 changes" is a range.
	datingWord = regexp.MustCompile(`(?i)\b(?:on|since|as of|until|till|by|before|after|from|ruled|decided|picked|` +
		`agreed|chose|settled)\s+$`)
	// weekdayFrame makes the weekday after it a date: "on Monday", "last
	// Friday".
	weekdayFrame = regexp.MustCompile(`(?i)\b(?:on|last|this|since)\s+$`)
	isoDate      = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	monthDay     = regexp.MustCompile(`^(\d{1,2})-(\d{1,2})$`)
	// decisionRecord names a decision record a reader can open.
	decisionRecord = regexp.MustCompile(`(?i)\bADR[ -]?\d+\b|\bdecisions/\d{4}`)
)

// bareDate reports the first unbacked date in each sentence or list item.
// It reads dates by [episodic], as third-person does. "Today" and "earlier"
// pass: "today the key drifts" describes the code as it stands.
func bareDate(in input) []Finding {
	const message = "Say what happened and drop '%s', or link the run, issue or record that holds it: " +
		"a reader cannot open a date."

	masked := paragraphs(in.prose, mentionsMasked)
	plain := paragraphs(in.prose, keep)

	var out []Finding

	for i, para := range masked {
		if para.head.heading {
			continue
		}

		for _, span := range claimSpans(para) {
			text := para.text[span[0]:span[1]]

			at := firstBareDate(text)
			if at == nil || backed(plain[i].text[span[0]:span[1]], in.source, para.lineAt(span[0]), para.lineAt(span[1]-1)) {
				continue
			}

			m := text[at[0]:at[1]]
			out = append(out, Finding{Message: fmt.Sprintf(message, m), Match: m, Line: para.lineAt(span[0] + at[0])})
		}
	}

	return out
}

// firstBareDate returns where the first date in text sits, or nil.
func firstBareDate(text string) []int {
	for _, at := range episodic.FindAllStringIndex(text, -1) {
		if dates(text, at) {
			return at
		}
	}

	return nil
}

// dates reports whether the match of episodic at at in text dates something.
func dates(text string, at []int) bool {
	m := strings.ToLower(text[at[0]:at[1]])
	before := text[:at[0]]

	switch {
	case isoDate.MatchString(m):
		return true
	case monthDay.MatchString(m):
		return validMonthDay(m) && datingWord.MatchString(before)
	case m == "today" || m == "earlier":
		return false
	case strings.HasSuffix(m, "day") && m != "yesterday":
		return weekdayFrame.MatchString(before)
	}

	return true
}

func validMonthDay(m string) bool {
	parts := monthDay.FindStringSubmatch(m)
	month, _ := strconv.Atoi(parts[1])
	day, _ := strconv.Atoi(parts[2])

	return month >= 1 && month <= 12 && day >= 1 && day <= 31
}

// backed reports a link, an issue, a commit, an output ref or a decision
// record in text or on its source lines. A test name in backticks says
// nothing of where a decision was made.
func backed(text string, source []string, first, last int) bool {
	if citation.MatchString(text) || issueLink.MatchString(text) || decisionRecord.MatchString(text) {
		return true
	}

	for _, h := range commitHash.FindAllString(text, -1) {
		if strings.ContainsAny(h, "0123456789") {
			return true
		}
	}

	for l := first; l <= last && l <= len(source); l++ {
		if l > 0 && linked.MatchString(source[l-1]) {
			return true
		}
	}

	return false
}
