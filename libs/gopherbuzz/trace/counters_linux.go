//go:build linux && buzz_trace_perf

package trace

import (
	"encoding/binary"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// perfEvents are the hardware events read as one group. The first leads the
// group and must open; a later one a machine lacks is left out.
var perfEvents = []struct {
	name   string
	config uint64
}{
	{"instructions", unix.PERF_COUNT_HW_INSTRUCTIONS},
	{"cycles", unix.PERF_COUNT_HW_CPU_CYCLES},
	{"branch_misses", unix.PERF_COUNT_HW_BRANCH_MISSES},
}

// syscallTracepoints are where tracefs keeps the id of the event that fires
// on every system call. Reading it usually takes root.
var syscallTracepoints = []string{
	"/sys/kernel/tracing/events/raw_syscalls/sys_enter/id",
	"/sys/kernel/debug/tracing/events/raw_syscalls/sys_enter/id",
}

// perfCounters counts user-space events of one thread through perf_event_open.
// A perf event follows the thread that opened it, so the first read opens the
// events on the interpreter's thread and pins the goroutine there.
type perfCounters struct {
	names  []string
	group  []int // hardware event fds; group[0] leads
	sysFD  int   // system-call tracepoint fd, or -1
	note   string
	opened bool
	failed bool
}

func openCounters() counterSource {
	p := &perfCounters{sysFD: -1}
	if err := p.open(); err != nil {
		return noCounters{reason: "Linux perf_event counters are unavailable: " + err.Error() +
			"; /proc/sys/kernel/perf_event_paranoid above 2 refuses them, and a virtual machine may expose none"}
	}
	p.close()
	return p
}

func (p *perfCounters) open() error {
	p.names, p.group, p.sysFD, p.note = nil, nil, -1, ""
	for i, ev := range perfEvents {
		attr := unix.PerfEventAttr{
			Type:        unix.PERF_TYPE_HARDWARE,
			Size:        uint32(unsafe.Sizeof(unix.PerfEventAttr{})),
			Config:      ev.config,
			Read_format: unix.PERF_FORMAT_GROUP,
			Bits:        unix.PerfBitExcludeKernel | unix.PerfBitExcludeHv,
		}
		lead := -1
		if i > 0 {
			lead = p.group[0]
		}
		fd, err := unix.PerfEventOpen(&attr, 0, -1, lead, unix.PERF_FLAG_FD_CLOEXEC)
		if err != nil {
			if i == 0 {
				return fmt.Errorf("perf_event_open %s: %w", ev.name, err)
			}
			p.note += ev.name + " is not counted: " + err.Error() + "; "
			continue
		}
		p.names, p.group = append(p.names, ev.name), append(p.group, fd)
	}
	if err := p.openSyscalls(); err != nil {
		p.note += "system calls are not counted: " + err.Error()
	} else {
		p.names = append(p.names, "syscalls")
	}
	p.opened = true
	return nil
}

func (p *perfCounters) openSyscalls() error {
	var id uint64
	var err error
	for _, path := range syscallTracepoints {
		var data []byte
		if data, err = os.ReadFile(path); err != nil {
			continue
		}
		if id, err = strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64); err == nil {
			break
		}
	}
	if err != nil {
		return err
	}
	attr := unix.PerfEventAttr{
		Type:   unix.PERF_TYPE_TRACEPOINT,
		Size:   uint32(unsafe.Sizeof(unix.PerfEventAttr{})),
		Config: id,
	}
	fd, err := unix.PerfEventOpen(&attr, 0, -1, -1, unix.PERF_FLAG_FD_CLOEXEC)
	if err != nil {
		return fmt.Errorf("perf_event_open raw_syscalls:sys_enter: %w", err)
	}
	p.sysFD = fd
	return nil
}

func (p *perfCounters) set() CounterSet {
	reason := strings.TrimSuffix(p.note, "; ")
	return CounterSet{
		Backend:  Backend{Name: "linux-perf-event", Available: !p.failed, Reason: reason},
		Scope:    "thread",
		Overhead: []Count{},
	}
}

func (p *perfCounters) fields() []string { return p.names }

func (p *perfCounters) read(dst []uint64) bool {
	if p.failed {
		return false
	}
	if !p.opened {
		runtime.LockOSThread()
		if err := p.open(); err != nil {
			p.failed, p.note = true, err.Error()
			return false
		}
	}
	// The group read is a count of values and then one value per event.
	buf := make([]byte, 8*(1+len(p.group)))
	if n, err := unix.Read(p.group[0], buf); err != nil || n != len(buf) {
		return false
	}
	for i := range p.group {
		dst[i] = binary.NativeEndian.Uint64(buf[8*(i+1):])
	}
	if p.sysFD >= 0 {
		var one [8]byte
		if n, err := unix.Read(p.sysFD, one[:]); err != nil || n != len(one) {
			return false
		}
		dst[len(p.group)] = binary.NativeEndian.Uint64(one[:])
	}
	return true
}

func (p *perfCounters) close() {
	for _, fd := range p.group {
		_ = unix.Close(fd)
	}
	if p.sysFD >= 0 {
		_ = unix.Close(p.sysFD)
	}
	p.group, p.sysFD, p.opened = nil, -1, false
}
