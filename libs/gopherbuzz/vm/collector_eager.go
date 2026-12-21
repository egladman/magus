//go:build buzz_collect_eager

package vm

// collectEager bypasses the allocation threshold at every VM tick and call return.
const collectEager = true
