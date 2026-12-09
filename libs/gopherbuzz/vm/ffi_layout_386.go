//go:build 386

package vm

// align64 is the in-struct alignment of an 8-byte scalar.
// The i386 ABI packs long long and double on 4 inside an aggregate.
const align64 = 4
