package file

import (
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"slices"
	"strconv"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/codec/json/lines"
)

// record is one key's saved JSON. In a transaction's table, nil raw bytes delete the key.
type record struct {
	key  string
	raw  []byte
	line int
	dead bool
}

// table is records in the order of their last change.
type table struct {
	records []record
	at      map[string]int
}

func (t *table) find(key string) (record, bool) {
	i, ok := t.at[key]
	if !ok {
		return record{}, false
	}
	return t.records[i], true
}

func (t *table) set(r record) {
	if t.at == nil {
		t.at = map[string]int{}
	}
	t.remove(r.key)
	t.at[r.key] = len(t.records)
	t.records = append(t.records, r)
	if len(t.records) > 2*len(t.at)+64 {
		t.trim()
	}
}

func (t *table) remove(key string) {
	if i, ok := t.at[key]; ok {
		t.records[i] = record{dead: true}
		delete(t.at, key)
	}
}

func (t *table) trim() {
	t.records = slices.DeleteFunc(t.records, func(r record) bool { return r.dead })
	for i, r := range t.records {
		t.at[r.key] = i
	}
}

// merged is t's records with the changes in later made to them.
func (t *table) merged(later *table) []record {
	out := make([]record, 0, len(t.records)+len(later.records))
	for _, r := range t.records {
		if _, changed := later.at[r.key]; !r.dead && !changed {
			out = append(out, r)
		}
	}
	for _, r := range later.records {
		if r.raw != nil {
			out = append(out, r)
		}
	}
	return out
}

// view is what a store has read of its file.
type view struct {
	path  string
	holds string

	f        *os.File
	info     fs.FileInfo
	readOnly error
	// end is the offset after the last finished flush. No writer changes a byte before it.
	end int64
	// pending says the bytes past end are a whole flush but for its last newline.
	pending bool
	// mark is the first bytes of the last whole line, at markAt. They hold its checksum, so
	// they say whether the bytes before end are still the ones read.
	mark    [sumLen]byte
	markAt  int64
	lines   int
	changes int
	header  []byte
	table   table
	// bad is the damaged lines before end. tail is the damage past it, and left the lines there.
	bad  []DamagedLine
	tail error
	left []line
}

func (v *view) size() int64 {
	if v.info == nil {
		return 0
	}
	return v.info.Size()
}

// damage is an error naming every damaged line, each one [ErrDamaged].
func (v *view) damage() error {
	if len(v.bad) == 0 {
		return v.tail
	}
	var errs []error
	for _, l := range v.bad {
		errs = append(errs, &lines.EntryError{Path: v.path, Line: l.Line, Err: l.Err})
	}
	return errors.Join(append(errs, v.tail)...)
}

func (v *view) reset() error {
	f := v.f
	*v = view{path: v.path, holds: v.holds}
	if f == nil {
		return nil
	}
	return f.Close()
}

// same reports whether info, nil for a missing file, is the file the view was read from,
// unchanged since. A held descriptor keeps a replaced file's identity from being reused.
func (v *view) same(info fs.FileInfo) bool {
	if info == nil || v.info == nil {
		return info == nil && v.info == nil
	}
	return info.Size() == v.info.Size() && info.ModTime().Equal(v.info.ModTime()) && os.SameFile(info, v.info)
}

// errRewritten is a file that did more than grow since the view was read.
var errRewritten = errors.New("file was rewritten")

// update brings the view up to info, the file as it is. It reads the bytes added, or the
// whole file when it did more than grow.
func (v *view) update(info fs.FileInfo) error {
	err := v.extend(info)
	if errors.Is(err, errRewritten) {
		return v.read()
	}
	return v.orReset(err)
}

// orReset empties the view after a failed read, so the next one starts over. Damage is not a
// failed read: the view holds the rest of the file.
func (v *view) orReset(err error) error {
	if err == nil || errors.Is(err, ErrDamaged) {
		return err
	}
	return errors.Join(err, v.reset())
}

