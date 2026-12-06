//go:build buzz_collect_eager

package vm

// collectEager makes every owner collect at every instruction and at every
// return to the host. A value the mark misses is then freed at once, so a test
// that reads it fails where an ordinary run would pass by luck.
const collectEager = true
