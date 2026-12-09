package vm

// FFI memory and C-ABI type metadata — the portable half of the ffi std module.
//
// zdef() (ffi.go) lets Buzz *call* C; this file lets Buzz *exchange memory* with
// C without cgo or an embedded Zig compiler. It backs ffi.alloc/free/read*/write*
// and ffi.sizeOf/alignOf/sizeOfStruct/alignOfStruct.
//
// How it stays safe
// ─────────────────
// A C function that fills an out-parameter (e.g. `void stat(const char*, Stat*)`)
// needs a real, stable machine address to write through. We get one without
// leaving Go's GC behind: ffi.alloc pins a Go []byte with runtime.Pinner so its
// backing array cannot move, and hands C the address of byte 0. Because the
// pinned slice and the C side are the *same* bytes, anything C writes is visible
// when Buzz reads the slice back — no copy, no unsafe deref of a foreign address.
//
// read*/write* therefore operate only on memory this package allocated (looked up
// in a registry), using binary.NativeEndian on the retained slice. Dereferencing
// an arbitrary address that C handed back (a returned struct pointer it owns) is
// deliberately *not* supported: that is the line between "C ABI we can make safe"
// and "segfault the host". By-reference structs — the script allocs, C fills,
// the script reads — stay on the safe side of that line and match how upstream
// Buzz passes structs ("always by reference right now").
//
// This file is pure Go and compiles on every target (including wasm); it does not
// depend on purego. Only the symbol-binding half of FFI (ffi_purego.go) is gated.

import (
	"encoding/binary"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"unsafe"
)

// ptrSize is the width of a machine pointer (and of long/size_t on the LP64 unix
// targets purego covers) in bytes.
const ptrSize = int(unsafe.Sizeof(uintptr(0)))

// CTypeLayout returns the size and alignment, in bytes, of a C type named by the
// zdef() subset (the same spellings parseCType accepts) on the current platform.
// ok is false for an unrecognized name. A trailing '*' denotes a pointer of
// machine-pointer width. long/size_t follow the LP64 convention (pointer width);
// on LLP64 (Windows) long is narrower — noted in the ffi reference.
func CTypeLayout(name string) (size, align int, ok bool) {
	name = strings.TrimSpace(name)
	name = strings.TrimPrefix(name, "const ")
	name = strings.TrimSpace(name)
	if strings.HasSuffix(name, "*") {
		return ptrSize, ptrSize, true
	}
	// Zig spellings (the zdef Zig dialect uses these as ffi.* type names too).
	switch name {
	case "i8", "u8":
		return 1, 1, true
	case "i16", "u16":
		return 2, 2, true
	case "i32", "u32", "f32", "c_int", "c_uint":
		return 4, 4, true
	case "i64", "u64", "f64", "c_longlong", "c_ulonglong":
		return 8, align64, true
	case "usize", "isize", "c_long", "c_ulong":
		return ptrSize, ptrSize, true
	}
	if strings.HasPrefix(name, "*") || strings.HasPrefix(name, "[*") || strings.HasPrefix(name, "?*") {
		return ptrSize, ptrSize, true
	}

	switch name {
	case "bool", "_Bool", "char", "signed char", "unsigned char", "int8_t", "uint8_t":
		return 1, 1, true
	case "short", "short int", "unsigned short", "unsigned short int", "int16_t", "uint16_t":
		return 2, 2, true
	case "int", "signed", "signed int", "unsigned", "unsigned int", "int32_t", "uint32_t":
		return 4, 4, true
	case "long long", "long long int", "unsigned long long", "unsigned long long int", "int64_t", "uint64_t":
		return 8, align64, true
	case "long", "long int", "unsigned long", "unsigned long int",
		"size_t", "ssize_t", "ptrdiff_t", "intptr_t", "uintptr_t":
		return ptrSize, ptrSize, true
	case "float":
		return 4, 4, true
	case "double":
		return 8, align64, true
	default:
		return 0, 0, false
	}
}

