package trace

import (
	"cmp"
	"context"
	"fmt"
	"math/bits"
	"runtime"
	"slices"
	"sync"

	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// Options says what a Recorder measures.
type Options struct {
	// Ranges are the line ranges to report on, at most MaxRanges. They may
	// overlap; each is measured on its own.
	Ranges []Range
	// NoSyscalls leaves the Go execution tracer alone. A host that runs its
	// own execution trace sets it: a process runs one at a time.
	NoSyscalls bool
	// NoCounters skips the kernel and hardware counters.
	NoCounters bool
}

// Recorder records what a Buzz program runs inside each of its ranges. It is a
// vm.Tracer; buzz.WithLineTrace installs it. Use one for one run, then call
// Finish.
//
// A range is entered when an instruction on its lines runs. It is left when
// the frame that entered it runs one off them, so its callees run inside it.
type Recorder struct {
	mu       sync.Mutex
	ranges   []rangeState
	active   uint64 // one bit per range execution is inside
	chunks   map[*vm.Chunk]*chunkTable
	order    []*vm.Chunk // chunks in the order they first ran
	last     *vm.Chunk
	lastTab  *chunkTable
	next     vm.CallInterceptor
	sys      *goTrace
	ctr      counterSource
	overhead []uint64
	// calibrated is set once overhead has been measured.
	calibrated bool
	scratch    []uint64
	native     []uint64 // counters at the current native entry
	report     *Report
}

type rangeState struct {
	Range
	matched bool
	entries uint64
	owner   *vm.VM // the VM that entered the range
	base    int    // frame depth of the shallowest frame on the range's lines
	ops     [256]uint64
	callees [256]uint64
	natives map[string]uint64
	start   []uint64 // counters when the range was entered
	sum     []uint64 // counters summed over every entry
}

// chunkTable is what the tracer knows of one chunk: which ranges hold each
// instruction, and how its native runs went.
type chunkTable struct {
	masks      []uint64 // per ip, one bit per range holding its line
	any        uint64
	entries    uint64
	deopts     uint64
	polls      uint64
	deoptLines map[int]uint64
	counters   []uint64
}

// New returns a Recorder over opts.Ranges and starts the layers that run for
// the whole trace. It fails on a malformed range or more than MaxRanges.
func New(opts Options) (*Recorder, error) {
	if len(opts.Ranges) == 0 {
		return nil, fmt.Errorf("trace: no range to trace; name one as FILE:START-END")
	}
	if len(opts.Ranges) > MaxRanges {
		return nil, fmt.Errorf("trace: %d ranges, and one trace takes at most %d", len(opts.Ranges), MaxRanges)
	}
	t := &Recorder{chunks: map[*vm.Chunk]*chunkTable{}, ctr: noCounters{reason: "counters were switched off for this trace"}}
	if !opts.NoCounters {
		t.ctr = openCounters()
	}
	width := len(t.ctr.fields())
	t.overhead, t.scratch, t.native = make([]uint64, width), make([]uint64, width), make([]uint64, width)
	for _, r := range opts.Ranges {
		if err := r.check(); err != nil {
			return nil, err
		}
		t.ranges = append(t.ranges, rangeState{
			Range:   r,
			natives: map[string]uint64{},
			start:   make([]uint64, width),
			sum:     make([]uint64, width),
		})
	}
	if opts.NoSyscalls {
		t.sys = &goTrace{reason: "system calls were switched off for this trace"}
	} else {
		t.sys = startGoTrace(len(t.ranges))
	}
	return t, nil
}

// Wrap sets the interceptor a traced native call goes on to. A nil next runs
// the native directly.
func (t *Recorder) Wrap(next vm.CallInterceptor) {
	t.mu.Lock()
	t.next = next
	t.mu.Unlock()
}

// Op implements vm.Tracer.
func (t *Recorder) Op(m *vm.VM, c *vm.Chunk, ip, depth int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tab := t.table(c)
	here := tab.masks[ip]
	if here|t.active == 0 {
		return
	}
	op := c.Code[ip].Op
	for rest := here | t.active; rest != 0; rest &= rest - 1 {
		i := bits.TrailingZeros64(rest)
		r := &t.ranges[i]
		switch {
		case here&(1<<i) != 0:
			if t.active&(1<<i) == 0 {
				t.enter(i, m, depth)
			} else if r.owner == m && depth < r.base {
				r.base = depth
			}
			r.ops[op]++
		case r.owner == m && depth <= r.base:
			t.exit(i)
		default:
			r.callees[op]++
		}
	}
}

// NativeEnter implements vm.Tracer.
func (t *Recorder) NativeEnter(_ *vm.VM, c *vm.Chunk) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.table(c).entries++
	t.calibrate()
	t.ctr.read(t.native)
}

