package recordlog

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
)

// record is one key's saved JSON, or its deletion.
type record struct {
	kind recordKind
	// saved says the file holds it, at line and offset.
	saved  bool
	key    string
	raw    []byte
	line   int
	offset int64
}

// recordKind is what a record says about its key.
type recordKind uint8

const (
	recordEmptied recordKind = iota // a slot in a table whose record has moved or gone
	recordPut
	recordDeleted
)

// table is records by key, in the order of their last change.
type table struct {
	records []record
	at      map[string]int
}

func newTable(size int) table {
	return table{records: make([]record, 0, size), at: make(map[string]int, size)}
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
		t.records[i] = record{kind: recordEmptied}
		delete(t.at, key)
	}
}

func (t *table) trim() {
	t.records = slices.DeleteFunc(t.records, func(r record) bool { return r.kind == recordEmptied })
	for i, r := range t.records {
		t.at[r.key] = i
	}
}

// merged is t's records with the changes in later made to them.
func (t *table) merged(later *table) []record {
	out := make([]record, 0, len(t.records)+len(later.records))
	for _, r := range t.records {
		if _, changed := later.at[r.key]; r.kind == recordPut && !changed {
			out = append(out, r)
		}
	}
	for _, r := range later.records {
		if r.kind == recordPut {
			out = append(out, r)
		}
	}
	return out
}

// snapshot is what has been read of a store's file.
type snapshot struct {
	path  string
	holds string

	state fileState
	file  *os.File
	info  fs.FileInfo
	// notWritable is why the file could only be opened for reading.
	notWritable error

	table table
	// changes counts the changes read, to compare with the records left.
	changes int
	// lines counts the finished lines, the header included.
	lines int
	// end is the offset after the last finished save. No writer changes a byte before it.
	end int64
	// lastChecksum is the start of the last finished line, at lastLineOffset. While it is the
	// same, so are the bytes before end.
	lastChecksum   [checksumFieldLen]byte
	lastLineOffset int64
	// damaged is the lines before end that do not read.
	damaged []*LineError

	tail tailState
	// tailBytes is what follows end.
	tailBytes []byte
	// tailDamage names the lines in tailBytes that do not read. It is set for tailDamaged only.
	tailDamage []*LineError
}

// fileState is what a snapshot's file was when it was last read.
type fileState int

const (
	fileUnread fileState = iota // never read, or the last read failed
	fileMissing
	fileEmpty // it has no header yet
	fileStarted
)

// tailState is what the bytes after the last finished save are.
type tailState int

const (
	tailEmpty        tailState = iota
	tailUnfinished             // a save that stopped part way; the next save drops it
	tailNeedsNewline           // a whole save but for its last newline; it is kept
	tailDamaged                // a finished save whose bytes changed
)

// wholeFile is the file, read from first byte to last by the holder of the file lock, or the
// finding that there is none. No other goroutine reads into it.
type wholeFile struct{ snapshot }

// checkReplace says why the file may not be replaced by what w holds.
func (w *wholeFile) checkReplace() error {
	switch {
	case w.state == fileUnread:
		return errors.New("the file was not read")
	case w.notWritable != nil:
		return w.notWritable
	case w.tail == tailNeedsNewline:
		return errors.New("the last save still needs its newline")
	}
	if w.state != fileMissing {
		if read := w.end + int64(len(w.tailBytes)); read != w.info.Size() {
			return fmt.Errorf("read %d of the file's %d bytes: %w", read, w.info.Size(), io.ErrUnexpectedEOF)
		}
	}
	current, err := w.isCurrent()
	if err != nil {
		return err
	}
	if !current {
		return errors.New("the file changed after it was read")
	}
	return nil
}

// lineErrors joins a [LineError] for each line that does not read.
func (s *snapshot) lineErrors() error {
	if len(s.damaged) == 0 && len(s.tailDamage) == 0 {
		return nil
	}
	var errs []error
	for _, l := range slices.Concat(s.damaged, s.tailDamage) {
		errs = append(errs, l)
	}
	return errors.Join(errs...)
}

