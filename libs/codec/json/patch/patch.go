package patch

import "errors"

// ErrNotBuilt is returned by an entry point whose body is not written yet.
var ErrNotBuilt = errors.New("patch: not built")

// Op is one RFC 6902 operation. From is read by move and copy; Value by add,
// replace and test.
type Op struct {
	Op    OpKind  `json:"op"`
	Path  Pointer `json:"path"`
	From  Pointer `json:"from,omitempty"`
	Value any     `json:"value,omitempty"`
}

// Apply returns doc with ops applied in order, leaving doc unmodified.
func Apply(doc any, ops []Op) (any, error) {
	return nil, ErrNotBuilt
}
