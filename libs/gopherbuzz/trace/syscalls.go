package trace

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"
	rtrace "runtime/trace"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// The Go execution tracer needs no privilege and runs wherever Go does. It
// sees a call the runtime is told of: package syscall, x/sys, or FFI.

const goTraceName = "go-runtime-trace"

// goTraceLimits is what an available go-runtime-trace backend leaves out.
const goTraceLimits = "counts calls the Go runtime is told of, made on the interpreter's goroutine; " +
	"the runtime's own calls and calls from other goroutines are not counted"

// markKey is the trace.Log key of a range entry or exit. The value is a plus
// or minus sign, then the range's index.
const markKey = "buzz.trace.range"

// Event types of the Go 1.22 to 1.26 trace wire format this reader acts on.
const (
	evEventBatch        = 1
	evStacks            = 2
	evStack             = 3
	evStrings           = 4
	evString            = 5
	evCPUSamples        = 6
	evFrequency         = 8
	evGoSyscallBegin    = 22
	evUserLog           = 44
	evExperimentalBatch = 49
	evSync              = 50
	evEndOfGeneration   = 52
)

// goTraceArgs is the argument count of each timed event, by type. Zero marks
// a type that never appears among timed events.
var goTraceArgs = [...]uint8{
	9: 3, 10: 3, 11: 1, 12: 4, 13: 3, 14: 4, 15: 2, 16: 3, 17: 1, 18: 1,
	19: 3, 20: 3, 21: 4, 22: 3, 23: 1, 24: 1, 25: 4, 26: 3, 27: 1, 28: 2,
	29: 3, 30: 2, 31: 2, 32: 2, 33: 3, 34: 2, 35: 2, 36: 1, 37: 2, 38: 2,
	39: 2, 40: 5, 41: 3, 42: 4, 43: 4, 44: 5, 45: 3, 46: 3, 47: 4, 48: 5,
	51: 4,
}

// goTraceLastEvent is the highest event type each format version writes.
var goTraceLastEvent = map[int]uint8{22: 44, 23: 49, 25: 51, 26: 52}

const goTraceHeaderLen = 16

var errGoTraceShort = errors.New("truncated")

// Frames whose function marks a system call as the interpreter's own work, or
// as the tracer measuring itself.
const (
	vmFrame     = "github.com/egladman/magus/libs/gopherbuzz/vm.(*VM)."
	tracerFrame = "github.com/egladman/magus/libs/gopherbuzz/trace.(*Recorder)."
	// A native runs under InterceptCall, so that one Recorder method is no sign
	// of the tracer's own measuring.
	tracerCallFrame = tracerFrame + "InterceptCall"
)

// wrapperFrames are the functions between a system call and the code that
// asked for it. The first frame outside them names the call.
var wrapperFrames = []string{
	"runtime.", "internal/runtime/", "syscall.syscall", "syscall.Syscall", "syscall.rawSyscall",
	"syscall.RawSyscall", "syscall.rawsyscall", "syscall.(*Proc).", "syscall.(*LazyProc).",
	"golang.org/x/sys/unix.syscall", "golang.org/x/sys/unix.Syscall", "golang.org/x/sys/unix.RawSyscall",
	"golang.org/x/sys/windows.(*Proc).", "golang.org/x/sys/windows.(*LazyProc).", "internal/syscall/unix.syscall",
}

type goTraceEvent struct {
	ts      uint64
	syscall bool
	a, b    uint64 // syscall: stack id. mark: key and value string ids.
}

// goTrace is the io.Writer the Go execution tracer writes to. It reads the
// stream a generation at a time and keeps only per-range tallies.
type goTrace struct {
	started bool
	reason  string
	marks   [][2]string

	mu      sync.Mutex
	buf     []byte
	version int
	err     error
	gen     uint64
	strings map[uint64]string
	stacks  map[uint64][]uint64 // function-name string ids, innermost first
	events  []goTraceEvent
	active  uint64
	counts  []map[string]uint64
}

// startGoTrace starts the execution tracer for n ranges. A process runs one
// execution trace at a time; when another holds it the backend is unavailable.
func startGoTrace(n int) *goTrace {
	g := newGoTrace(n)
	if rtrace.IsEnabled() {
		g.reason = "the Go execution tracer is already running in this process, and it runs one trace at a time"
		return g
	}
	if err := rtrace.Start(g); err != nil {
		g.reason = "the Go execution tracer did not start: " + err.Error()
		return g
	}
	g.started = true
	return g
}

