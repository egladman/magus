package proofread

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	termWord      = regexp.MustCompile(`[\pL\pN]+(?:[-_][\pL\pN]+)*`)
	shortForm     = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}$`)
	parenthetical = regexp.MustCompile(`\(([^()]+)\)`)
	meaning       = regexp.MustCompile(`(?m)(?:^|[.!?]\s+)(?:[Aa] |[Tt]he )?([\pL][\pL\pN_-]*(?: [\pL][\pL\pN_-]*){0,4}) (means|refers to|stands for|is) ([^.!?\n]+)`)
)

// recordDefinitions accepts an acronym only when its letters align with
// adjacent word initials. A parenthesis alone establishes no meaning.
func recordDefinitions(text string, add func(string, string, int)) {
	for _, at := range meaning.FindAllStringSubmatchIndex(text, -1) {
		word, verb := text[at[2]:at[3]], text[at[4]:at[5]]
		gloss := strings.TrimSpace(text[at[6]:at[7]])
		switch {
		case verb == "is" && !strings.HasPrefix(gloss, "how "):
		case verb == "stands for" && initials(gloss) != word:
		default:
			add(word, gloss, at[2])
		}
	}

	// An expansion cannot span a previous parenthetical. Scan each gap once.
	start := 0
	for _, at := range parenthetical.FindAllStringSubmatchIndex(text, -1) {
		gapStart := start
		gap := text[gapStart:at[0]]
		start = at[1]
		before := strings.Fields(gap)
		if len(before) == 0 {
			continue
		}

		inside := text[at[2]:at[3]]
		last := before[len(before)-1]
		switch {
		case shortForm.MatchString(inside) && len(before) >= len(inside):
			long := strings.Join(before[len(before)-len(inside):], " ")
			if initials(long) == inside {
				add(inside, long, at[2])
			}
		case shortForm.MatchString(last) && initials(inside) == last:
			add(last, inside, gapStart+strings.LastIndex(gap, last))
		}
	}
}

func initials(phrase string) string {
	var b strings.Builder

	for word := range strings.FieldsSeq(phrase) {
		for _, r := range word {
			b.WriteRune(unicode.ToUpper(r))
			break
		}
	}

	return b.String()
}
