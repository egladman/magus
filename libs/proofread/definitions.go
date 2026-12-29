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
	meaning       = regexp.MustCompile(`(?m)^(?:[Aa] |[Tt]he )?([\pL][\pL\pN_-]*(?: [\pL][\pL\pN_-]*){0,4}) (means|refers to|stands for|is) ([^.!?\n]+)`)
)

// recordDefinitions accepts an acronym only when its letters align with
// adjacent word initials. A parenthesis alone establishes no meaning.
func recordDefinitions(text string, add func(string, string, int)) {
	if m := meaning.FindStringSubmatch(text); m != nil {
		word, gloss := m[1], strings.TrimSpace(m[3])
		switch {
		case m[2] == "is" && !strings.HasPrefix(gloss, "how "):
		case m[2] == "stands for" && initials(gloss) != word:
		default:
			add(word, gloss, 0)
		}
	}

	for _, at := range parenthetical.FindAllStringSubmatchIndex(text, -1) {
		before := strings.Fields(text[:at[0]])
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
			add(last, inside, strings.LastIndex(text[:at[0]], last))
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
