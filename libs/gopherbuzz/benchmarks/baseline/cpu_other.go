//go:build !linux && !darwin

package baseline

import "time"

// cpuTime is 0 where the process cannot read its own CPU time.
func cpuTime() time.Duration { return 0 }
