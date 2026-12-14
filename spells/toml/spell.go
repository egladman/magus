package toml

import "github.com/egladman/magus/spells"

func Language() spells.Language {
	return spells.Language{
		Name:       "toml",
		Extensions: []string{".toml"},
		Syntax: &spells.Syntax{Encodings: []spells.Encoding{
			{Name: "ident", Pattern: "^[A-Za-z0-9_-]+$"},
			{
				Name: "string", Open: "\"", Close: "\"",
				Escapes: []spells.Escape{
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
