package enum

import "slices"

// Set lists the cases of a named string type. The zero value is always valid.
// This copy keeps the module independent of magus.
type Set[T ~string] []T

// Valid reports whether v is one of s's cases or unset.
func (s Set[T]) Valid(v T) bool { return v == "" || slices.Contains(s, v) }

// Strings lists s for an error message, as a fresh slice the caller may keep.
func (s Set[T]) Strings() []string {
	out := make([]string, len(s))
	for i, v := range s {
		out[i] = string(v)
	}
	return out
}

// String renders v for an error message: the value, or "unset" when empty.
func String[T ~string](v T) string {
	if v == "" {
		return "unset"
	}
	return string(v)
}
