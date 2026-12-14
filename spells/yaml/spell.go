package yaml

import "github.com/egladman/magus/spells"

func Language() spells.Language {
	return spells.Language{
		Name:       "yaml",
		Extensions: []string{".yaml", ".yml"},
		Syntax: &spells.Syntax{Encodings: []spells.Encoding{
			{
				Name:    "ident",
				Pattern: "^[A-Za-z_][A-Za-z0-9_-]*$",
				Reserved: []string{
					"null", "Null", "NULL", "true", "True", "TRUE", "false", "False", "FALSE",
					"y", "Y", "n", "N", "yes", "Yes", "YES", "no", "No", "NO",
					"on", "On", "ON", "off", "Off", "OFF",
				},
			},
			{
				Name: "string", Open: "\"", Close: "\"",
				Escapes: []spells.Escape{
					{Text: "\\", To: "\\\\"},
					{Text: "\"", To: "\\\""},
					{Text: "\n", To: "\\n"},
					{Text: "\r", To: "\\r"},
					{Text: "\t", To: "\\t"},
				},
				Control: "\\x{hex2}",
			},
		}},
	}
}
