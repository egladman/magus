package patch

import "slices"

// OpKind is one RFC 6902 operation name. It is a defined type so the Buzz mirror
// declares an enum and a misspelt case fails when a spell compiles.
type OpKind string

const (
	OpNone    OpKind = ""
	OpAdd     OpKind = "add"
	OpRemove  OpKind = "remove"
	OpReplace OpKind = "replace"
	OpMove    OpKind = "move"
	OpCopy    OpKind = "copy"
	OpTest    OpKind = "test"
)

var opKinds = []OpKind{
	OpAdd, OpRemove, OpReplace, OpMove, OpCopy, OpTest,
}

// Values lists the valid cases, excluding the zero value OpNone.
func (k OpKind) Values() []string {
	out := make([]string, len(opKinds))
	for i, v := range opKinds {
		out[i] = string(v)
	}
	return out
}

// Valid reports whether k is one of the six operations.
func (k OpKind) Valid() bool {
	return slices.Contains(opKinds, k)
}

func (k OpKind) String() string {
	return string(k)
}
