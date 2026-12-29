package recordlog

import (
	"bytes"
	"fmt"
	"hash/crc32"
	"strconv"

	"github.com/egladman/magus/libs/codec/json"
)

// header is the first line of the file.
type header struct {
	Codec  string `json:"codec"`
	Format string `json:"format"`
	Holds  string `json:"holds,omitzero"`
}

func newHeader(holds string) header {
	return header{Codec: "jsonl", Format: "codec.file/v1alpha1", Holds: holds}
}

func checkHeader(text []byte, holds string) error {
	var h header
	if err := json.Unmarshal(text, &h); err != nil {
		return fmt.Errorf("%w: its first line does not describe it", ErrWrongFile)
	}
	if h != newHeader(holds) {
		return fmt.Errorf("%w: it is codec %q in format %q holding %q, and this store holds %q",
			ErrWrongFile, h.Codec, h.Format, h.Holds, holds)
	}
	return nil
}

const (
	checksumName = `{"sum":"`
	// checksumFieldLen is the length of the start of every line but the first.
	checksumFieldLen = len(checksumName) + 8 + len(`",`)

	flushStartField = `"flush":`
	followingField  = `"more":`
	keyField        = `"key":`
	putField        = `,"put":`
	deleteField     = `,"delete":true`
	txField         = `"tx":[`
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// checksumField is the start of the line whose other bytes are body.
func checksumField(body []byte) [checksumFieldLen]byte {
	const digits = "0123456789abcdef"
	var field [checksumFieldLen]byte
	copy(field[:], checksumName+`00000000",`)
	sum := crc32.Checksum(body, castagnoli)
	for i := range 8 {
		field[len(checksumName)+i] = digits[sum>>(28-4*i)&0xf]
	}
	return field
}

// encodeFlush is the lines that one flush saves at the offset start. In a flush of several,
// the first line says how many bytes follow it, and the others say where the flush began.
func encodeFlush(bodies [][]byte, start int64) []byte {
	if len(bodies) == 1 {
		return append(appendLine(nil, nil, bodies[0]), '\n')
	}
	number := func(field string, n int64) []byte {
		return append(strconv.AppendInt([]byte(field), n, 10), ',')
	}
	var rest []byte
	flushStart := number(flushStartField, start)
	for _, body := range bodies[1:] {
		rest = append(appendLine(rest, flushStart, body), '\n')
	}
	first := appendLine(nil, number(followingField, int64(len(rest))), bodies[0])
	return append(append(first, '\n'), rest...)
}

// appendLine writes one line with no newline. position ties it to the others of its flush.
func appendLine(b, position, body []byte) []byte {
	start := len(b)
	b = append(b, checksumName+`00000000",`...)
	b = append(append(append(b, position...), body...), '}')
	field := checksumField(b[start+checksumFieldLen:])
	copy(b[start:], field[:])
	return b
}

// appendBody writes the part of a line that says what changed.
func appendBody(b []byte, changes []record) ([]byte, error) {
	if len(changes) == 1 {
		return appendChange(b, changes[0])
	}
	return appendList(b, changes)
}

func appendList(b []byte, changes []record) ([]byte, error) {
	b = append(b, txField...)
	for i, r := range changes {
		if i > 0 {
			b = append(b, ',')
		}
		var err error
		if b, err = appendChange(append(b, '{'), r); err != nil {
			return b, err
		}
		b = append(b, '}')
	}
	return append(b, ']'), nil
}

func appendChange(b []byte, r record) ([]byte, error) {
	key, err := json.Marshal(r.key)
	if err != nil {
		return b, fmt.Errorf("key %q: %w", r.key, err)
	}
	b = append(append(b, keyField...), key...)
	if r.kind == recordDeleted {
		return append(b, deleteField...), nil
	}
	return append(append(b, putField...), r.raw...), nil
}

// fileLine is one line of the file, without its newline.
type fileLine struct {
	number int // counts from 1
	offset int64
	text   []byte
}

// end is the offset after the line's newline.
func (l fileLine) end() int64 { return l.offset + int64(len(l.text)) + 1 }

// flushPosition is where a transaction is in the flush that saved it.
type flushPosition int

const (
	flushedAlone flushPosition = iota
	flushedFirst
	flushedLater
)

// savedTx is one transaction read back from the file.
type savedTx struct {
	line     fileLine
	changes  []record
	position flushPosition
	// flushStart is where the flush began.
	flushStart int64
	// flushEnd is where the flush ends. A transaction flushed later does not say, so it gives
	// the end of its own line.
	flushEnd int64
}

// parseSavedTx parses one line and appends its changes to buf. It fails with [ErrDamaged]
// when the checksum is wrong, and with [ErrUnknownFormat] when only the format is.
func parseSavedTx(line fileLine, buf []record) (savedTx, error) {
	text := line.text
	if len(text) <= checksumFieldLen || checksumField(text[checksumFieldLen:]) != [checksumFieldLen]byte(text) {
		return savedTx{}, ErrDamaged
	}
	tx := savedTx{line: line, position: flushedAlone, flushStart: line.offset, flushEnd: line.end()}
	body := text[checksumFieldLen : len(text)-1]
	if start, rest, ok := cutNumber(body, flushStartField); ok {
		tx.position, tx.flushStart, body = flushedLater, start, rest
	} else if following, rest, ok := cutNumber(body, followingField); ok {
		tx.position, tx.flushEnd, body = flushedFirst, line.end()+following, rest
	}
	changes, ok := parseChanges(body, buf)
	if !ok {
		return savedTx{}, ErrUnknownFormat
	}
	tx.changes = changes
	return tx, nil
}

// cutNumber cuts a field holding a positive number, and the comma after it, off the start of b.
func cutNumber(b []byte, field string) (n int64, rest []byte, found bool) {
	b, found = bytes.CutPrefix(b, []byte(field))
	if !found {
		return 0, nil, false
	}
	digits, rest, found := bytes.Cut(b, []byte{','})
	if !found {
		return 0, nil, false
	}
	n, err := strconv.ParseInt(string(digits), 10, 64)
	return n, rest, err == nil && n > 0
}

// parseChanges appends the changes in body to buf, and reports whether all of it parsed.
func parseChanges(body []byte, buf []record) ([]record, bool) {
	list, isList := bytes.CutPrefix(body, []byte(txField))
	if !isList {
		change, ok := parseChange(body)
		return append(buf, change), ok
	}
	for {
		change, rest, ok := cutChange(list)
		if !ok {
			return nil, false
		}
		buf = append(buf, change)
		if string(rest) == "]" {
			return buf, true
		}
		if list, ok = bytes.CutPrefix(rest, []byte{','}); !ok {
			return nil, false
		}
	}
}

// parseChange parses b as one change. The record runs to the end of b, so nothing searches a
// long record for its end.
func parseChange(b []byte) (record, bool) {
	key, rest, ok := cutKey(b)
	if !ok {
		return record{}, false
	}
	if string(rest) == deleteField {
		return record{kind: recordDeleted, key: key}, true
	}
	raw, ok := bytes.CutPrefix(rest, []byte(putField))
	return record{kind: recordPut, key: key, raw: raw}, ok && len(raw) > 0
}

// cutChange cuts one change, in braces, off the start of b.
func cutChange(b []byte) (change record, rest []byte, found bool) {
	b, found = bytes.CutPrefix(b, []byte{'{'})
	if !found {
		return record{}, nil, false
	}
	key, b, found := cutKey(b)
	if !found {
		return record{}, nil, false
	}
	change = record{kind: recordDeleted, key: key}
	rest, isDelete := bytes.CutPrefix(b, []byte(deleteField))
	if !isDelete {
		b, found = bytes.CutPrefix(b, []byte(putField))
		if !found {
			return record{}, nil, false
		}
		change.kind = recordPut
		change.raw, rest, found = cutValue(b)
		if !found {
			return record{}, nil, false
		}
	}
	rest, found = bytes.CutPrefix(rest, []byte{'}'})
	return change, rest, found
}

// cutKey cuts the key field off the start of b.
func cutKey(b []byte) (key string, rest []byte, found bool) {
	b, found = bytes.CutPrefix(b, []byte(keyField))
	if !found {
		return "", nil, false
	}
	text, rest, found := cutValue(b)
	if !found {
		return "", nil, false
	}
	if text[0] == '"' && bytes.IndexByte(text, '\\') < 0 {
		return string(text[1 : len(text)-1]), rest, true
	}
	err := json.Unmarshal(text, &key)
	return key, rest, err == nil
}

// cutValue cuts the JSON value b starts with. It looks only for the end of the value and does
// not check the inside.
func cutValue(b []byte) (value, rest []byte, found bool) {
	n, found := valueLen(b)
	return b[:n:n], b[n:], found
}

func valueLen(b []byte) (n int, found bool) {
	depth := 0
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '"':
			n, found := stringLen(b[i:])
			if !found {
				return 0, false
			}
			i += n - 1
			if depth == 0 {
				return i + 1, true
			}
		case '{', '[':
			depth++
		case '}', ']':
			if depth == 0 {
				return i, i > 0
			}
			if depth--; depth == 0 {
				return i + 1, true
			}
		case ',':
			if depth == 0 {
				return i, i > 0
			}
		}
	}
	return len(b), depth == 0 && len(b) > 0
}

// stringLen is the length of the JSON string b starts with, quotes included.
func stringLen(b []byte) (n int, found bool) {
	for i := 1; i < len(b); {
		n := bytes.IndexByte(b[i:], '"')
		if n < 0 {
			break
		}
		escape := bytes.IndexByte(b[i:i+n], '\\')
		if escape < 0 {
			return i + n + 1, true
		}
		i += escape + 2
	}
	return 0, false
}
