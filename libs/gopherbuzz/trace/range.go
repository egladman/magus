package trace

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

// MaxRanges is how many ranges one Recorder takes.
const MaxRanges = 64

// Range is a span of source lines in one file. Start and End are 1-based and
// both inclusive.
type Range struct {
	// File names the source file as the chunk was stamped, or a trailing part
	// of that path. Empty matches every chunk, stamped or not.
	File  string
	Start int
	End   int
}

// ParseRange reads file:start-end, file:line, start-end or line. The file is
// everything before the last colon, so a Windows drive letter stays in it.
func ParseRange(spec string) (Range, error) {
	file, lines := "", spec
	if at := strings.LastIndexByte(spec, ':'); at >= 0 {
		file, lines = spec[:at], spec[at+1:]
	}
	first, last, spans := strings.Cut(lines, "-")
	if !spans {
		last = first
	}
	start, err := strconv.Atoi(first)
	if err != nil {
		return Range{}, fmt.Errorf("trace range %q: start line %q is not a number; write FILE:START-END", spec, first)
	}
	end, err := strconv.Atoi(last)
	if err != nil {
		return Range{}, fmt.Errorf("trace range %q: end line %q is not a number; write FILE:START-END", spec, last)
	}
	r := Range{File: file, Start: start, End: end}
	if err := r.check(); err != nil {
		return Range{}, err
	}
	return r, nil
}

func (r Range) check() error {
	if r.Start < 1 || r.End < r.Start {
		return fmt.Errorf("trace range %s: lines run from 1 and the end is not before the start", r)
	}
	return nil
}

// String writes the range the way ParseRange reads it.
func (r Range) String() string {
	lines := strconv.Itoa(r.Start) + "-" + strconv.Itoa(r.End)
	if r.File == "" {
		return lines
	}
	return r.File + ":" + lines
}

func (r Range) holds(file string, line int) bool {
	return line >= r.Start && line <= r.End && r.names(file)
}

// names reports whether the range's file is file or a trailing part of it,
// cut at a path separator.
func (r Range) names(file string) bool {
	if r.File == "" || r.File == file {
		return true
	}
	want, got := filepath.ToSlash(r.File), filepath.ToSlash(file)
	return strings.HasSuffix(got, "/"+strings.TrimPrefix(want, "./"))
}
