//go:build !386 && !arm

package vm

// align64 is the in-struct alignment of an 8-byte scalar.
const align64 = 8
