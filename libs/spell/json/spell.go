package json

import "github.com/egladman/magus/libs/spell"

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
