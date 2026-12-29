package recordlog

import (
	"errors"
	"fmt"
)

var (
	// ErrNotFound means no record has the key.
	ErrNotFound = errors.New("record not found")
	// ErrWrongFile means the file is not a store, or holds another kind of record.
	ErrWrongFile = errors.New("not this store's file")
	// ErrInvalidName means a store name is malformed, undeclared or leads outside its [Dir].
	ErrInvalidName = errors.New("invalid store name")
	// ErrDamaged means a saved line's bytes have changed. Any key may be affected, so writes
	// fail until [Store.Repair]. An open store can miss damage to an old line when the file has
	// grown since. Its next compaction finds it.
	ErrDamaged = errors.New("line is damaged")
	// ErrUnfinished means a save stopped part way.
	ErrUnfinished = errors.New("save did not finish")
	// ErrUnknownFormat means a line is intact, but only a newer program can read it. Writes
	// fail, and so does [Store.Repair].
	ErrUnknownFormat = errors.New("line is in an unknown format")
	// ErrUndecodable means a record is intact but does not decode as the store's type.
	ErrUndecodable = errors.New("record does not decode")
	// ErrKeyChanged means an Update changed the record's key.
	ErrKeyChanged = errors.New("update changed the record's key")
	// ErrInTransaction means the call cannot run inside a transaction on the same file.
	ErrInTransaction = errors.New("already in a transaction on this file")
	// ErrTxDone means the transaction's function has returned.
	ErrTxDone = errors.New("transaction is over")
)

// LineError is a line of the file that could not be read, and why.
type LineError struct {
	Path string
	// Line counts from 1, and Offset is where in the file the line starts.
	Line   int
	Offset int64
	// Text is the line as found, or only the record's JSON when Err is [ErrUndecodable]. The
	// message leaves it out.
	Text []byte
	// Err matches [ErrDamaged], [ErrUnfinished], [ErrUnknownFormat] or [ErrUndecodable].
	Err error
}

func (e *LineError) Error() string { return fmt.Sprintf("%s:%d: %v", e.Path, e.Line, e.Err) }

func (e *LineError) Unwrap() error { return e.Err }

// isLineError reports whether err names lines that do not read, so the others did.
func isLineError(err error) bool {
	_, ok := errors.AsType[*LineError](err)
	return ok
}

// errNotRead means a failed read left nothing to answer from.
var errNotRead = errors.New("the last read of the file failed")

// errNotReplaced marks a rewrite that failed before it changed the file.
var errNotReplaced = errors.New("file not replaced")
