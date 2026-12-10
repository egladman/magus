//go:build arm

package vm

// align64 is the in-struct alignment of an 8-byte scalar.
// The 32-bit arm ABI keeps it at 8 although pointers are 4 bytes.
const align64 = 8