// NativeExit implements vm.Tracer.
func (t *Recorder) NativeExit(_ *vm.VM, c *vm.Chunk, exit vm.NativeExit, ip int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tab := t.table(c)
	if t.ctr.read(t.scratch) {
		t.addDelta(tab.counters, t.native, t.scratch)
	}
	switch exit {
	case vm.NativeDone:
	case vm.NativeDeopt:
		tab.deopts++
		tab.deoptLines[c.LineAt(ip)]++
	case vm.NativePoll:
		tab.polls++
	}
}

// InterceptCall implements vm.CallInterceptor: it counts the call for every
// range execution is inside, then runs it.
func (t *Recorder) InterceptCall(ctx context.Context, name string, args []vm.Value, call vm.Callable) (vm.Value, error) {
	t.mu.Lock()
	for rest := t.active; rest != 0; rest &= rest - 1 {
		t.ranges[bits.TrailingZeros64(rest)].natives[name]++
	}
	next := t.next
	t.mu.Unlock()
	if next != nil {
		return next.InterceptCall(ctx, name, args, call)
	}
	return call(ctx, args)
}

// table returns c's table, building it the first time c runs.
func (t *Recorder) table(c *vm.Chunk) *chunkTable {
	if c == t.last {
		return t.lastTab
	}
	tab, ok := t.chunks[c]
	if !ok {
		tab = &chunkTable{
			masks:      make([]uint64, len(c.Code)),
			deoptLines: map[int]uint64{},
			counters:   make([]uint64, len(t.overhead)),
		}
		for ip := range c.Code {
			line := c.LineAt(ip)
			for i := range t.ranges {
				if t.ranges[i].holds(c.SourceFile, line) {
					tab.masks[ip] |= 1 << i
					t.ranges[i].matched = true
				}
			}
			tab.any |= tab.masks[ip]
		}
		t.chunks[c] = tab
		t.order = append(t.order, c)
	}
	t.last, t.lastTab = c, tab
	return tab
}

func (t *Recorder) enter(i int, m *vm.VM, depth int) {
	r := &t.ranges[i]
	r.entries++
	r.owner, r.base = m, depth
	t.active |= 1 << i
	t.sys.mark(i, true)
	t.calibrate()
	t.ctr.read(r.start)
}

func (t *Recorder) exit(i int) {
	r := &t.ranges[i]
	if t.ctr.read(t.scratch) {
		t.addDelta(r.sum, r.start, t.scratch)
	}
	t.sys.mark(i, false)
	t.active &^= 1 << i
	r.owner = nil
}

// calibrationReads is how many back-to-back reads calibrate takes. The first
// runs cold, so the least interval of several is the one kept.
const calibrationReads = 4

// calibrate measures, once, what reading the counters itself adds to them.
// Every interval has that much taken off, so an empty range reads near zero.
func (t *Recorder) calibrate() {
	if t.calibrated || len(t.overhead) == 0 {
		return
	}
	t.calibrated = true
	prev, cur := make([]uint64, len(t.overhead)), make([]uint64, len(t.overhead))
	if !t.ctr.read(prev) {
		return
	}
	for n := 1; n < calibrationReads; n++ {
		if !t.ctr.read(cur) {
			return
		}
		for i := range cur {
			if d := cur[i] - prev[i]; n == 1 || d < t.overhead[i] {
				t.overhead[i] = d
			}
		}
		prev, cur = cur, prev
	}
}

func (t *Recorder) addDelta(sum, from, to []uint64) {
	for i := range sum {
		if d := to[i] - from[i]; d > t.overhead[i] {
			sum[i] += d - t.overhead[i]
		}
	}
}

