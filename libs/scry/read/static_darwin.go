//go:build noffi

package read

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/egladman/magus/libs/scry/record"
)

func readUsage(id record.ID, data *usage) error {
	// PROC_INFO_CALL_PIDRUSAGE, RUSAGE_INFO_V0.
	_, _, errno := unix.Syscall6(unix.SYS_PROC_INFO, 9, uintptr(id.PID), 0, 0, uintptr(unsafe.Pointer(data)), 0)
	if errno != 0 {
		return errno
	}
	return nil
}

func readTask(id record.ID, data *task) error {
	// PROC_INFO_CALL_PIDINFO, PROC_PIDTASKINFO.
	n, _, errno := unix.Syscall6(unix.SYS_PROC_INFO, 2, uintptr(id.PID), 4, 0, uintptr(unsafe.Pointer(data)), unsafe.Sizeof(*data))
	if errno != 0 {
		return errno
	}
	if n != unsafe.Sizeof(*data) {
		return fmt.Errorf("task info returned %d bytes", n)
	}
	return nil
}

func availableBytes() (uint64, error) {
	return 0, fmt.Errorf("noffi build cannot call Mach host statistics")
}
