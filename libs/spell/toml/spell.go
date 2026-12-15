package toml

import "github.com/egladman/magus/libs/spell"

// Language is TOML's quoting rules. TOML v1.0.0: a bare key holds only A-Za-z0-9_-
// (Keys). A basic string must escape the quotation mark, the backslash and U+0000 to
// U+0008, U+000A to U+001F and U+007F (Basic strings).
func Language() spell.Language {
	return spell.Language{
		Name:       "toml",
		Extensions: []string{".toml"},
		Syntax: &spell.Syntax{Encodings: []spell.Encoding{
			{Name: "ident", Pattern: "^[A-Za-z0-9_-]+$"},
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