// Finish ends the trace and returns its report. Ranges still entered are
// closed first. Later calls return the same report.
func (t *Recorder) Finish() Report {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.report != nil {
		return *t.report
	}
	for rest := t.active; rest != 0; rest &= rest - 1 {
		t.exit(bits.TrailingZeros64(rest))
	}
	calls := t.sys.finish()
	set := t.ctr.set()
	set.Overhead = t.named(t.overhead)
	t.ctr.close()
	rep := Report{
		Header: Header{
			Type:     "header",
			Version:  RecordVersion,
			GOOS:     runtime.GOOS,
			GOARCH:   runtime.GOARCH,
			JIT:      JITState{Available: vm.JITAvailable(), Enabled: vm.JITEnabled()},
			Syscalls: t.sys.backend(),
			Counters: set,
		},
		Ranges: make([]RangeRecord, len(t.ranges)),
	}
	for i := range t.ranges {
		var tally map[string]uint64
		if i < len(calls) {
			tally = calls[i]
		}
		rep.Ranges[i] = t.record(i, tally)
	}
	t.report = &rep
	return rep
}

func (t *Recorder) record(i int, calls map[string]uint64) RangeRecord {
	r := &t.ranges[i]
	rec := RangeRecord{
		Type:     "range",
		File:     r.File,
		Start:    r.Start,
		End:      r.End,
		Matched:  r.matched,
		Entries:  r.entries,
		Natives:  sortedCounts(r.natives),
		JIT:      []JITChunk{},
		Syscalls: Syscalls{Calls: sortedCounts(calls)},
		Counters: t.named(r.sum),
	}
	rec.Ops.InRange, rec.Ops.InCallees = opCounts(&r.ops), opCounts(&r.callees)
	rec.Ops.Total = total(rec.Ops.InRange) + total(rec.Ops.InCallees)
	rec.Syscalls.Total = total(rec.Syscalls.Calls)
	for _, c := range t.order {
		if tab := t.chunks[c]; tab.entries > 0 && tab.any&(1<<i) != 0 {
			rec.JIT = append(rec.JIT, t.jitChunk(c, tab, i))
		}
	}
	return rec
}

func (t *Recorder) jitChunk(c *vm.Chunk, tab *chunkTable, i int) JITChunk {
	name := c.Name
	if name == "" {
		name = "(top level)"
	}
	out := JITChunk{
		Chunk:      name,
		Entries:    tab.entries,
		Deopts:     tab.deopts,
		Polls:      tab.polls,
		DeoptLines: []LineCount{},
		Counters:   t.named(tab.counters),
		Code:       []JITInstr{},
	}
	for line, n := range tab.deoptLines {
		out.DeoptLines = append(out.DeoptLines, LineCount{Line: line, Count: n})
	}
	sortLines(out.DeoptLines)
	code, ok := vm.JITListing(c)
	if !ok {
		return out
	}
	out.CodeBytes, out.Cached = code.Size, code.Cached
	for _, in := range code.Instrs {
		if in.IP < 0 || tab.masks[in.IP]&(1<<i) == 0 {
			continue
		}
		out.Code = append(out.Code, JITInstr{
			PC:    in.PC,
			IP:    in.IP,
			Line:  c.LineAt(in.IP),
			Op:    c.Code[in.IP].Op.Name(),
			Bytes: hexBytes(in.Bytes),
			Asm:   in.Asm,
		})
	}
	return out
}

// named pairs counter values with the backend's field names, in its order.
func (t *Recorder) named(values []uint64) []Count {
	fields := t.ctr.fields()
	out := make([]Count, len(fields))
	for i, name := range fields {
		out[i] = Count{Name: name, Count: values[i]}
	}
	return out
}

func sortLines(lines []LineCount) {
	slices.SortFunc(lines, func(a, b LineCount) int { return cmp.Compare(a.Line, b.Line) })
}

func opCounts(ops *[256]uint64) []Count {
	tally := map[string]uint64{}
	for op, n := range ops {
		if n > 0 {
			tally[vm.OpCode(op).Name()] = n
		}
	}
	return sortedCounts(tally)
}
