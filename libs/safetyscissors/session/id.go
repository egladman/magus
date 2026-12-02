package session

import "fmt"

// InvalidIDError is a name [ValidFileID] refuses where it would name a store file: an
// invocation id, or the kind a fold cache is filed under. Field says which.
type InvalidIDError struct {
	Field string
	ID    string
}

func (e *InvalidIDError) Error() string {
	return fmt.Sprintf("session: %s %q must be alphanumeric with hyphen and underscore, since it names a store file", e.Field, e.ID)
}

// ValidFileID reports whether id can name a store file: an invocation id, or the host
// session id a load files under. A loader can refuse a host id before writing half a
// stream. It is strict because an id containing a separator could escape the store
// directory: an ASCII letter or digit, then letters, digits, hyphens and underscores.
// Minting an id is the caller's.
func ValidFileID(id string) bool {
	if id == "" || !isAlnum(id[0]) {
		return false
	}
	for i := 1; i < len(id); i++ {
		if c := id[i]; !isAlnum(c) && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func isAlnum(c byte) bool {
	return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9')
}
