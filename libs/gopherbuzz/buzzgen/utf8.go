package buzzgen

func utf8Family() family {
	return family{
		name:     "utf8",
		packages: map[string]packageGap{"unicode/utf8": library("str has utf8Len, no rune iteration")},
	}
}
