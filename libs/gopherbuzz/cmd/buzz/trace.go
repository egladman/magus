package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/egladman/magus/libs/gopherbuzz/trace"
)

// startTrace builds the tracer for the --trace ranges. A range that names no
// file means the script being run, which is entry.
func startTrace(specs []string, entry string) (*trace.Recorder, error) {
	ranges := make([]trace.Range, 0, len(specs))
	for _, spec := range specs {
		r, err := trace.ParseRange(spec)
		if err != nil {
			return nil, err
		}
		if r.File == "" {
			r.File = entry
		}
		ranges = append(ranges, r)
	}
	return trace.New(trace.Options{Ranges: ranges})
}

// finishTrace writes the record. With a path the JSON lines go to that file
// and the summary to human; with none the JSON lines go to human alone.
func finishTrace(t *trace.Recorder, path string, human io.Writer) error {
	report := t.Finish()
	if path == "" {
		return report.WriteJSONL(human)
	}
	f, err := os.Create(path) //nolint:gosec // G304: the path is the caller's own --trace-output
	if err != nil {
		return fmt.Errorf("--trace-output: %w", err)
	}
	werr := report.WriteJSONL(f)
	if err := errors.Join(werr, f.Close()); err != nil {
		return fmt.Errorf("--trace-output %s: %w", path, err)
	}
	_, err = io.WriteString(human, report.Summary())
	return err
}