func (s *snapshot) lineError(line fileLine, err error) *LineError {
	return &LineError{Path: s.path, Line: line.number, Offset: line.offset, Text: slices.Clone(line.text), Err: err}
}

func (s *snapshot) reset() error {
	file := s.file
	*s = snapshot{path: s.path, holds: s.holds}
	if file == nil {
		return nil
	}
	return file.Close()
}

// isCurrent reports whether the file is as it was when it was last read. The open descriptor
// keeps a replaced file's identity from being reused.
func (s *snapshot) isCurrent() (bool, error) {
	info, err := os.Stat(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return s.state == fileMissing, nil
	}
	if err != nil {
		return false, err
	}
	if s.state != fileEmpty && s.state != fileStarted {
		return false, nil
	}
	return info.Size() == s.info.Size() && info.ModTime().Equal(s.info.ModTime()) && os.SameFile(info, s.info), nil
}

// errRewritten means the file did more than grow since it was read.
var errRewritten = errors.New("file was rewritten")

// readNew reads the bytes added to the file, or all of it when it did more than grow.
func (s *snapshot) readNew() error {
	added, err := s.readAdded()
	if errors.Is(err, errRewritten) {
		return s.readAll()
	}
	if err != nil {
		return errors.Join(err, s.reset())
	}
	return s.ingestOrReset(added)
}

// readAdded returns the bytes after end. It fails with errRewritten when those are not all
// that changed.
func (s *snapshot) readAdded() ([]byte, error) {
	if s.state != fileStarted {
		return nil, errRewritten
	}
	info, err := os.Stat(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errRewritten
	}
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, s.info) || info.Size() < s.end ||
		info.Size() == s.end && !info.ModTime().Equal(s.info.ModTime()) {
		return nil, errRewritten
	}
	if info.Size() == s.end {
		return nil, nil
	}
	var checksum [checksumFieldLen]byte
	if _, err := s.file.ReadAt(checksum[:], s.lastLineOffset); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if checksum != s.lastChecksum {
		return nil, errRewritten
	}
	s.info = info
	return s.readRange(s.end, info.Size())
}

// readAll starts over from the first byte of the file.
func (s *snapshot) readAll() error {
	if err := s.reset(); err != nil {
		return err
	}
	data, err := s.open()
	if errors.Is(err, fs.ErrNotExist) {
		s.state = fileMissing
		return nil
	}
	if err != nil {
		return errors.Join(err, s.reset())
	}
	return s.ingestOrReset(data)
}

// open opens the file, for writing if it may, and returns its bytes.
func (s *snapshot) open() ([]byte, error) {
	file, err := openFile(s.path, os.O_RDWR)
	if errors.Is(err, fs.ErrPermission) {
		s.notWritable = err
		file, err = openFile(s.path, os.O_RDONLY)
	}
	if err != nil {
		return nil, err
	}
	s.file = file
	if s.info, err = file.Stat(); err != nil {
		return nil, err
	}
	return s.readRange(0, s.info.Size())
}

// readRange reads the file from one offset to another, or to its end if that comes first.
func (s *snapshot) readRange(from, to int64) ([]byte, error) {
	data := make([]byte, to-from)
	n, err := s.file.ReadAt(data, from)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return data[:n], nil
}

// ingestOrReset is ingest, starting over after an error that is not about single lines.
func (s *snapshot) ingestOrReset(data []byte) error {
	err := s.ingest(data)
	if err == nil || isLineError(err) {
		return err
	}
	return errors.Join(err, s.reset())
}

