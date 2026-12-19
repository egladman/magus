//go:build !buzz_safe

package vm

// Default (nanbox) build: Value is a plain uint64 — no heap pointer, no GC
// write barrier. The checked s[i] form is used here: the compiler can prove
// the bounds on the hot-path loads (OpGetLocal etc.) in the same way as the
// safe build, and since Value is pointerless there is no barrier to elide
// anyway.
func fetch(code []Instr, ip int) Instr { return code[ip] }
func vget(s []Value, i int) Value      { return s[i] }
