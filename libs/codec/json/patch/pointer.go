package patch

import "strings"

// Pointer is an RFC 6901 JSON Pointer as its unescaped reference tokens. A last
// token "-" names the position past the end of an array.
type Pointer []string

// ParsePointer splits s into its unescaped tokens.
func ParsePointer(s string) (Pointer, error) {
	return nil, ErrNotBuilt
}

// String renders p in its escaped "/a/b" form.
func (p Pointer) String() string {
	var b strings.Builder
	for _, t := range p {
		b.WriteByte('/')
		b.WriteString(strings.NewReplacer("~", "~0", "/", "~1").Replace(t))
	}
	return b.String()
}
