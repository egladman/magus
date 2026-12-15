package json

import "github.com/egladman/magus/libs/spell"

// Language is JSON's quoting rules. RFC 8259 section 7: JSON has one string form, so a
// member name is that string held to an identifier pattern. Its "unescaped" range
// excludes U+0000 to U+001F, which are written \u{hex4}.
func Language() spell.Language {
	return spell.Language{
		Name:       "json",
		Extensions: []string{".json"},
		Syntax: &spell.Syntax{Encodings: []spell.Encoding{
			{Name: "ident", Pattern: "^[A-Za-z_][A-Za-z0-9_]*$", Open: "\"", Close: "\""},
			{
				Name: "string", Open: "\"", Close: "\"",
				Escapes: []spell.Escape{
					{Text: "\\", To: "\\\\"},
					{Text: "\"", To: "\\\""},
					{Text: "\n", To: "\\n"},
					{Text: "\r", To: "\\r"},
					{Text: "\t", To: "\\t"},
				},
				Control: "\\u{hex4}",
			},
		}},
	}
}
