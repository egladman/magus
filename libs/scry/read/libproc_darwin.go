//go:build !noffi

package read

import (
	"fmt"
	"os"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"

	"github.com/egladman/magus/libs/scry/record"
)

func symbol(name string) func() (uintptr, error) {
	return sync.OnceValues(func() (uintptr, error) {
		return purego.Dlsym(purego.RTLD_DEFAULT, name)
	})
}

var (
	pidUsage = symbol("proc_pid_rusage")
	pidInfo  = symbol("proc_pidinfo")
	stats    = symbol("host_statistics64")
	hostPort = sync.OnceValues(func() (uintptr, error) {
		fn, err := purego.Dlsym(purego.RTLD_DEFAULT, "mach_host_self")
		if err != nil {
			return 0, err
		}
		port, _, _ := purego.SyscallN(fn)
		return port, nil
	})
)

func readUsage(id record.ID, data *usage) error {
	fn, err := pidUsage()
	if err != nil {
		return err
	}
	status, _, errno := purego.SyscallN(fn, uintptr(id.PID), 0, uintptr(unsafe.Pointer(data)))
	if int32(status) != 0 {
		return fmt.Errorf("rusage returned %d (errno %d)", int32(status), errno)
	}
	return nil
}

func readTask(id record.ID, data *task) error {
	fn, err := pidInfo()
	if err != nil {
		return err
	}
	n, _, _ := purego.SyscallN(fn, uintptr(id.PID), 4, 0, uintptr(unsafe.Pointer(data)), unsafe.Sizeof(*data))
	if n != unsafe.Sizeof(*data) {
		return fmt.Errorf("task info returned %d bytes", n)
	}
	return nil
}

func availableBytes() (uint64, error) {
	host, err := hostPort()
	if err != nil {
		return 0, err
	}
	fn, err := stats()
	if err != nil {
		return 0, err
	}
	var vm [62]uint32
	count := uint32(len(vm))
	status, _, _ := purego.SyscallN(fn, host, 4, uintptr(unsafe.Pointer(&vm)), uintptr(unsafe.Pointer(&count)))
	if status != 0 || count < uint32(len(vm)) {
		return 0, fmt.Errorf("status %d, received %d words", status, count)
	}
	// Free already includes speculative pages. Inactive pages are reclaimable.
	return (uint64(vm[0]) + uint64(vm[2])) * uint64(os.Getpagesize()), nil
}
