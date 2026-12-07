//go:build darwin && buzz_trace_rusage

package trace

import (
	"encoding/binary"
	"fmt"
	"os"
	"unsafe"

	"github.com/ebitengine/purego"
)

// macOS gives a process its own totals without privilege. Both calls below
// cover every thread, so the Go runtime's work is in the numbers.

const (
	rusageInfoV4     = 4   // proc_pid_rusage flavor
	rusageInfoV4Size = 296 // sizeof(struct rusage_info_v4)
	rusageInstrs     = 248 // offsetof(ri_instructions)
	rusageCycles     = 256 // offsetof(ri_cycles)

	taskEventsInfo      = 2 // task_info flavor
	taskEventsInfoWords = 8 // sizeof(struct task_events_info) in 32-bit words
	taskSyscallsMach    = 5 // word index of syscalls_mach
	taskSyscallsUnix    = 6 // word index of syscalls_unix
)

type rusageCounters struct {
	pid      int32
	task     uint32
	rusage   func(pid int32, flavor int32, buf unsafe.Pointer) int32
	taskInfo func(task uint32, flavor uint32, buf unsafe.Pointer, count *uint32) int32
	// The kernel's system-call counts are 32 bits wide and wrap, so each read
	// adds the step since the last one to a 64-bit total.
	last  [2]uint32
	total [2]uint64
}

func openCounters() (src counterSource) {
	defer func() {
		if r := recover(); r != nil {
			src = noCounters{reason: fmt.Sprintf("macOS task counters are unavailable: %v", r)}
		}
	}()
	lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return noCounters{reason: "macOS task counters are unavailable: " + err.Error()}
	}
	self, err := purego.Dlsym(lib, "mach_task_self_")
	if err != nil {
		return noCounters{reason: "macOS task counters are unavailable: " + err.Error()}
	}
	// self is the address of a C global, which Go's collector never moves.
	port := *(**uint32)(unsafe.Pointer(&self))
	c := &rusageCounters{pid: int32(os.Getpid()), task: *port} //nolint:gosec // G115: a pid fits pid_t
	purego.RegisterLibFunc(&c.rusage, lib, "proc_pid_rusage")
	purego.RegisterLibFunc(&c.taskInfo, lib, "task_info")
	var probe [4]uint64
	if !c.read(probe[:]) {
		return noCounters{reason: "macOS task counters are unavailable: the kernel refused proc_pid_rusage or task_info for this process"}
	}
	return c
}

func (c *rusageCounters) set() CounterSet {
	return CounterSet{
		Backend:  Backend{Name: "darwin-task-counters", Available: true, Reason: "covers every thread of the process"},
		Scope:    "process",
		Overhead: []Count{},
	}
}

func (*rusageCounters) fields() []string {
	return []string{"instructions", "cycles", "syscalls_unix", "syscalls_mach"}
}

func (c *rusageCounters) read(dst []uint64) bool {
	var info [rusageInfoV4Size]byte
	if c.rusage(c.pid, rusageInfoV4, unsafe.Pointer(&info)) != 0 {
		return false
	}
	var events [taskEventsInfoWords]uint32
	count := uint32(taskEventsInfoWords)
	if c.taskInfo(c.task, taskEventsInfo, unsafe.Pointer(&events), &count) != 0 {
		return false
	}
	for i, word := range [2]int{taskSyscallsUnix, taskSyscallsMach} {
		c.total[i] += uint64(events[word] - c.last[i])
		c.last[i] = events[word]
	}
	dst[0] = binary.NativeEndian.Uint64(info[rusageInstrs:])
	dst[1] = binary.NativeEndian.Uint64(info[rusageCycles:])
	dst[2], dst[3] = c.total[0], c.total[1]
	return true
}

func (*rusageCounters) close() {}
