package file

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"unicode/utf8"

	"github.com/egladman/magus/libs/codec/json"
)

// SetAside is what a repair could not keep.
type SetAside struct {
	// Path is the file that holds the lines, empty when there are none.
	Path  string
	Lines []DamagedLine
}

// DamagedLine is a line of a store's file that does not read.
type DamagedLine struct {
	// Line counts from 1, and Offset is where in the file the line began.
	Line   int
	Offset int64
	Text   []byte
	Err    error
}

// MarshalJSON gives the text as a string, or in base64 as "bytes" when it is not UTF-8.
func (l DamagedLine) MarshalJSON() ([]byte, error) {
	out := struct {
		Line   int    `json:"line"`
		Offset int64  `json:"offset"`
		Error  string `json:"error"`
		Text   string `json:"text,omitzero"`
		Bytes  []byte `json:"bytes,omitempty"`
	}{Line: l.Line, Offset: l.Offset, Error: l.Err.Error()}
	if utf8.Valid(l.Text) {
		out.Text = string(l.Text)
	} else {
		out.Bytes = l.Text
	}
	return json.Marshal(out)
}

// asideSuffix holds a dot, so no store can have the name.
const asideSuffix = ".damaged"

// Repair rewrites a damaged file with every record that still reads, once the other lines are
// safe in a file beside it. It leaves a whole file alone.
//
// Check the lines it returns. A key whose newer change was lost has its older record again,
// even if that change deleted it. Repairing again after an error is safe.
func (s *Store[T]) Repair(ctx context.Context) (SetAside, error) {
	if _, err := s.enter(ctx); err != nil {
		return SetAside{}, err
	}
	ctx, cancel := boundWait(ctx)
	defer cancel()
	if err := s.writers.lead(ctx, s.lockPath); err != nil {
		return SetAside{}, err
	}
	var out SetAside
	err := s.whileLeading(ctx, func() (err error) {
		out, err = s.repair()
		return err
	})
	if err != nil {
		return out, fmt.Errorf("repair %s: %w", s.path, err)
	}
	return out, nil
}

// repair is Repair for a caller that holds the file lock.
func (s *Store[T]) repair() (SetAside, error) {
	for _, step := range []func() error{s.reread, s.finish} {
		if err := step(); err != nil && !errors.Is(err, ErrDamaged) {
			return SetAside{}, err
		}
	}
	s.mu.RLock()
	damage, readOnly := s.view.damage(), s.view.readOnly
	kept, lost := s.view.salvage()
	s.mu.RUnlock()
	switch {
	case damage == nil:
		return SetAside{}, nil
	case readOnly != nil:
		return SetAside{}, readOnly
	}
	for _, l := range lost {
		if errors.Is(l.Err, errUnknownLine) {
			return SetAside{}, fmt.Errorf("line %d has a good checksum, so a newer build may read it: %w", l.Line, l.Err)
		}
	}
	var out SetAside
	if len(lost) > 0 {
		if err := s.setAside(lost); err != nil {
			return SetAside{}, fmt.Errorf("set the damaged lines aside: %w", err)
		}
		out = SetAside{Path: s.path + asideSuffix, Lines: lost}
	}
	return out, s.rewrite(kept)
}

// setAside adds lost to the file beside the store. It replaces that file with a longer one, so
// a crash leaves the lines of every earlier repair.
func (s *Store[T]) setAside(lost []DamagedLine) error {
	path := s.path + asideSuffix
	var data []byte
	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a plain file", path)
		}
		if data, err = os.ReadFile(path); err != nil {
			return err
		}
	}
	data = bytes.TrimSuffix(data, []byte{'\n'})
	for _, l := range lost {
		text, err := json.Marshal(l)
		if err != nil {
			return err
		}
		if len(data) > 0 {
			data = append(data, '\n')
		}
		data = append(data, text...)
	}
	return replaceWith(path, data, s.perm())
}

// salvage is every record that still reads, and the lines that do not.
func (v *view) salvage() (kept []record, lost []DamagedLine) {
	lost = slices.Clone(v.bad)
	var later table
	for i, l := range v.left {
		if v.tail == nil {
			l.err = errNotSaved
		}
		if l.err != nil {
			lost = append(lost, l.damaged(v.lines+i+1))
			continue
		}
		for _, r := range l.changes {
			later.set(r)
		}
	}
	return v.table.merged(&later), lost
}

func (l *line) damaged(n int) DamagedLine {
	return DamagedLine{Line: n, Offset: l.at, Text: l.text, Err: l.err}
}
