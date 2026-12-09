package trace_test //nolint:testpairing // package buzz imports trace, and these tests run a session

import (
	"context"
	"os"
	"runtime"
	"testing"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/trace"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tracedProgram runs lines 8 to 10 three times. Line 8 calls twice, whose
// body is outside those lines, and line 9 calls a native that makes one
// system call.
const tracedProgram = `fun twice(n: int) > int {
    return n + n;
}

var sum = 0;
var i = 0;
while (i < 3) {
    sum = sum + twice(i);
    probe(sum);
    i = i + 1;
}
`

// loopProgram is a top-level loop with no call in it, which is the shape the
// JIT compiles once its variables are promoted to slots.
const loopProgram = `var sum = 0;
var i = 0;
while (i < 1000) {
    sum = sum + i;
    i = i + 1;
}
`

// countingInterceptor is the interceptor a host had before the trace.
type countingInterceptor struct{ names []string }

func (c *countingInterceptor) InterceptCall(ctx context.Context, name string, args []vm.Value, call vm.Callable) (vm.Value, error) {
	c.names = append(c.names, name)
	return call(ctx, args)
}

type tracedRun struct {
	opts    trace.Options
	promote bool
	program string
	before  []buzz.Option
}

func (r tracedRun) run(t *testing.T) trace.Report {
	t.Helper()
	tracer, err := trace.New(r.opts)
	require.NoError(t, err)
	sess := buzz.NewSession(t.Context(), append(append([]buzz.Option{buzz.WithEmbedded()}, r.before...), buzz.WithLineTrace(tracer))...)
	t.Cleanup(func() { _ = sess.Close() })
	sess.SetSourceFile("prog.buzz")
	sess.SetPromoteTopLevel(r.promote)
	sess.SetGlobal("probe", vm.DirectValue("probe", func(context.Context, []vm.Value) (vm.Value, error) {
		_, err := os.Stat(".")
		return vm.Null, err
	}))
	require.NoError(t, sess.Exec(t.Context(), r.program))
	return tracer.Finish()
}

func emptyRange(r trace.Range) trace.RangeRecord {
	return trace.RangeRecord{
		Type: "range", File: r.File, Start: r.Start, End: r.End,
		Ops:      trace.OpCounts{InRange: []trace.Count{}, InCallees: []trace.Count{}},
		Natives:  []trace.Count{},
		JIT:      []trace.JITChunk{},
		Syscalls: trace.Syscalls{Calls: []trace.Count{}},
		Counters: []trace.Count{},
	}
}

func TestTracerRecordsWhatRanInsideARange(t *testing.T) {
	loop := trace.Range{File: "prog.buzz", Start: 8, End: 10}
	report := tracedRun{
		opts:    trace.Options{Ranges: []trace.Range{loop}, NoCounters: true},
		program: tracedProgram,
	}.run(t)

	require.Len(t, report.Ranges, 1)
	got := report.Ranges[0]

	// The system-call layer is the one part that differs by platform: the call
	// behind os.Stat has another name on each, and Windows makes several.
	syscalls := report.Header.Syscalls
	require.True(t, syscalls.Available, syscalls.Reason)
	assert.Equal(t, "go-runtime-trace", syscalls.Name)
	assert.GreaterOrEqual(t, got.Syscalls.Total, uint64(3), "one os.Stat per probe call")
	var listed uint64
	for _, c := range got.Syscalls.Calls {
		assert.NotEmpty(t, c.Name)
		listed += c.Count
	}
	assert.Equal(t, got.Syscalls.Total, listed)
	if runtime.GOOS == "darwin" {
		assert.Equal(t, []trace.Count{{Name: "syscall.Stat", Count: 3}}, got.Syscalls.Calls)
	}
	got.Syscalls = trace.Syscalls{Calls: []trace.Count{}}

	want := emptyRange(loop)
	want.Matched = true
	// Three passes of the loop, and the chunk's closing return, which carries
	// the line of the last statement.
	want.Entries = 4
	want.Ops = trace.OpCounts{
		Total: 52,
		InRange: []trace.Count{
			{Name: "LoadName", Count: 18},
			{Name: "Add", Count: 6},
			{Name: "Call", Count: 6},
			{Name: "StoreName", Count: 6},
			{Name: "Jump", Count: 3},
			{Name: "LoadConst", Count: 3},
			{Name: "Pop", Count: 3},
			{Name: "ReturnNull", Count: 1},
		},
		InCallees: []trace.Count{{Name: "BinLL", Count: 3}, {Name: "Return", Count: 3}},
	}
	want.Natives = []trace.Count{{Name: "probe", Count: 3}}
	assert.Equal(t, want, got)

	assert.Equal(t, trace.Header{
		Type:     "header",
		Version:  trace.RecordVersion,
		GOOS:     runtime.GOOS,
		GOARCH:   runtime.GOARCH,
		JIT:      trace.JITState{Available: vm.JITAvailable(), Enabled: vm.JITEnabled()},
		Syscalls: syscalls,
		Counters: trace.CounterSet{
			Backend:  trace.Backend{Name: "none", Reason: "counters were switched off for this trace"},
			Overhead: []trace.Count{},
		},
	}, report.Header)
}

func TestTracerMeasuresOverlappingRangesApart(t *testing.T) {
	call, whole := trace.Range{File: "prog.buzz", Start: 9, End: 9}, trace.Range{File: "prog.buzz", Start: 1, End: 11}
	report := tracedRun{
		opts:    trace.Options{Ranges: []trace.Range{call, whole}, NoCounters: true, NoSyscalls: true},
		program: tracedProgram,
	}.run(t)

	require.Len(t, report.Ranges, 2)
	assert.Equal(t, uint64(3), report.Ranges[0].Entries, "line 9 is entered once a pass")
	assert.Equal(t, []trace.Count{{Name: "probe", Count: 3}}, report.Ranges[0].Natives)
	assert.Equal(t, uint64(1), report.Ranges[1].Entries, "the whole file is entered once and never left")
	assert.Empty(t, report.Ranges[1].Ops.InCallees, "twice is on the range's own lines, so it is no callee")
	assert.Equal(t, trace.Backend{Name: "go-runtime-trace", Reason: "system calls were switched off for this trace"},
		report.Header.Syscalls)
}

func TestTracerSaysWhenNoCodeHoldsTheRange(t *testing.T) {
	elsewhere := trace.Range{File: "other.buzz", Start: 8, End: 10}
	report := tracedRun{
		opts:    trace.Options{Ranges: []trace.Range{elsewhere}, NoCounters: true, NoSyscalls: true},
		program: tracedProgram,
	}.run(t)
	assert.Equal(t, []trace.RangeRecord{emptyRange(elsewhere)}, report.Ranges, "matched is false and every tally is empty")
}

func TestTracerPassesCallsOnToTheInterceptorAlreadyThere(t *testing.T) {
	host := &countingInterceptor{}
	report := tracedRun{
		opts:    trace.Options{Ranges: []trace.Range{{File: "prog.buzz", Start: 9, End: 9}}, NoCounters: true, NoSyscalls: true},
		program: tracedProgram,
		before:  []buzz.Option{buzz.WithCallInterceptor(host)},
	}.run(t)
	assert.Equal(t, []string{"probe", "probe", "probe"}, host.names)
	assert.Equal(t, []trace.Count{{Name: "probe", Count: 3}}, report.Ranges[0].Natives)
}

func TestTracerListsTheMachineCodeOfANativeRun(t *testing.T) {
	body := trace.Range{File: "prog.buzz", Start: 4, End: 4}
	report := tracedRun{
		opts:    trace.Options{Ranges: []trace.Range{body}, NoCounters: true, NoSyscalls: true},
		promote: true,
		program: loopProgram,
	}.run(t)
	got := report.Ranges[0]
	require.True(t, got.Matched)

	if !vm.JITAvailable() || !vm.JITEnabled() {
		// A build with no backend interprets the loop, and says so by listing
		// opcodes and no machine code.
		assert.Equal(t, uint64(1000), got.Entries)
		assert.Empty(t, got.JIT)
		assert.Positive(t, got.Ops.Total)
		return
	}
	assert.Zero(t, got.Entries, "the interpreter never ran these lines")
	assert.Zero(t, got.Ops.Total, "native code dispatches no opcode")
	require.Len(t, got.JIT, 1)
	chunk := got.JIT[0]
	assert.Positive(t, chunk.Entries)
	assert.Zero(t, chunk.Deopts, "an all-int loop never hands back to the interpreter")
	assert.True(t, chunk.Cached, "the listing is the code that ran")
	require.NotEmpty(t, chunk.Code)
	listed := 0
	for _, in := range chunk.Code {
		assert.Equal(t, 4, in.Line, "only the range's line is listed")
		assert.NotEmpty(t, in.Op)
		assert.NotEmpty(t, in.Asm)
		assert.NotEmpty(t, in.Bytes)
		listed += len(in.Bytes) / 2
	}
	assert.Less(t, listed, chunk.CodeBytes, "one line is part of the chunk's code")
}

func TestTracerFinishReturnsTheSameReportEachTime(t *testing.T) {
	tracer, err := trace.New(trace.Options{Ranges: []trace.Range{{Start: 1, End: 1}}, NoCounters: true, NoSyscalls: true})
	require.NoError(t, err)
	assert.Equal(t, tracer.Finish(), tracer.Finish())
}

func TestNewRefusesATraceWithNoRange(t *testing.T) {
	_, err := trace.New(trace.Options{})
	assert.EqualError(t, err, "trace: no range to trace; name one as FILE:START-END")
}

func TestNewRefusesMoreRangesThanItTakes(t *testing.T) {
	ranges := make([]trace.Range, trace.MaxRanges+1)
	for i := range ranges {
		ranges[i] = trace.Range{Start: i + 1, End: i + 1}
	}
	_, err := trace.New(trace.Options{Ranges: ranges, NoCounters: true, NoSyscalls: true})
	assert.EqualError(t, err, "trace: 65 ranges, and one trace takes at most 64")
}

func TestNewRefusesAMalformedRange(t *testing.T) {
	_, err := trace.New(trace.Options{Ranges: []trace.Range{{Start: 5, End: 2}}, NoCounters: true, NoSyscalls: true})
	assert.EqualError(t, err, "trace range 5-2: lines run from 1 and the end is not before the start")
}
