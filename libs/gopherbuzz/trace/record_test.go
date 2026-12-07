package trace

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sampleReport has one range that was interpreted, one that ran natively and
// one that matched nothing, on a machine with no counter backend.
func sampleReport() Report {
	return Report{
		Header: Header{
			Type:     "header",
			Version:  RecordVersion,
			GOOS:     "linux",
			GOARCH:   "arm64",
			JIT:      JITState{Available: true, Enabled: true},
			Syscalls: Backend{Name: goTraceName, Available: true, Reason: "limits"},
			Counters: CounterSet{Backend: Backend{Name: "none", Reason: "no backend"}, Overhead: []Count{}},
		},
		Ranges: []RangeRecord{
			{
				Type: "range", File: "app.buzz", Start: 3, End: 5, Matched: true, Entries: 2,
				Ops: OpCounts{
					Total:     7,
					InRange:   []Count{{Name: "Add", Count: 4}, {Name: "Call", Count: 2}},
					InCallees: []Count{{Name: "Return", Count: 1}},
				},
				Natives:  []Count{{Name: "std.print", Count: 2}},
				JIT:      []JITChunk{},
				Syscalls: Syscalls{Total: 2, Calls: []Count{{Name: "syscall.write", Count: 2}}},
				Counters: []Count{},
			},
			{
				Type: "range", File: "app.buzz", Start: 8, End: 8, Matched: true,
				Ops:     OpCounts{InRange: []Count{}, InCallees: []Count{}},
				Natives: []Count{},
				JIT: []JITChunk{{
					Chunk: "<main>", Entries: 1, Deopts: 1, Polls: 0,
					DeoptLines: []LineCount{{Line: 8, Count: 1}},
					Counters:   []Count{},
					CodeBytes:  8, Cached: true,
					Code: []JITInstr{{PC: 4, IP: 2, Line: 8, Op: "Add", Bytes: "6300048b", Asm: "ADD\tR4, R3, R3"}},
				}},
				Syscalls: Syscalls{Calls: []Count{}},
				Counters: []Count{},
			},
			{
				Type: "range", File: "gone.buzz", Start: 1, End: 2,
				Ops:      OpCounts{InRange: []Count{}, InCallees: []Count{}},
				Natives:  []Count{},
				JIT:      []JITChunk{},
				Syscalls: Syscalls{Calls: []Count{}},
				Counters: []Count{},
			},
		},
	}
}

func TestWriteJSONLWritesTheHeaderThenEachRange(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, sampleReport().WriteJSONL(&out))
	assert.Equal(t, `{"type":"header","version":1,"goos":"linux","goarch":"arm64","jit":{"available":true,"enabled":true},"syscalls":{"backend":"go-runtime-trace","available":true,"reason":"limits"},"counters":{"backend":"none","available":false,"reason":"no backend","scope":"","overhead":[]}}
{"type":"range","file":"app.buzz","start":3,"end":5,"matched":true,"entries":2,"ops":{"total":7,"in_range":[{"name":"Add","count":4},{"name":"Call","count":2}],"in_callees":[{"name":"Return","count":1}]},"natives":[{"name":"std.print","count":2}],"jit":[],"syscalls":{"total":2,"calls":[{"name":"syscall.write","count":2}]},"counters":[]}
{"type":"range","file":"app.buzz","start":8,"end":8,"matched":true,"entries":0,"ops":{"total":0,"in_range":[],"in_callees":[]},"natives":[],"jit":[{"chunk":"<main>","entries":1,"deopts":1,"polls":0,"deopt_lines":[{"line":8,"count":1}],"counters":[],"code_bytes":8,"cached":true,"code":[{"pc":4,"ip":2,"line":8,"op":"Add","bytes":"6300048b","asm":"ADD\tR4, R3, R3"}]}],"syscalls":{"total":0,"calls":[]},"counters":[]}
{"type":"range","file":"gone.buzz","start":1,"end":2,"matched":false,"entries":0,"ops":{"total":0,"in_range":[],"in_callees":[]},"natives":[],"jit":[],"syscalls":{"total":0,"calls":[]},"counters":[]}
`, out.String())
}

func TestSummarySaysWhatEachRangeRan(t *testing.T) {
	assert.Equal(t, `trace app.buzz:3-5: entered 2 times
  opcodes   6 on these lines, 1 in functions they call
             4 Add
             2 Call
  natives   2 calls
             2 std.print
  syscalls  2 (go-runtime-trace)
             2 syscall.write
  counters  not measured: no backend
trace app.buzz:8-8: ran as native code, which dispatches no opcode
  jit       <main> ran natively 1 times, 1 deopts: 1 instructions for these lines
  syscalls  0 (go-runtime-trace)
  counters  not measured: no backend
trace gone.buzz:1-2: no code that ran holds these lines
`, sampleReport().Summary())
}

func TestSummaryCutsALongListAndCountsTheRest(t *testing.T) {
	rep := sampleReport()
	rep.Ranges = rep.Ranges[:1]
	rep.Ranges[0].Ops.InRange = nil
	for _, name := range []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J"} {
		rep.Ranges[0].Ops.InRange = append(rep.Ranges[0].Ops.InRange, Count{Name: name, Count: 1})
	}
	assert.Contains(t, rep.Summary(), "             1 H\n               and 2 more\n")
}

func TestSummaryNamesTheCounterBackendAndItsScope(t *testing.T) {
	rep := sampleReport()
	rep.Ranges = rep.Ranges[:1]
	rep.Header.Counters = CounterSet{Backend: Backend{Name: "linux-perf-event", Available: true}, Scope: "thread"}
	rep.Ranges[0].Counters = []Count{{Name: "instructions", Count: 900}, {Name: "cycles", Count: 300}}
	assert.Contains(t, rep.Summary(), "  counters  instructions 900, cycles 300 (linux-perf-event, whole thread)\n")
}

func TestSummarySaysWhySystemCallsWereNotMeasured(t *testing.T) {
	rep := sampleReport()
	rep.Ranges = rep.Ranges[:1]
	rep.Header.Syscalls = Backend{Name: goTraceName, Reason: "another trace is running"}
	assert.Contains(t, rep.Summary(), "  syscalls  not measured: another trace is running\n")
}

func TestSortedCountsPutsTheLargestFirstThenByName(t *testing.T) {
	assert.Equal(t,
		[]Count{{Name: "b", Count: 3}, {Name: "a", Count: 1}, {Name: "c", Count: 1}},
		sortedCounts(map[string]uint64{"c": 1, "a": 1, "b": 3}))
	assert.Equal(t, []Count{}, sortedCounts(nil), "an empty tally is an empty list, never null")
}
