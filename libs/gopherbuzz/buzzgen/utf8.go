package buzzgen

func utf8Family() family {
	return family{
		name:     "utf8",
		packages: map[string]packageGap{"unicode/utf8": library("str has utf8Len; RuneStart checks a UTF-8 leading byte")},
		rewrites: CallTable{
			"unicode/utf8.RuneCountInString": {Expr: "$1.utf8Len()"},
			"unicode/utf8.RuneStart":         {Expr: "(($1 & 192) != 128)"},
		},
	}
}
