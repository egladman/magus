package trace

import (
	"encoding/binary"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// traceStream writes the Go execution trace wire format by hand, so the
// reader is checked against the format and not against itself.
type traceStream struct{ out []byte }

func newTraceStream(version string) *traceStream {
	return &traceStream{out: []byte("go 1." + version + " trace\x00\x00\x00")}
}

func varints(values ...uint64) []byte {
	var out []byte
	for _, v := range values {
		out = binary.AppendUvarint(out, v)
	}
	return out
}

func (s *traceStream) batch(gen, base uint64, body []byte) {
	s.out = append(s.out, evEventBatch)
	s.out = append(s.out, varints(gen, 1, base, uint64(len(body)))...)
	s.out = append(s.out, body...)
}

func (s *traceStream) stringTable(gen uint64, table map[uint64]string) {
	body := []byte{evStrings}
	for id, text := range table {
		body = append(body, evString)
		body = append(body, varints(id, uint64(len(text)))...)
		body = append(body, text...)
	}
	s.batch(gen, 0, body)
}

// stackTable writes each stack as its function-name string ids, innermost first.
func (s *traceStream) stackTable(gen uint64, table map[uint64][]uint64) {
	body := []byte{evStacks}
	for id, funcs := range table {
		body = append(body, evStack)
		body = append(body, varints(id, uint64(len(funcs)))...)
		for _, fn := range funcs {
			body = append(body, varints(0x1000, fn, 99, 12)...) // pc, function, file, line
		}
	}
	s.batch(gen, 0, body)
}

func (s *traceStream) endGeneration() { s.out = append(s.out, evEndOfGeneration) }

func mark(dt, value uint64) []byte {
	return append([]byte{evUserLog}, varints(dt, 0, strMarkKey, value, 0)...)
}

func syscallEvent(dt, stack uint64) []byte {
	return append([]byte{evGoSyscallBegin}, varints(dt, 0, stack)...)
}

// String and stack ids of the generation the tests build.
const (
	strMarkKey = iota + 1
	strEnter0
	strExit0
	strEntersyscall
	strSyscallWrite
	strOSWrite
	strVMExec
	strTracerEnter
	strTracerCall
	strOtherGoroutine

	stackFromVM      = 1
	stackOffVM       = 2
	stackFromTracer  = 3
	stackUnderNative = 4
)

var testStrings = map[uint64]string{
	strMarkKey:        markKey,
	strEnter0:         "+0",
	strExit0:          "-0",
	strEntersyscall:   "runtime.entersyscall",
	strSyscallWrite:   "syscall.write",
	strOSWrite:        "os.(*File).Write",
	strVMExec:         vmFrame + "Exec",
	strTracerEnter:    tracerFrame + "enter",
	strTracerCall:     tracerCallFrame,
	strOtherGoroutine: "net/http.(*conn).serve",
}

var testStacks = map[uint64][]uint64{
	stackFromVM:      {strEntersyscall, strSyscallWrite, strOSWrite, strVMExec},
	stackOffVM:       {strSyscallWrite, strOtherGoroutine},
	stackFromTracer:  {strSyscallWrite, strTracerEnter, strVMExec},
	stackUnderNative: {strSyscallWrite, strTracerCall, strVMExec},
}

// oneGeneration holds a call before the range, then the range's entry.
// One call of each kind of stack follows, then the exit and a last call.
func oneGeneration() *traceStream {
	s := newTraceStream("26")
	s.batch(1, 100, join(
		syscallEvent(1, stackFromVM),
		mark(1, strEnter0),
		syscallEvent(1, stackFromVM),
		syscallEvent(1, stackOffVM),
		syscallEvent(1, stackFromTracer),
		syscallEvent(1, stackUnderNative),
		mark(1, strExit0),
		syscallEvent(1, stackFromVM),
	))
	s.stringTable(1, testStrings)
	s.stackTable(1, testStacks)
	s.endGeneration()
	return s
}

func join(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func TestGoTraceCountsTheInterpretersCallsInsideARange(t *testing.T) {
	g := newGoTrace(1)
	n, err := g.Write(oneGeneration().out)
	require.NoError(t, err)
	assert.Equal(t, len(oneGeneration().out), n)
	require.NoError(t, g.err)
	assert.Equal(t, []map[string]uint64{{"syscall.write": 2}}, g.counts,
		"the VM's own call and the one under a native count; the call off the VM and the tracer's own do not")
}

func TestGoTraceReadsAStreamThatArrivesAByteAtATime(t *testing.T) {
	g := newGoTrace(1)
	for _, b := range oneGeneration().out {
		_, err := g.Write([]byte{b})
		require.NoError(t, err)
	}
	require.NoError(t, g.err)
	assert.Equal(t, []map[string]uint64{{"syscall.write": 2}}, g.counts)
}

func TestGoTraceKeepsARangeEnteredAcrossGenerations(t *testing.T) {
	s := newTraceStream("23")
	s.batch(1, 100, mark(1, strEnter0))
	s.stringTable(1, testStrings)
	// Formats before go 1.26 mark no generation end: the next number does.
	s.batch(2, 200, syscallEvent(1, stackFromVM))
	s.stringTable(2, testStrings)
	s.stackTable(2, testStacks)

	g := newGoTrace(1)
	_, err := g.Write(s.out)
	require.NoError(t, err)
	assert.Equal(t, []map[string]uint64{{"syscall.write": 1}}, g.finish(), "finish closes the last generation")
}

func TestGoTraceOrdersBatchesByTime(t *testing.T) {
	s := newTraceStream("26")
	// The later batch is written first, as another thread's buffer may be.
	s.batch(1, 300, join(syscallEvent(1, stackFromVM), mark(1, strExit0)))
	s.batch(1, 100, join(syscallEvent(1, stackFromVM), mark(1, strEnter0)))
	s.stringTable(1, testStrings)
	s.stackTable(1, testStacks)
	s.endGeneration()

	g := newGoTrace(1)
	_, err := g.Write(s.out)
	require.NoError(t, err)
	assert.Equal(t, []map[string]uint64{{"syscall.write": 1}}, g.counts, "only the call between entry and exit")
}

func TestGoTraceRefusesAFormatItDoesNotKnow(t *testing.T) {
	g := newGoTrace(1)
	g.started = true
	_, err := g.Write(newTraceStream("99").out)
	require.NoError(t, err, "a reader that failed keeps taking writes, so the runtime's tracer is not blocked")
	assert.Equal(t, Backend{
		Name:   goTraceName,
		Reason: "the execution trace could not be read: this reader knows the go 1.22 to 1.26 trace formats, and the runtime wrote go 1.99",
	}, g.backend())
}

func TestGoTraceRefusesAnEventOutsideTheFormat(t *testing.T) {
	s := newTraceStream("22")
	s.batch(1, 100, []byte{evGoSyscallBegin + 23, 1, 1, 1}) // GoSwitch, which go 1.23 added
	g := newGoTrace(1)
	g.started = true
	_, err := g.Write(s.out)
	require.NoError(t, err)
	assert.Equal(t, Backend{
		Name:   goTraceName,
		Reason: "the execution trace could not be read: event type 45 is not in the go 1.22 trace format",
	}, g.backend())
}

func TestGoTraceSaysWhatItLeavesOutWhenItRuns(t *testing.T) {
	g := newGoTrace(1)
	g.started = true
	assert.Equal(t, Backend{Name: goTraceName, Available: true, Reason: goTraceLimits}, g.backend())
}