// structLayout computes the size, alignment, and per-field byte offsets of a C
// struct whose fields have the given type names, applying the standard C rule:
// each field starts at the next multiple of its alignment, and the struct's size
// is rounded up to its overall alignment. This mirrors what a C compiler lays out
// for a plain `struct { ... }` of scalar/pointer fields, so a Buzz script can
// alloc(size), write each field at its offset, and pass the address to C.
func StructLayout(fieldTypes []string) (size, align int, offsets []int, err error) {
	return StructLayoutWith(fieldTypes, nil)
}

// NamedLayout is a previously-declared aggregate's computed size and alignment,
// keyed by name for StructLayoutWith / UnionLayoutWith.
type NamedLayout struct {
	Size, Align int
	// IsUnion records that the declaration was a union, so a later consumer picks
	// UnionLayoutWith rather than StructLayoutWith. Size and Align alone cannot say:
	// they are the ANSWER for this aggregate, while a consumer laying the same name
	// out again (marshalStructArg does, to get field offsets) needs the RULE. Without
	// it a union was marshalled with struct offsets and struct size.
	IsUnion bool
}

// StructLayoutWith is StructLayout with a table of aggregates already declared in
// the same zdef, so a field may name another struct or union. Upstream's ffi.buzz
// relies on it: `Misc` is a union whose second member is the `Data` struct declared
// above it. CTypeLayout knows only primitives, so without the table that field is
// an "unknown C type".
func StructLayoutWith(fieldTypes []string, known map[string]NamedLayout) (size, align int, offsets []int, err error) {
	offsets = make([]int, len(fieldTypes))
	for i, ft := range fieldTypes {
		fsize, falign, ok := lookupLayout(ft, known)
		if !ok {
			return 0, 0, nil, fmt.Errorf("buzz: ffi: unknown C type %q in struct field %d", ft, i)
		}
		size = roundUp(size, falign)
		offsets[i] = size
		size += fsize
		if falign > align {
			align = falign
		}
	}
	if align == 0 {
		align = 1
	}
	size = roundUp(size, align)
	logLayout("ffi struct layout", fieldTypes, size, align, offsets)
	return size, align, offsets, nil
}

// logLayout reports one computed aggregate layout. A wrong offset here marshals
// plausible garbage instead of raising, so the offsets are the whole point of the
// record. Guarded because the slice copy is not free on an unobserved run.
func logLayout(msg string, fieldTypes []string, size, align int, offsets []int) {
	if !ffiLogEnabled(FFILevelTrace) {
		return
	}
	ffiLog(FFILevelTrace, msg,
		slog.Any("fields", fieldTypes),
		slog.Int("size", size),
		slog.Int("align", align),
		slog.Any("offsets", slices.Clone(offsets)),
	)
}

func roundUp(n, to int) int {
	if to <= 1 {
		return n
	}
	if r := n % to; r != 0 {
		return n + (to - r)
	}
	return n
}

// ---- pinned-memory registry ----

type pinnedBuf struct {
	data []byte
	pin  memPin // runtime.Pinner on native; a no-op on TinyGo (see ffi_pin*.go)
}

// memRegistry maps the base address of a live ffi.alloc block to its pinned
// backing slice. Guarded by a mutex because, unlike the single-Session operand
// stack, allocations may outlive a call and be touched from another Session's
// goroutine; the lock is off any hot path.
var (
	memMu       sync.Mutex
	memRegistry = map[uintptr]*pinnedBuf{}
)

