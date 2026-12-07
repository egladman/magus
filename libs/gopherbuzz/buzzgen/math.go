package buzzgen

func mathFamily() family {
	return family{
		name:     "math",
		packages: map[string]packageGap{"math": library("std math; buzzgen maps none of it yet")},
	}
}
