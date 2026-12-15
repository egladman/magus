package identifier

import (
	"strings"
	"unicode"
)

// Words splits s into the words [Kebab] joins, each as written. A word starts at
// an uppercase letter that follows a lowercase one or precedes one (goBuild, HTTPServer,
// http2Server). Digits have no case, so they never start a word: e2e, k8s and jsonv2 stay
// whole. Letters and digits of any script count, and other runs of characters
// separate two words.
func Words(s string) []string {
	rs := []rune(s)
	var words []string
	start := -1
	for i, c := range rs {
		if !unicode.IsLetter(c) && !unicode.IsDigit(c) {
			if start >= 0 {
				words = append(words, string(rs[start:i]))
				start = -1
			}
			continue
		}
		if start >= 0 && unicode.IsUpper(c) &&
			(unicode.IsLower(rs[i-1]) || startsWordAfterAcronym(rs, i)) {
			words = append(words, string(rs[start:i]))
			start = -1
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		words = append(words, string(rs[start:]))
	}
	return words
}

// startsWordAfterAcronym reports whether the capital at i, not after a lowercase
// letter, starts the word that follows it: HTTPServer splits before S. After
// another capital it does not when one lowercase letter and a digit follow.
func startsWordAfterAcronym(rs []rune, i int) bool {
	if i+1 >= len(rs) || !unicode.IsLower(rs[i+1]) {
		return false
	}
	versionMarker := i+2 < len(rs) && unicode.IsDigit(rs[i+2])
	return !unicode.IsUpper(rs[i-1]) || !versionMarker
}

// Kebab joins the lowercased words in a name with hyphens.
func Kebab(name string) string { return strings.ToLower(strings.Join(Words(name), "-")) }