// AllocFFI reserves n zeroed bytes that stay at a fixed address until FreeFFI,
// returning that address. The address is suitable to pass to a C function
// expecting void*/T* (a zdef pointer parameter). n must be > 0.
func AllocFFI(n int) (uintptr, error) {
	if n <= 0 {
		return 0, fmt.Errorf("buzz: ffi: alloc size must be > 0, got %d", n)
	}
	pb := &pinnedBuf{data: make([]byte, n)}
	pb.pin.Pin(&pb.data[0])
	addr := uintptr(unsafe.Pointer(&pb.data[0]))
	memMu.Lock()
	memRegistry[addr] = pb
	live := len(memRegistry)
	memMu.Unlock()
	if ffiLogEnabled(FFILevelTrace) {
		ffiLog(FFILevelTrace, "ffi alloc",
			slog.Uint64("addr", uint64(addr)),
			slog.Int("size", n),
			slog.Int("live", live),
		)
	}
	return addr, nil
}

// WriteFFIBytes copies b into a block previously returned by AllocFFI. It is how a
// Buffer hands its accumulated contents to C in one step, rather than looping
// through the per-scalar ffi.write path.
//
// The block is a pinned Go slice, so this is an ordinary copy: no unsafe write
// through the address. A short block is an error rather than a truncating copy: the
// caller sized the allocation and a mismatch means it got the size wrong.
func WriteFFIBytes(addr uintptr, b []byte) error {
	memMu.Lock()
	defer memMu.Unlock()
	pb, ok := memRegistry[addr]
	if !ok {
		return fmt.Errorf("buzz: ffi: write to unknown address %#x (not from ffi.alloc, or already freed)", addr)
	}
	if len(b) > len(pb.data) {
		return fmt.Errorf("buzz: ffi: write of %d bytes into a %d-byte block", len(b), len(pb.data))
	}
	copy(pb.data, b)
	return nil
}

// FreeFFI releases a block previously returned by AllocFFI, unpinning its memory.
// Freeing an unknown address is an error (double free or a foreign pointer).
func FreeFFI(addr uintptr) error {
	memMu.Lock()
	pb, ok := memRegistry[addr]
	if !ok {
		memMu.Unlock()
		return fmt.Errorf("buzz: ffi: free of unknown address %#x (not from ffi.alloc, or already freed)", addr)
	}
	pb.pin.Unpin()
	delete(memRegistry, addr)
	size, live := len(pb.data), len(memRegistry)
	// Unlocked BEFORE logging, matching AllocFFI. An embedder's slog.Handler is
	// arbitrary code; running it under the allocator's mutex means a handler that
	// itself allocates FFI memory deadlocks.
	memMu.Unlock()
	if ffiLogEnabled(FFILevelTrace) {
		ffiLog(FFILevelTrace, "ffi free",
			slog.Uint64("addr", uint64(addr)),
			slog.Int("size", size),
			slog.Int("live", live),
		)
	}
	return nil
}

// allocSlot returns the [offset, offset+size) window of the alloc block at addr,
// erroring if addr is not a live allocation or the window is out of bounds. This
// is the bounds check that keeps read*/write* from straying outside memory we own.
func allocSlot(addr uintptr, offset, size int) ([]byte, error) {
	if offset < 0 {
		return nil, fmt.Errorf("buzz: ffi: negative offset %d", offset)
	}
	memMu.Lock()
	pb, ok := memRegistry[addr]
	memMu.Unlock()
	if !ok {
		return nil, fmt.Errorf("buzz: ffi: address %#x is not a live ffi.alloc block", addr)
	}
	if offset+size > len(pb.data) {
		return nil, fmt.Errorf("buzz: ffi: read/write at offset %d size %d exceeds %d-byte block", offset, size, len(pb.data))
	}
	return pb.data[offset : offset+size], nil
}

// WriteScalar stores an integer or floating value of the named C type into the
// alloc block at addr+offset, using native byte order. Floating types interpret
// f; integer types interpret i (callers pass whichever the type implies).
func WriteScalar(addr uintptr, offset int, ctype string, i int64, f float64, isFloat bool) error {
	size, _, ok := CTypeLayout(ctype)
	if !ok {
		return fmt.Errorf("buzz: ffi: unknown C type %q", ctype)
	}
	slot, err := allocSlot(addr, offset, size)
	if err != nil {
		return err
	}
	switch ctype {
	case "float", "f32":
		binary.NativeEndian.PutUint32(slot, math.Float32bits(float32(f)))
	case "double", "f64":
		binary.NativeEndian.PutUint64(slot, math.Float64bits(f))
	default:
		u := uint64(i)
		if isFloat {
			u = uint64(int64(f))
		}
		putUintN(slot, u, size)
	}
	return nil
}

