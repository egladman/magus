package trace

import "runtime"

// counterSource reads kernel and hardware counters: instructions retired,
// cycles, and whatever else its platform counts for free.
type counterSource interface {
	set() CounterSet
	fields() []string
	// read fills dst, one value per field, with running totals. It reports
	// false when the counters could not be read, and dst is then unchanged.
	read(dst []uint64) bool
	close()
}

// noCounters is the source of a build or machine with no counter backend.
type noCounters struct{ reason string }

func (n noCounters) set() CounterSet {
	return CounterSet{Backend: Backend{Name: "none", Reason: n.reason}, Scope: "", Overhead: []Count{}}
}
func (noCounters) fields() []string   { return nil }
func (noCounters) read([]uint64) bool { return false }
func (noCounters) close()             {}

// untaggedReason says which build tag, if any, gives this platform counters.
func untaggedReason() string {
	switch runtime.GOOS {
	case "linux":
		return "this build has no counter backend; build with -tags buzz_trace_perf to read Linux perf_event counters"
	case "darwin":
		return "this build has no counter backend; build with -tags buzz_trace_rusage to read macOS task counters"
	}
	return "gopherbuzz has no counter backend for " + runtime.GOOS
}