// ingest adds data, the bytes of the file from end on. A flush counts once its last newline
// is there, since that is written after the flush.
func (s *snapshot) ingest(data []byte) error {
	if s.state != fileStarted {
		if len(data) == 0 {
			s.state = fileEmpty
			return nil
		}
		rest, err := s.ingestHeader(data)
		if err != nil {
			return err
		}
		data = rest
	}
	start := s.end // the offset of data[0]
	number, offset := s.lines+1, s.end
	var group flushGroup
	var buf []record // used again for each line, so most lines allocate nothing
	for {
		text, _, found := bytes.Cut(data[offset-start:], []byte{'\n'})
		if !found {
			break
		}
		line := fileLine{number: number, offset: offset, text: text}
		number, offset = number+1, line.end()
		tx, err := parseSavedTx(line, buf)
		if err != nil {
			group.addDamaged(line, s.lineError(line, err))
			continue
		}
		if !group.includes(tx) {
			s.apply(&group) // a later flush has begun, so this one is over
		}
		group.add(tx)
		buf = nil // the group holds it
		if group.complete() {
			s.apply(&group)
			buf = tx.changes[:0]
		}
	}
	s.tailBytes = data[s.end-start:]
	s.tail = s.classifyTail(&group)
	s.tailDamage = nil
	if s.tail == tailDamaged {
		s.tailDamage = s.damagedTailLines()
	}
	return s.lineErrors()
}

// ingestHeader reads the first line and returns what follows it.
func (s *snapshot) ingestHeader(data []byte) (rest []byte, err error) {
	text, rest, found := bytes.Cut(data, []byte{'\n'})
	if !found {
		return nil, fmt.Errorf("%w: it has no whole first line", ErrWrongFile)
	}
	if err := checkHeader(text, s.holds); err != nil {
		return nil, err
	}
	s.state = fileStarted
	s.table = newTable(bytes.Count(rest, []byte{'\n'}))
	s.advance(fileLine{number: 1, offset: 0, text: text})
	return rest, nil
}

// apply makes the changes of group and empties it.
func (s *snapshot) apply(group *flushGroup) {
	if group.empty() {
		return
	}
	for _, tx := range group.txs {
		s.changes += len(tx.changes)
		for _, r := range tx.changes {
			r.saved, r.line, r.offset = true, tx.line.number, tx.line.offset
			if r.kind == recordDeleted {
				s.table.remove(r.key)
				continue
			}
			s.table.set(r)
		}
	}
	s.damaged = append(s.damaged, group.damaged...)
	s.advance(group.last)
	*group = flushGroup{txs: group.txs[:0]}
}

// advance makes line the last finished one.
func (s *snapshot) advance(line fileLine) {
	s.lines, s.end = line.number, line.end()
	s.lastLineOffset, s.lastChecksum = line.offset, [checksumFieldLen]byte{}
	copy(s.lastChecksum[:], line.text)
}

// flushGroup is the transactions of one flush, collected until the last arrives.
type flushGroup struct {
	txs     []savedTx
	damaged []*LineError
	start   int64
	last    fileLine
}

func (g *flushGroup) empty() bool { return len(g.txs) == 0 && len(g.damaged) == 0 }

func (g *flushGroup) add(tx savedTx) {
	g.extend(tx.line)
	g.txs = append(g.txs, tx)
}

func (g *flushGroup) addDamaged(line fileLine, err *LineError) {
	g.extend(line)
	g.damaged = append(g.damaged, err)
}

func (g *flushGroup) extend(line fileLine) {
	if g.empty() {
		g.start = line.offset
	}
	g.last = line
}

// includes reports whether tx is of the same flush.
func (g *flushGroup) includes(tx savedTx) bool {
	return !g.empty() && tx.position == flushedLater && tx.flushStart <= g.start
}

// end is where the flush ends. Only its first line says, so damage there leaves it unknown.
func (g *flushGroup) end() (offset int64, known bool) {
	if len(g.txs) == 0 || g.txs[0].line.offset != g.start {
		return 0, false
	}
	return g.txs[0].flushEnd, true
}