// ReadScalar loads a value of the named C type from addr+offset. It returns the
// value as an int64 (integers, sign-extended for signed widths) or float64
// (float/double); isFloat says which the caller should read.
func ReadScalar(addr uintptr, offset int, ctype string) (i int64, f float64, isFloat bool, err error) {
	size, _, ok := CTypeLayout(ctype)
	if !ok {
		return 0, 0, false, fmt.Errorf("buzz: ffi: unknown C type %q", ctype)
	}
	slot, err := allocSlot(addr, offset, size)
	if err != nil {
		return 0, 0, false, err
	}
	switch ctype {
	case "float", "f32":
		return 0, float64(math.Float32frombits(binary.NativeEndian.Uint32(slot))), true, nil
	case "double", "f64":
		return 0, math.Float64frombits(binary.NativeEndian.Uint64(slot)), true, nil
	default:
		u := getUintN(slot, size)
		if IsPointerCType(ctype) {
			// A foreign pointer: return its raw bits as int64 (a lossless 64-bit
			// container — pointers are not sign-extended); the caller wraps it in
			// a `ud` value to preserve the full address.
			return int64(u), 0, false, nil
		}
		return signExtend(u, size, isSignedCType(ctype)), 0, false, nil
	}
}

// IsPointerCType reports whether a C/Zig type spelling is a pointer (carried as
// a heap-boxed `ud`, not an int — see ReadScalar). Covers `*T`, `?*T`, `[*]T`,
// `[*c]T`, `[*:0]T`, `void*` and the like.
func IsPointerCType(name string) bool {
	s := strings.TrimSpace(name)
	s = strings.TrimPrefix(s, "?")
	return strings.HasPrefix(s, "*") || strings.HasPrefix(s, "[*") ||
		strings.HasSuffix(s, "*")
}

func isSignedCType(name string) bool {
	switch name {
	case "char", "signed char", "short", "short int", "int", "signed", "signed int",
		"long", "long int", "long long", "long long int",
		"int8_t", "int16_t", "int32_t", "int64_t", "ssize_t", "ptrdiff_t", "intptr_t",
		"i8", "i16", "i32", "i64", "isize", "c_int", "c_long", "c_longlong":
		return true
	default:
		return false
	}
}

func putUintN(b []byte, v uint64, n int) {
	switch n {
	case 1:
		b[0] = byte(v)
	case 2:
		binary.NativeEndian.PutUint16(b, uint16(v))
	case 4:
		binary.NativeEndian.PutUint32(b, uint32(v))
	default:
		binary.NativeEndian.PutUint64(b, v)
	}
}

func getUintN(b []byte, n int) uint64 {
	switch n {
	case 1:
		return uint64(b[0])
	case 2:
		return uint64(binary.NativeEndian.Uint16(b))
	case 4:
		return uint64(binary.NativeEndian.Uint32(b))
	default:
		return binary.NativeEndian.Uint64(b)
	}
}

func signExtend(u uint64, size int, signed bool) int64 {
	if !signed || size >= 8 {
		return int64(u)
	}
	bits := uint(size * 8)
	shift := 64 - bits
	return int64(u<<shift) >> shift
}

// UnionLayout computes a C union's layout: every member starts at offset 0, the
// whole is as wide as the widest member, and its alignment is the strictest of
// them, then rounded up so an array of the union stays aligned, the same rule
// StructLayout applies to a struct's tail.
func UnionLayout(fieldTypes []string) (size, align int, offsets []int, err error) {
	return UnionLayoutWith(fieldTypes, nil)
}