func newGoTrace(n int) *goTrace {
	g := &goTrace{
		marks:   make([][2]string, n),
		counts:  make([]map[string]uint64, n),
		strings: map[uint64]string{},
		stacks:  map[uint64][]uint64{},
	}
	for i := range n {
		g.marks[i] = [2]string{"-" + strconv.Itoa(i), "+" + strconv.Itoa(i)}
		g.counts[i] = map[string]uint64{}
	}
	return g
}

func (g *goTrace) backend() Backend {
	if !g.started {
		return Backend{Name: goTraceName, Reason: g.reason}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil {
		return Backend{Name: goTraceName, Reason: "the execution trace could not be read: " + g.err.Error()}
	}
	return Backend{Name: goTraceName, Available: true, Reason: goTraceLimits}
}

func (g *goTrace) mark(r int, enter bool) {
	if !g.started {
		return
	}
	side := 0
	if enter {
		side = 1
	}
	rtrace.Log(context.Background(), markKey, g.marks[r][side])
}

// finish stops the tracer, which flushes the stream, and returns the tallies.
func (g *goTrace) finish() []map[string]uint64 {
	if g.started {
		rtrace.Stop()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.endGeneration()
	return g.counts
}

func (g *goTrace) Write(p []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil {
		return len(p), nil
	}
	g.buf = append(g.buf, p...)
	used := 0
	for {
		n, err := g.next(g.buf[used:])
		if errors.Is(err, errGoTraceShort) {
			break
		}
		if err != nil {
			g.err, g.buf = err, nil
			return len(p), nil
		}
		used += n
	}
	g.buf = append(g.buf[:0], g.buf[used:]...)
	return len(p), nil
}

// next reads the header or one batch from b and reports the bytes it used.
func (g *goTrace) next(b []byte) (int, error) {
	if g.version == 0 {
		return g.header(b)
	}
	if len(b) == 0 {
		return 0, errGoTraceShort
	}
	at := 1
	switch b[0] {
	case evEndOfGeneration:
		g.endGeneration()
		return 1, nil
	case evEventBatch:
	case evExperimentalBatch:
		at = 2
	default:
		return 0, fmt.Errorf("byte %d where a batch starts", b[0])
	}
	var head [4]uint64 // generation, thread, base time, size
	for i := range head {
		v, n := uvarint(b, at)
		if n == 0 {
			return 0, errGoTraceShort
		}
		head[i], at = v, at+n
	}
	end := at + int(head[3])
	if end > len(b) {
		return 0, errGoTraceShort
	}
	if head[0] != g.gen {
		g.endGeneration()
		g.gen = head[0]
	}
	if b[0] == evExperimentalBatch {
		return end, nil
	}
	return end, g.batch(head[2], b[at:end])
}

func (g *goTrace) header(b []byte) (int, error) {
	if len(b) < goTraceHeaderLen {
		return 0, errGoTraceShort
	}
	var version int
	if _, err := fmt.Sscanf(string(b[:goTraceHeaderLen]), "go 1.%d trace\x00\x00\x00", &version); err != nil {
		return 0, errors.New("the stream does not start with a Go trace header")
	}
	if _, known := goTraceLastEvent[version]; !known {
		return 0, fmt.Errorf("this reader knows the go 1.22 to 1.26 trace formats, and the runtime wrote go 1.%d", version)
	}
	g.version = version
	return goTraceHeaderLen, nil
}

// batch reads one batch body: a table section or a run of timed events.
func (g *goTrace) batch(base uint64, d []byte) error {
	if len(d) == 0 {
		return nil
	}
	switch d[0] {
	case evStrings:
		return g.stringTable(d[1:])
	case evStacks:
		return g.stackTable(d[1:])
	case evCPUSamples, evFrequency, evSync:
		return nil
	}
	ts, at := base, 0
	for at < len(d) {
		typ := d[at]
		at++
		if typ > goTraceLastEvent[g.version] || int(typ) >= len(goTraceArgs) || goTraceArgs[typ] == 0 {
			return fmt.Errorf("event type %d is not in the go 1.%d trace format", typ, g.version)
		}
		var args [5]uint64
		for i := range int(goTraceArgs[typ]) {
			v, n := uvarint(d, at)
			if n == 0 {
				return fmt.Errorf("event type %d ends inside its batch", typ)
			}
			args[i], at = v, at+n
		}
		ts += args[0]
		switch typ {
		case evGoSyscallBegin:
			g.events = append(g.events, goTraceEvent{ts: ts, syscall: true, a: args[2]})
		case evUserLog:
			g.events = append(g.events, goTraceEvent{ts: ts, a: args[2], b: args[3]})
		}
	}
	return nil
}

func (g *goTrace) stringTable(d []byte) error {
	at := 0
	for at < len(d) {
		if d[at] != evString {
			return fmt.Errorf("byte %d in a string table", d[at])
		}
		id, n := uvarint(d, at+1)
		size, m := uvarint(d, at+1+n)
		start := at + 1 + n + m
		if n == 0 || m == 0 || start+int(size) > len(d) {
			return errors.New("a string table entry ends inside its batch")
		}
		g.strings[id] = string(d[start : start+int(size)])
		at = start + int(size)
	}
	return nil
}

func (g *goTrace) stackTable(d []byte) error {
	at := 0
	read := func() (uint64, bool) {
		v, n := uvarint(d, at)
		at += n
		return v, n != 0
	}
	for at < len(d) {
		if d[at] != evStack {
			return fmt.Errorf("byte %d in a stack table", d[at])
		}
		at++
		id, ok := read()
		frames, ok2 := read()
		if !ok || !ok2 {
			return errors.New("a stack table entry ends inside its batch")
		}
		funcs := make([]uint64, 0, frames)
		for range frames {
			var frame [4]uint64 // pc, function, file, line
			for i := range frame {
				v, ok := read()
				if !ok {
					return errors.New("a stack frame ends inside its batch")
				}
				frame[i] = v
			}
			funcs = append(funcs, frame[1])
		}
		g.stacks[id] = funcs
	}
	return nil
}

// endGeneration replays the generation's events in time order: marks move
// ranges in and out, and each system call counts for every range it is in.
// String and stack ids mean nothing in the next generation, so both reset.
func (g *goTrace) endGeneration() {
	slices.SortStableFunc(g.events, func(a, b goTraceEvent) int { return cmp.Compare(a.ts, b.ts) })
	for _, ev := range g.events {
		if !ev.syscall {
			g.applyMark(ev)
			continue
		}
		if g.active == 0 {
			continue
		}
		name, ok := g.syscallName(g.stacks[ev.a])
		if !ok {
			continue
		}
		for rest := g.active; rest != 0; rest &= rest - 1 {
			g.counts[bits.TrailingZeros64(rest)][name]++
		}
	}
	g.events = g.events[:0]
	clear(g.strings)
	clear(g.stacks)
}

func (g *goTrace) applyMark(ev goTraceEvent) {
	value := g.strings[ev.b]
	if g.strings[ev.a] != markKey || len(value) < 2 {
		return
	}
	r, err := strconv.Atoi(value[1:])
	if err != nil || r < 0 || r >= len(g.counts) {
		return
	}
	if value[0] == '+' {
		g.active |= 1 << r
	} else {
		g.active &^= 1 << r
	}
}

// syscallName names the call by the first frame above the system-call
// wrappers. ok is false for a call made off the interpreter's goroutine, or
// by the tracer while it measures.
func (g *goTrace) syscallName(funcs []uint64) (name string, ok bool) {
	inVM := false
	for _, id := range funcs {
		fn := g.strings[id]
		if strings.HasPrefix(fn, tracerFrame) && fn != tracerCallFrame {
			return "", false
		}
		if strings.HasPrefix(fn, vmFrame) {
			inVM = true
		}
		if name == "" && !isWrapperFrame(fn) {
			name = fn
		}
	}
	return name, inVM && name != ""
}

func isWrapperFrame(fn string) bool {
	for _, prefix := range wrapperFrames {
		if strings.HasPrefix(fn, prefix) {
			return true
		}
	}
	return false
}

// uvarint reads a varint at b[at:] and reports its length, or 0 when b ends
// inside it.
func uvarint(b []byte, at int) (uint64, int) {
	if at > len(b) {
		return 0, 0
	}
	v, n := binary.Uvarint(b[at:])
	if n <= 0 {
		return 0, 0
	}
	return v, n
}
