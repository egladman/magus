package text

import (
	"strings"
	"unicode/utf8"
)

// UTF16Len counts code units for callers that use JavaScript string offsets.
func UTF16Len(s string) int {
	width := 0
	for _, r := range s {
		width++
		if r > 0xffff {
			width++
		}
	}
	return width
}

// ContainsSubsequence reports whether the runes in needle appear in s in order.
func ContainsSubsequence(s, needle string) bool {
	at := 0
	for i := 0; i < len(s) && at < len(needle); i++ {
		if s[i] != needle[at] {
			continue
		}
		if needle[at] < utf8.RuneSelf {
			at++
			continue
		}
		end := at + 1
		for end < len(needle) && !utf8.RuneStart(needle[end]) {
			end++
		}
		if strings.HasPrefix(s[i:], needle[at:end]) {
			at = end
		}
	}
	return at == len(needle)
}
