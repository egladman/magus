//go:build linux || darwin

package baseline

import (
	"syscall"
	"time"
)

// cpuTime returns the user and system CPU time the process has spent.
func cpuTime() time.Duration {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}
