package proofread

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The normal reader discards link targets. In this view only, keep each
// link as one opaque citation in its own sentence. Reuse the reader so
// hidden comments, wrapped code, headings and tables stay hidden.
func claimProse(in input) []proseLine {
	var marked []string

	for i, line := range in.source {
		if !linked.MatchString(line) {
			continue
		}

		if marked == nil {
			marked = slices.Clone(in.source)
		}

		const marker = "`link`"

		line = linkTarget.ReplaceAllString(line, "]"+marker)
		line = autolink.ReplaceAllString(line, marker)
		marked[i] = bareURL.ReplaceAllStringFunc(line, func(url string) string {
			return marker + url[len(strings.TrimRight(url, ".,!?;:")):]
		})
	}

	if marked == nil {
		return in.prose
	}

	if in.spec.Reader.Format == FormatLines {
		_, prose := readLines(marked)

		return prose
	}

	_, prose := readMarkdown(marked, in.spec.Reader)

	return prose
}

var (
	trialCount = regexp.MustCompile(`(?i)\b(?:[0-9]+ (?:of|out of) [0-9]+|[0-9]+(?:/[0-9]+)? (?:local |test )?(?:runs?|tests?|samples?|trials?|requests?|cases?))\b`)
	conclusion = regexp.MustCompile(`(?i)\b(?:so|therefore|which (?:means|proves)(?: that)?|this proves(?: that)?) ` +
		`(?:it |this |the [\pL-]+ )?(?:(?:can|will|is|works?|passes?|supports?|handles?) )?` +
		`(never [\pL -]+|always [\pL -]+|(?:in |on |for )?(?:all|every) (?:cases?|inputs?|systems?|platforms?|workloads?|environments?|requests?)|everywhere)[.!]?$`)
)

// A finite trial followed by an explicit inference supplies both witnesses.
// A requirement such as “must always” alone says nothing about a trial.
func claimScope(text string, p paragraph, offset int) (Finding, bool) {
	if !strings.ContainsAny(text, "0123456789") {
		return Finding{}, false
	}

	if f, ok := reversedMeasurement(text, p, offset); ok {
		return f, true
	}

	at := conclusion.FindStringSubmatchIndex(strings.TrimRight(text, " \t"))
	if at == nil {
		return Finding{}, false
	}

	count := trialCount.FindString(text[:at[0]])
	if count == "" || statesLimit(p, false, offset+at[2]) {
		return Finding{}, false
	}

	match := text[at[2]:at[3]]
	return Finding{
		Message: fmt.Sprintf("“%s” describes a bounded result. Limit “%s” to what was tested or give the reason it holds more broadly.", count, match),
		Match: match, Line: p.lineAt(offset + at[2]),
	}, true
}

// The units and endpoints must be explicit. Conversion would need the
// domain's conventions. Only compare positive decimal figures as written.
const measuredEndpoint = `([0-9]+(?:\.[0-9]+)?) *([nµμm]?s|(?:[KMGT]i?)?B|%|seconds?|minutes?|hours?|bytes?|requests?)`

var direction = regexp.MustCompile(`\b(rose|increased|grew|fell|decreased|dropped|shrank) from ` +
	measuredEndpoint + ` to ` + measuredEndpoint + `(?:[.,:;!?)]?(?:\s|$))`)

func reversedMeasurement(text string, p paragraph, offset int) (Finding, bool) {
	if !strings.Contains(text, " from ") {
		return Finding{}, false
	}

	for _, at := range direction.FindAllStringSubmatchIndex(text, -1) {
		if text[at[6]:at[7]] != text[at[10]:at[11]] || statesLimit(p, false, offset+at[0]) {
			continue
		}

		from, err := strconv.ParseFloat(text[at[4]:at[5]], 64)
		to, endErr := strconv.ParseFloat(text[at[8]:at[9]], 64)
		if err != nil || endErr != nil || from == to {
			continue
		}

		verb := text[at[2]:at[3]]
		up := verb == "rose" || verb == "increased" || verb == "grew"
		if up != (to > from) {
			match := text[at[0]:at[11]]
			return Finding{
				Match: match, Line: p.lineAt(offset + at[0]),
				Message: fmt.Sprintf("Check the direction in “%s”. The two values run the other way in the same unit.", match),
			}, true
		}
	}

	return Finding{}, false
}
