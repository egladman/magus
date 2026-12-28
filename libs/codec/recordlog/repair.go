package recordlog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"unicode/utf8"

	"github.com/egladman/magus/libs/codec/json"
)

// RepairResult is what a successful [Store.Repair] did.
type RepairResult struct {
	// Rewritten is false when nothing was damaged. The file was left alone, and the other
	// fields are empty.
	Rewritten bool
	// Removed is the lines taken out, in file order. When Rewritten is true and Removed is
	// empty, the damage was mended and no record was lost.
	Removed []*LineError
	// SavedPath is the file the removed lines were added to. It is set only when Removed has
	// lines.
	SavedPath string
}

// damagedSuffix holds a dot, so no store can have the name.
const damagedSuffix = ".damaged"

// Repair rewrites a damaged file with every record that still reads. It first adds the other
// lines to a second file beside it. It leaves an undamaged file alone.
//
// Check the lines it removed. A key whose newer change was lost has its older record again,
// even if that change deleted it. Repairing again after an error is safe.
func (s *Store[T]) Repair(ctx context.Context) (RepairResult, error) { return s.file.repair(ctx) }

func (f *storeFile) repair(ctx context.Context) (RepairResult, error) {
	if _, err := f.markInTransaction(ctx); err != nil {
		return RepairResult{}, err
	}
	var result RepairResult
	err := f.saveAlone(ctx, func() error {
		var err error
		result, err = f.repairLocked()
		return err
	})
	if err != nil {
		return RepairResult{}, fmt.Errorf("repair %s: %w", f.path, err)
	}
	return result, nil
}

// repairLocked is repair for a caller that holds the file lock.
func (f *storeFile) repairLocked() (result RepairResult, err error) {
	if err := f.readAll(); err != nil && !isLineError(err) {
		return RepairResult{}, err
	}
	if err := f.addMissingNewline(); err != nil && !isLineError(err) {
		return RepairResult{}, err
	}
	whole, err := f.readWholeFile()
	if err != nil {
		return RepairResult{}, err
	}
	defer func() { err = errors.Join(err, whole.reset()) }()
	switch {
	case whole.state == fileMissing:
		return RepairResult{}, fs.ErrNotExist
	case whole.lineErrors() == nil:
		return RepairResult{Rewritten: false}, nil
	case whole.notWritable != nil:
		return RepairResult{}, whole.notWritable
	}
	kept, removed := whole.salvage()
	for _, line := range removed {
		if errors.Is(line, ErrUnknownFormat) {
			return RepairResult{}, fmt.Errorf("a newer program may read this line: %w", line)
		}
	}
	if len(removed) == 0 {
		if err := f.replace(whole, kept); err != nil {
			return RepairResult{}, fmt.Errorf("rewrite the file: %w", err)
		}
		return RepairResult{Rewritten: true}, nil
	}
	savedPath := f.path + damagedSuffix
	// On the disk before the store changes, so a crash loses nothing.
	if err := appendDamaged(savedPath, removed, whole.info.Mode().Perm()); err != nil {
		return RepairResult{}, fmt.Errorf("save the damaged lines: %w", err)
	}
	if err := f.replace(whole, kept); err != nil {
		return RepairResult{}, fmt.Errorf("rewrite without the lines saved in %s: %w", savedPath, err)
	}
	return RepairResult{Rewritten: true, Removed: removed, SavedPath: savedPath}, nil
}

// damagedEntry is one line in the file of damaged lines.
type damagedEntry struct {
	Line   int    `json:"line"`
	Offset int64  `json:"offset"`
	Error  string `json:"error"`
	// Text is the line when it is UTF-8, and Bytes is the line when it is not.
	Text  string `json:"text,omitzero"`
	Bytes []byte `json:"bytes,omitempty"`
}

func newDamagedEntry(l *LineError) damagedEntry {
	entry := damagedEntry{Line: l.Line, Offset: l.Offset, Error: l.Err.Error()}
	if utf8.Valid(l.Text) {
		entry.Text = string(l.Text)
	} else {
		entry.Bytes = l.Text
	}
	return entry
}

// appendDamaged adds removed to the file at path. It replaces that file with a longer one, so
// a crash leaves the lines of every earlier repair.
func appendDamaged(path string, removed []*LineError, perm fs.FileMode) error {
	var entries [][]byte
	earlier, err := readDamaged(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if len(earlier) > 0 {
		entries = append(entries, earlier)
	}
	for _, line := range removed {
		entry, err := json.Marshal(newDamagedEntry(line))
		if err != nil {
			return err
		}
		entries = append(entries, entry)
	}
	return replaceContents(path, bytes.Join(entries, []byte{'\n'}), perm)
}

// readDamaged returns the lines of earlier repairs, less the last newline.
func readDamaged(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a plain file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(data, []byte{'\n'}), nil
}