func (g *flushGroup) complete() bool {
	end, known := g.end()
	return known && end == g.last.end() && len(g.damaged) == 0
}

// lacksOnlyNewline reports whether last, a line with no newline, is the rest of the flush.
func (g *flushGroup) lacksOnlyNewline(last fileLine) bool {
	tx, err := parseSavedTx(last, nil)
	if err != nil {
		return false
	}
	if g.empty() {
		return tx.position == flushedAlone
	}
	end, known := g.end()
	return known && end == last.end() && len(g.damaged) == 0 && g.includes(tx)
}

// classifyTail judges tailBytes. group is the whole lines there.
func (s *snapshot) classifyTail(group *flushGroup) tailState {
	if len(s.tailBytes) == 0 {
		return tailEmpty
	}
	size := s.end + int64(len(s.tailBytes))
	text := s.tailBytes[bytes.LastIndexByte(s.tailBytes, '\n')+1:]
	last := fileLine{offset: size - int64(len(text)), text: text}
	end, endKnown := group.end()
	switch {
	case group.lacksOnlyNewline(last):
		return tailNeedsNewline
	case bytes.IndexByte(s.tailBytes, 0) >= 0:
		return tailUnfinished // a power cut can leave zeros
	case group.empty():
		if _, err := parseDamagedNewline(last); err != nil {
			return tailUnfinished
		}
		return tailDamaged
	case endKnown && end > size:
		return tailUnfinished
	case !endKnown && len(text) > 0 && len(group.txs) > 0:
		return tailUnfinished
	}
	return tailDamaged
}

// parseDamagedNewline parses a last line whose final byte was its newline before the damage.
func parseDamagedNewline(line fileLine) (savedTx, error) {
	line.text = line.text[:len(line.text)-1]
	return parseSavedTx(line, nil)
}

// tailLines is the lines in tailBytes. The last may have no newline.
func (s *snapshot) tailLines() []fileLine {
	var out []fileLine
	number, offset := s.lines+1, s.end
	for text := range bytes.SplitSeq(bytes.TrimSuffix(s.tailBytes, []byte{'\n'}), []byte{'\n'}) {
		line := fileLine{number: number, offset: offset, text: text}
		out = append(out, line)
		number, offset = number+1, line.end()
	}
	return out
}

// parseTail parses the lines of a damaged tail.
func (s *snapshot) parseTail() (txs []savedTx, damaged []*LineError) {
	for _, line := range s.tailLines() {
		parse := func() (savedTx, error) { return parseSavedTx(line, nil) }
		if line.end() > s.end+int64(len(s.tailBytes)) {
			parse = func() (savedTx, error) { return parseDamagedNewline(line) }
		}
		tx, err := parse()
		if err != nil {
			damaged = append(damaged, s.lineError(line, err))
			continue
		}
		txs = append(txs, tx)
	}
	return txs, damaged
}

// damagedTailLines is the lines to report in a damaged tail. When all of them read, the
// damage is to the last newline.
func (s *snapshot) damagedTailLines() []*LineError {
	_, damaged := s.parseTail()
	if len(damaged) > 0 {
		return damaged
	}
	all := s.tailLines()
	return []*LineError{s.lineError(all[len(all)-1], ErrDamaged)}
}

// salvage returns every record that still reads, and the lines that do not.
func (s *snapshot) salvage() (kept []record, removed []*LineError) {
	removed = slices.Clone(s.damaged)
	var later table
	switch s.tail {
	case tailDamaged:
		txs, damaged := s.parseTail()
		removed = append(removed, damaged...)
		for _, tx := range txs {
			for _, r := range tx.changes {
				later.set(r)
			}
		}
	case tailUnfinished:
		for _, line := range s.tailLines() {
			removed = append(removed, s.lineError(line, ErrUnfinished))
		}
	case tailEmpty, tailNeedsNewline:
	}
	return s.table.merged(&later), removed
}
