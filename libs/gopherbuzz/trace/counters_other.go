//go:build !((linux && buzz_trace_perf) || (darwin && buzz_trace_rusage))

package trace

func openCounters() counterSource { return noCounters{reason: untaggedReason()} }