// extend reads what was added since the view was read, and fails with errRewritten when that
// is not all that changed.
func (v *view) extend(info fs.FileInfo) error {
	if info == nil || v.info == nil || v.end == 0 || info.Size() < v.end || !os.SameFile(info, v.info) {
		return errRewritten
	}
	if info.Size() == v.end && !info.ModTime().Equal(v.info.ModTime()) {
		return errRewritten
	}
	var mark [sumLen]byte
	if _, err := v.f.ReadAt(mark[:], v.markAt); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if mark != v.mark {
		return errRewritten
	}
	data := make([]byte, info.Size()-v.end)
	n, err := v.f.ReadAt(data, v.end)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	v.info = info
	return v.ingest(data[:n])
}

// read fills the view from the whole file. A missing file is an empty store.
func (v *view) read() error {
	if err := v.reset(); err != nil {
		return err
	}
	return v.orReset(v.fill())
}

func (v *view) fill() error {
	f, err := openFile(v.path, os.O_RDWR)
	if errors.Is(err, fs.ErrPermission) {
		v.readOnly = err
		f, err = openFile(v.path, os.O_RDONLY)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	v.f = f
	if v.info, err = f.Stat(); err != nil {
		return err
	}
	data := make([]byte, v.info.Size())
	n, err := f.ReadAt(data, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return v.ingest(data[:n])
}

// line is one line of the file, parsed.
type line struct {
	at int64
	// flush is where the flush this line joined began. more is how many bytes follow the
	// first line of a flush of several. Both are 0 for a line flushed alone.
	flush, more int64
	text        []byte
	changes     []record
	err         error
}

// flight is the lines at the end of the data whose flush may not be whole.
type flight struct {
	lines []line
	// until is where the flush ends, 0 when its first line is lost.
	until int64
	bad   bool
}

// joins reports whether l is of the flush in flight.
func (f *flight) joins(l line) bool {
	return len(f.lines) > 0 && l.flush > 0 && l.flush <= f.lines[0].at
}

func (f *flight) add(l line, end int64) {
	if len(f.lines) == 0 && l.err == nil {
		f.until = end + l.more
	}
	f.lines = append(f.lines, l)
	f.bad = f.bad || l.err != nil
}

// ingest adds data, the file's bytes from end on, and fails with [ErrDamaged] while the view
// holds damage. A flush counts once its last newline is there, since that is written after
// the flush.
func (v *view) ingest(data []byte) error {
	if v.table.at == nil {
		n := bytes.Count(data, []byte{'\n'})
		v.table = table{records: make([]record, 0, n), at: make(map[string]int, n)}
	}
	var held flight
	var spare []record
	pos := 0
	for {
		n := bytes.IndexByte(data[pos:], '\n')
		if n < 0 {
			break
		}
		l := line{at: v.end + int64(pos), text: data[pos : pos+n], changes: spare[:0]}
		pos += n + 1
		if v.header == nil {
			if err := checkHeader(l.text, v.holds); err != nil {
				return err
			}
			v.header = slices.Clone(l.text)
			v.lines++
		} else {
			l.parse()
			if l.err == nil && !held.joins(l) {
				v.apply(held.lines)
				held = flight{}
			}
			if end := v.end + int64(pos); l.err != nil || l.more > 0 || len(held.lines) > 0 {
				held.add(l, end)
				spare = nil
				if held.bad || held.until != end {
					continue
				}
				v.apply(held.lines)
				held = flight{}
			} else {
				v.apply([]line{l})
				spare = l.changes
			}
		}
		copy(v.mark[:], l.text)
		v.markAt = l.at
		v.end += int64(pos)
		data, pos = data[pos:], 0
	}
	if v.header == nil && len(data) > 0 {
		return fmt.Errorf("%w: it has no whole first line", ErrForeign)
	}
	v.pending = v.unended(held, data, pos)
	v.left = held.lines
	if rest := data[pos:]; len(rest) > 0 {
		v.left = append(v.left, cutLine(v.end+int64(pos), rest))
	}
	v.tail = nil
	if v.tailDamaged(held, data, pos) {
		v.tail = v.tailErrors()
	}
	return v.damage()
}

// tailErrors names each line past end that does not read. When all do, the damage is to the
// last newline.
func (v *view) tailErrors() error {
	var errs []error
	for i, l := range v.left {
		if l.err != nil {
			errs = append(errs, &lines.EntryError{Path: v.path, Line: v.lines + i + 1, Err: l.err})
		}
	}
	if len(errs) == 0 {
		return &lines.EntryError{Path: v.path, Line: v.lines + len(v.left), Err: ErrDamaged}
	}
	return errors.Join(errs...)
}

// cutLine is the line in rest, the bytes after the last newline. When rest reads without its
// last byte, that byte was the newline before the damage.
func cutLine(at int64, rest []byte) line {
	l := line{at: at, text: rest[:len(rest)-1]}
	if l.parse(); l.err != nil {
		l.text = rest
	}
	return l
}

func (v *view) apply(all []line) {
	for _, l := range all {
		v.lines++
		if l.err != nil {
			v.bad = append(v.bad, l.damaged(v.lines))
			continue
		}
		v.changes += len(l.changes)
		for _, r := range l.changes {
			r.line = v.lines
			if r.raw == nil {
				v.table.remove(r.key)
				continue
			}
			v.table.set(r)
		}
	}
}

// unended reports whether data, from pos on, is the last line of a flush that lacks only its
// newline. A writer is flushing it, or died before the newline reached the disk.
func (v *view) unended(held flight, data []byte, pos int) bool {
	if pos == len(data) || held.bad {
		return false
	}
	last := line{text: data[pos:]}
	last.parse()
	if len(held.lines) == 0 {
		return last.err == nil && last.flush == 0 && last.more == 0
	}
	return last.err == nil && held.joins(last) && held.until == v.end+int64(len(data))+1
}

// tailDamaged judges what is left of data: the lines held, and the bytes from pos on, which
// have no newline. A dead process leaves a flush short. A power cut can also leave zeros.
func (v *view) tailDamaged(held flight, data []byte, pos int) bool {
	rest := data[pos:]
	switch {
	case len(data) == 0 || bytes.IndexByte(data, 0) >= 0:
		return false
	case len(held.lines) == 0:
		return cutLine(0, rest).err == nil
	case held.until > v.end+int64(len(data)):
		return false
	}
	return held.until != 0 || len(rest) == 0 ||
		!slices.ContainsFunc(held.lines, func(l line) bool { return l.err == nil })
}

type header struct {
	Codec  string `json:"codec"`
	Format string `json:"format"`
	Holds  string `json:"holds,omitzero"`
}

const (
	codecName  = "jsonl"
	formatName = "codec.file/v1alpha1"
)

func checkHeader(text []byte, holds string) error {
	var h header
	if err := json.Unmarshal(text, &h); err != nil {
		return fmt.Errorf("%w: its first line does not describe it", ErrForeign)
	}
	if h != (header{Codec: codecName, Format: formatName, Holds: holds}) {
		return fmt.Errorf("%w: it is codec %q in format %q holding %q, and this store holds %q",
			ErrForeign, h.Codec, h.Format, h.Holds, holds)
	}
	return nil
}

const (
	sumOpen   = `{"sum":"`
	sumLen    = len(sumOpen) + 8 + len(`",`)
	flushOpen = `"flush":`
	moreOpen  = `"more":`
	keyOpen   = `"key":`
	putOpen   = `,"put":`
	deleted   = `,"delete":true`
	txOpen    = `"tx":[`
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// encodeFlush is the lines one flush at start saves. In a flush of several, the first says
// how many bytes follow it, and the others where it began.
func encodeFlush(bodies [][]byte, start int64) []byte {
	if len(bodies) == 1 {
		return append(appendLine(nil, nil, bodies[0]), '\n')
	}
	link := func(name string, n int64) []byte {
		return append(strconv.AppendInt([]byte(name), n, 10), ',')
	}
	var rest []byte
	began := link(flushOpen, start)
	for _, body := range bodies[1:] {
		rest = append(appendLine(rest, began, body), '\n')
	}
	first := appendLine(nil, link(moreOpen, int64(len(rest))), bodies[0])
	return append(append(first, '\n'), rest...)
}

// appendLine writes one line with no newline. link ties it to the others of its flush.
func appendLine(b, link, body []byte) []byte {
	start := len(b)
	b = append(append(append(append(b, sumOpen+`00000000",`...), link...), body...), '}')
	sum := sumPrefix(b[start+sumLen:])
	copy(b[start:], sum[:])
	return b
}

// appendBody writes the part of a line that says what changed.
func appendBody(b []byte, changes []record) ([]byte, error) {
	if len(changes) == 1 {
		return appendChange(b, changes[0])
	}
	return appendList(b, changes)
}

// sumPrefix is the start of the line whose other bytes are body.
func sumPrefix(body []byte) [sumLen]byte {
	const digits = "0123456789abcdef"
	var p [sumLen]byte
	copy(p[:], sumOpen+`00000000",`)
	sum := crc32.Checksum(body, castagnoli)
	for i := range 8 {
		p[len(sumOpen)+i] = digits[sum>>(28-4*i)&0xf]
	}
	return p
}

func appendList(b []byte, changes []record) ([]byte, error) {
	b = append(b, txOpen...)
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
	b = append(append(b, keyOpen...), key...)
	if r.raw == nil {
		return append(b, deleted...), nil
	}
	return append(append(b, putOpen...), r.raw...), nil
}

// errUnknownLine is a line with a good checksum in a form this build does not know.
var errUnknownLine = fmt.Errorf("%w: or this build does not know its form", ErrDamaged)

// cutLink reads the number after name from the start of b, and answers 0 without one.
func cutLink(b []byte, name string) (n int64, rest []byte, err error) {
	after, ok := bytes.CutPrefix(b, []byte(name))
	if !ok {
		return 0, b, nil
	}
	digits, rest, _ := bytes.Cut(after, []byte{','})
	n, err = strconv.ParseInt(string(digits), 10, 64)
	return n, rest, err
}

func (l *line) parse() {
	l.err = ErrDamaged
	if len(l.text) <= sumLen || sumPrefix(l.text[sumLen:]) != [sumLen]byte(l.text) {
		return
	}
	l.err = errUnknownLine
	b := l.text[sumLen : len(l.text)-1]
	var err error
	if l.flush, b, err = cutLink(b, flushOpen); err != nil {
		return
	}
	if l.more, b, err = cutLink(b, moreOpen); err != nil {
		return
	}
	if list, ok := bytes.CutPrefix(b, []byte(txOpen)); ok {
		l.parseList(list)
		return
	}
	if r, rest, ok := parseChange(b, true); ok && len(rest) == 0 {
		l.changes, l.err = append(l.changes, r), nil
	}
}

func (l *line) parseList(b []byte) {
	for len(b) > 0 && b[0] == '{' {
		r, rest, ok := parseChange(b[1:], false)
		if !ok || len(rest) < 2 || rest[0] != '}' {
			return
		}
		l.changes = append(l.changes, r)
		if len(rest) == 2 && rest[1] == ']' {
			l.err = nil
			return
		}
		if rest[1] != ',' {
			return
		}
		b = rest[2:]
	}
}

// parseChange reads one change from the start of b. alone says the change is the whole of
// b, so its record ends where b does and nothing looks for the end.
func parseChange(b []byte, alone bool) (r record, rest []byte, ok bool) {
	b, ok = bytes.CutPrefix(b, []byte(keyOpen))
	if !ok {
		return r, nil, false
	}
	n := valueLen(b)
	if n > 1 && b[0] == '"' && bytes.IndexByte(b[:n], '\\') < 0 {
		r.key = string(b[1 : n-1])
	} else if json.Unmarshal(b[:n], &r.key) != nil {
		return r, nil, false
	}
	b = b[n:]
	if after, ok := bytes.CutPrefix(b, []byte(deleted)); ok {
		return r, after, true
	}
	b, ok = bytes.CutPrefix(b, []byte(putOpen))
	if !ok || len(b) == 0 {
		return r, nil, false
	}
	n = len(b)
	if !alone {
		n = valueLen(b)
	}
	r.raw = b[:n:n]
	return r, b[n:], n > 0
}

// valueLen is the length of the JSON value b starts with, trusting that it is one.
func valueLen(b []byte) int {
	depth := 0
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '"':
			i += stringLen(b[i:]) - 1
			if depth == 0 {
				return min(i+1, len(b))
			}
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth <= 0 {
				return i + 1 + depth
			}
		case ',':
			if depth == 0 {
				return i
			}
		}
	}
	return len(b)
}

// stringLen is the length of the JSON string b starts with.
func stringLen(b []byte) int {
	for i := 1; i < len(b); {
		n := bytes.IndexByte(b[i:], '"')
		if n < 0 {
			break
		}
		escape := bytes.IndexByte(b[i:i+n], '\\')
		if escape < 0 {
			return i + n + 1
		}
		i += escape + 2
	}
	return len(b)
}
