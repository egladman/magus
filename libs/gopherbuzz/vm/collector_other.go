//go:build !buzz_collect_eager

package vm

// collectEager is off: an owner collects only when it has opted in and a
// collection is due.
const collectEager = false
