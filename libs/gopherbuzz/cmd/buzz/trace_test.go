package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egladman/magus/libs/gopherbuzz/trace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (s *ParseSuite) TestRepeatableTrace() {
	s.requireOptions(opts{traces: []string{"a.buzz:1-3", "7-9"}, args: []string{"x.buzz"}},
		"--trace", "a.buzz:1-3", "--trace=7-9", "x.buzz")
}

func (s *ParseSuite) TestTraceOutput() {
	s.requireOptions(opts{traceOut: "t.jsonl", args: []string{"x.buzz"}}, "--trace-output", "t.jsonl", "x.buzz")
}

func (s *ParseSuite) TestTraceWithNoValue() {
	_, err := s.parse("--trace")
	s.Error(err)
}

func quietTrace(t *testing.T, specs ...string) *trace.Recorder {
	t.Helper()
	ranges := make([]trace.Range, 0, len(specs))
	for _, spec := range specs {
		r, err := trace.ParseRange(spec)
		require.NoError(t, err)
		ranges = append(ranges, r)
	}
	tracer, err := trace.New(trace.Options{Ranges: ranges, NoSyscalls: true, NoCounters: true})
	require.NoError(t, err)
	return tracer
}

func TestStartTraceReadsARangeWithNoFileAsTheScript(t *testing.T) {
	tracer, err := startTrace([]string{"2-4", "lib.buzz:9"}, "app.buzz")
	require.NoError(t, err)
	ranges := tracer.Finish().Ranges
	require.Len(t, ranges, 2)
	assert.Equal(t, "app.buzz", ranges[0].File)
	assert.Equal(t, "lib.buzz", ranges[1].File)
}

func TestStartTraceRefusesARangeItCannotRead(t *testing.T) {
	_, err := startTrace([]string{"app.buzz:x-9"}, "app.buzz")
	assert.EqualError(t, err, `trace range "app.buzz:x-9": start line "x" is not a number; write FILE:START-END`)
}

func TestFinishTraceWritesJSONLinesToTheHumanStreamWithNoPath(t *testing.T) {
	var human bytes.Buffer
	require.NoError(t, finishTrace(quietTrace(t, "app.buzz:1-2"), "", &human))
	lines := strings.Split(strings.TrimSuffix(human.String(), "\n"), "\n")
	require.Len(t, lines, 2)
	assert.True(t, strings.HasPrefix(lines[0], `{"type":"header","version":1,`), lines[0])
	assert.True(t, strings.HasPrefix(lines[1], `{"type":"range","file":"app.buzz","start":1,"end":2,"matched":false,`), lines[1])
}

func TestFinishTraceWritesTheFileAndSummarizesForTheHuman(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trace.jsonl")
	var human bytes.Buffer
	require.NoError(t, finishTrace(quietTrace(t, "app.buzz:1-2"), path, &human))
	written, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, 2, strings.Count(string(written), "\n"), "a header line and one line a range")
	assert.Equal(t, "trace app.buzz:1-2: no code that ran holds these lines\n", human.String())
}

func TestFinishTraceSaysWhichFlagNamedAPathItCannotWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "trace.jsonl")
	err := finishTrace(quietTrace(t, "app.buzz:1-2"), path, &bytes.Buffer{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--trace-output: ")
}

func TestRunTracesTheScriptItRuns(t *testing.T) {
	dir := t.TempDir()
	script, record := filepath.Join(dir, "app.buzz"), filepath.Join(dir, "trace.jsonl")
	require.NoError(t, os.WriteFile(script, []byte("var n = 1;\nn = n + 1;\n"), 0o600))
	require.NoError(t, run(t.Context(), opts{args: []string{script}, traces: []string{"2-2"}, traceOut: record}))
	written, err := os.ReadFile(record)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSuffix(string(written), "\n"), "\n")
	require.Len(t, lines, 2)
	assert.Contains(t, lines[1], `"start":2,"end":2,"matched":true,`)
}
