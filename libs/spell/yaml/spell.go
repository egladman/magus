package yaml

import "github.com/egladman/magus/libs/spell"

// Language is YAML's quoting rules. YAML 1.2.2: the string is the double-quoted style
// (section 5.7 escapes), the ident a plain-scalar key. The core schema (section 10.3.2)
// reads null, true and false as other types. YAML 1.1 readers also take y, n, yes, no,
// on and off, so those are reserved too.
func Language() spell.Language {
	return spell.Language{
		Name:       "yaml",
		Extensions: []string{".yaml", ".yml"},
		Syntax: &spell.Syntax{Encodings: []spell.Encoding{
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
				Escapes: []spell.Escape{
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
