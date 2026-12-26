package reason

import (
	"path"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Mask returns a copy of argv and reports whether any argument changed.
// The rules deliberately over-mask. They cannot recognize every secret.
func Mask(argv []string) ([]string, bool) {
	out := make([]string, len(argv))
	changed, hideNext, leading := false, false, true
	for i, word := range argv {
		name, value, pair := strings.Cut(word, "=")
		flag := strings.HasPrefix(word, "-")
		leading = leading && pair && !flag && !strings.ContainsAny(name, "/: ")
		lower := strings.ToLower(strings.TrimSpace(word))
		switch {
		case hideNext:
			out[i] = hidden(word)
		case pair && (flag || leading || !strings.ContainsAny(name, "/: ") && sensitive(strings.ToLower(name))):
			out[i] = name + "=" + hidden(value)
		case strings.Contains(lower, "authorization:") || strings.HasPrefix(lower, "bearer ") || strings.HasPrefix(lower, "basic "):
			out[i] = hidden(word)
		case strings.Contains(word, "://"):
			out[i] = maskURL(word)
		case credential(word):
			out[i] = hidden(word)
		default:
			out[i] = word
		}
		changed = changed || out[i] != word
		// A value can itself introduce another secret, as in -H Authorization: Bearer token.
		hideNext = flag && !pair && (sensitive(lower) || takesValue(word)) ||
			lower == "bearer" || lower == "basic" || strings.HasSuffix(lower, "authorization:") ||
			strings.HasSuffix(lower, "authorization: bearer") || strings.HasSuffix(lower, "authorization: basic")
	}
	return out, changed
}

func hidden(value string) string {
	return "<masked " + strconv.Itoa(utf8.RuneCountInString(value)) + " chars>"
}

func sensitive(name string) bool {
	for _, part := range []string{"token", "key", "secret", "pass", "auth", "credential", "cookie", "bearer", "session"} {
		if strings.Contains(name, part) {
			return true
		}
	}
	return false
}

func takesValue(word string) bool {
	switch word {
	case "-H", "--header", "-u", "--user", "-d", "--data":
		return true
	}
	return false
}

func maskURL(word string) string {
	base, query, hasQuery := strings.Cut(word, "?")
	scheme, rest, ok := strings.Cut(base, "://")
	if !ok {
		return hidden(word)
	}
	end := strings.IndexAny(rest, "/#")
	if end < 0 {
		end = len(rest)
	}
	if at := strings.LastIndex(rest[:end], "@"); at >= 0 {
		base = scheme + "://" + hidden(rest[:at]) + rest[at:]
	}
	if hasQuery {
		base += "?" + hidden(query)
	}
	return base
}

func credential(word string) bool {
	for _, prefix := range []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "glpat-", "sk-", "AKIA", "ASIA", "xox", "eyJ", "AIza"} {
		if strings.HasPrefix(word, prefix) {
			return true
		}
	}
	if len(word) < 20 || strings.ContainsAny(word, "/ \\") || strings.HasPrefix(word, "-") {
		return false
	}
	// Include URL-safe base64 and mixed punctuation with many distinct characters.
	seen := make(map[rune]bool)
	encoded := true
	for _, r := range word {
		seen[r] = true
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("+_=-", r)) {
			encoded = false
		}
	}
	return encoded || len(seen) >= 16
}

// Short shows the executable and first non-flag word for a terminal column.
func Short(argv []string) string {
	words, _ := Mask(argv)
	for len(words) > 0 && strings.Contains(words[0], "=<masked ") {
		words = words[1:]
	}
	if len(words) == 0 {
		return ""
	}
	name := path.Base(words[0])
	for _, word := range words[1:] {
		if word != "" && !strings.HasPrefix(word, "-") && !strings.Contains(word, "<masked ") {
			return name + " " + word
		}
	}
	return name
}