// UnionLayoutWith is UnionLayout with the same aggregate table StructLayoutWith takes.
func UnionLayoutWith(fieldTypes []string, known map[string]NamedLayout) (size, align int, offsets []int, err error) {
	offsets = make([]int, len(fieldTypes))
	for i, ft := range fieldTypes {
		fsize, falign, ok := lookupLayout(ft, known)
		if !ok {
			return 0, 0, nil, fmt.Errorf("buzz: ffi: unknown C type %q in union field %d", ft, i)
		}
		if fsize > size {
			size = fsize
		}
		if falign > align {
			align = falign
		}
	}
	if align == 0 {
		align = 1
	}
	if rem := size % align; rem != 0 {
		size += align - rem
	}
	logLayout("ffi union layout", fieldTypes, size, align, offsets)
	return size, align, offsets, nil
}

// lookupLayout resolves a field spelling to its size and alignment, trying the
// primitives first and then the aggregates declared earlier in the same zdef.
func lookupLayout(ft string, known map[string]NamedLayout) (size, align int, ok bool) {
	if s, a, found := CTypeLayout(ft); found {
		return s, a, true
	}
	if l, found := known[ft]; found {
		return l.Size, l.Align, true
	}
	return 0, 0, false
}

// declaredAggregates remembers every struct and union a zdef has declared, so a
// LATER zdef can name one in a field. Upstream's ffi.buzz needs exactly that: it
// declares `Data` in one zdef call and, in a separate call further down the file, a
// union `Misc` with a `Data` member. Each call parses independently, so without this
// the second sees an unknown C type.
//
// Process-wide rather than per-Session because FFIProvider is registered once and
// carries no session; that matches the interface's stated contract (safe for one
// Session at a time).
//
// Lives HERE, in the untagged file, not beside the purego provider: ForeignStructTypes
// in value.go reads it, and value.go compiles on every platform. Putting it behind the
// FFI build tag broke GOOS=windows, GOOS=js and -tags noffi outright.
var declaredAggregates = map[string]NamedLayout{}

// declaredFieldTypes remembers each aggregate's field C types, parallel to the object
// type synthesized for it, so a struct argument can be marshalled field by field.
var declaredFieldTypes = map[string][]string{}

// AllocCString copies s into a NUL-terminated C block and returns its address. The
// caller owns the block and frees it with FreeFFI.
//
// Untagged because it needs nothing from the FFI provider: it is AllocFFI plus a
// copy, both of which are plain Go over a pinned slice.
func AllocCString(s string) (uintptr, error) {
	b := append([]byte(s), 0)
	addr, err := AllocFFI(len(b))
	if err != nil {
		return 0, err
	}
	if err := WriteFFIBytes(addr, b); err != nil {
		_ = FreeFFI(addr)
		return 0, err
	}
	return addr, nil
}

// ReadCString reads a NUL-terminated C string at addr and returns it WITH the
// terminator, matching ffi\cstr so a string that round-trips through C compares
// equal to the one that went in. Empty for a null pointer.
//
// Untagged, alongside AllocCString, because a Buffer reads pointer fields back on
// every platform; putting it behind the FFI build tag broke the non-FFI builds.
// The deref is the same unsafe read AllocFFI's pinned block already relies on.
func ReadCString(addr uintptr) string {
	if addr == 0 {
		return ""
	}
	// Read out of the pinned slice this package allocated, not by dereferencing
	// the address. That is this file's stated contract, "read*/write* operate
	// only on memory this package allocated (looked up in a registry)", and
	// ReadCString was the one place breaking it, which is also why it was the one
	// place vet reported a possible misuse of unsafe.Pointer.
	memMu.Lock()
	pb, ok := memRegistry[addr]
	memMu.Unlock()
	if !ok {
		return ""
	}
	for i, c := range pb.data {
		if c == 0 {
			return string(pb.data[:i]) + "\x00"
		}
	}
	return string(pb.data) + "\x00"
}
