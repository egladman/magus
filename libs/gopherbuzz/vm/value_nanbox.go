//go:build !buzz_safe && !buzz_unsafe

package vm

import (
	"math"
	"sync"
	"sync/atomic"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
)

// NaN-box encoding: all Buzz values packed into one uint64 word.
//
// A 64-bit IEEE 754 double is a quiet NaN when bits 62-51 are all 1 (mask
// 0x7FF8_0000_0000_0000, named qnanMask). Any uint64 with those bits set is
// not a valid normal float; we use that space for non-float Buzz types.
// Normal doubles (including ±Inf) pass through as raw bits; incoming NaNs
// are canonicalised to a reserved quiet-NaN pattern (nanboxNaN).
//
// Layout for tagged (non-float) values:
//   bits 62-51 : qnanMask bits (always set for tagged values)
//   bits 50-48 : coarse kind (3 bits)
//   bits 47- 0 : payload (48 bits)
//     for heap refs: bits 47-43 = fine heap kind (5 bits), bits 42-0 = table index (43 bits)
//     for int/bool/null: full 48 bits used as the immediate payload
//
// Coarse kinds:
//   0 nanboxNull — null             (payload unused)
//   1 nanboxBool — bool             (payload: 0=false, 1=true)
//   2 nanboxInt  — int48            (payload: 48-bit signed integer)
//   3 nanboxHeap — heap ref         (bits 47-43: fine kind → valueTag; bits 42-0: gHeapArr index)
//   4 nanboxNaN  — canonical NaN float (num() returns a standard quiet-NaN bit pattern)
//   5-7          — reserved
//
// Heap fine kinds offset from tagStr (4): fine 0=tagStr, 1=tagList, …. The field is 5
// bits because there are now 17 heap kinds: a 4-bit field held exactly 16, and the
// 17th (tagCell) silently overflowed into the coarse field, decoding every cell as a
// tagStr. heapFineFits below is the build-time guard against a repeat; the bit came
// from the index, which still addresses 8 trillion entries.
//
// int48 range: ±2^47 ≈ ±140 trillion — sufficient for magus scripting.
//
// GC anchoring: all heap objects live in the global grow-only slice gHeapArr.
// The stack holds uint64 indices → no GC write barriers on stack push/pop/arith.
// Objects are pinned for the process lifetime (M3 trade-off; M4 can compact).

const (
	qnanMask    = uint64(0x7FF8_0000_0000_0000)
	payMask48   = uint64(0x0000_FFFF_FFFF_FFFF) // bits 47-0: 48-bit payload
	idxMaskHeap = uint64(0x0000_07FF_FFFF_FFFF) // bits 42-0: 43-bit heap index
	coarseShift = 48
	fineShift   = 43
	fineMask    = uint64(0x1F) // bits 47-43: 5-bit fine heap kind

	nanboxNull = uint64(0)
	nanboxBool = uint64(1)
	nanboxInt  = uint64(2)
	nanboxHeap = uint64(3)
	nanboxNaN  = uint64(4)

	// Coarse kinds 5-7, listed as reserved in the layout above, hold the sized
	// integers: see wideValue and smallValue. tagStr is 7, not 4.
	nanboxInt64  = uint64(5)
	nanboxUint64 = uint64(6)
	nanboxSmall  = uint64(7)

	// canonNaNBits is returned by num() for a NaN float value.
	// math.Float64frombits(canonNaNBits) is a quiet NaN.
	canonNaNBits = uint64(0x7FF8_0000_0000_0001)
)

// Value is the NaN-boxed Buzz runtime value (8 bytes).
// Immediates (null/bool/int/float) are self-contained.
// Heap refs carry an index into the global gHeapArr table.
type Value uint64

func (v Value) tag() valueTag {
	u := uint64(v)
	if u&qnanMask != qnanMask {
		return tagFloat
	}
	switch (u >> coarseShift) & 7 {
	case nanboxNull:
		return tagNull
	case nanboxBool:
		return tagBool
	case nanboxInt:
		return tagInt
	case nanboxHeap:
		fine := (u >> fineShift) & fineMask
		return valueTag(fine + uint64(tagStr))
	case nanboxInt64:
		return tagInt64
	case nanboxUint64:
		return tagUint64
	case nanboxSmall:
		return tagSmall
	default: // nanboxNaN
		return tagFloat
	}
}

func (v Value) num() uint64 {
	u := uint64(v)
	if u&qnanMask != qnanMask {
		return u // normal float: bits are the float64 payload
	}
	switch (u >> coarseShift) & 7 {
	case nanboxNaN:
		return canonNaNBits
	case nanboxInt, nanboxInt64:
		p := u & payMask48
		if p&(1<<47) != 0 { // sign-extend from bit 47
			return p | ^payMask48
		}
		return p
	default:
		return u & payMask48
	}
}

var (
	Null  = Value(qnanMask | (nanboxNull << coarseShift))
	True  = Value(qnanMask | (nanboxBool << coarseShift) | 1)
	False = Value(qnanMask | (nanboxBool << coarseShift))
)

// IntValue returns a Buzz integer Value. Inputs outside ±2^47 are silently truncated.
func IntValue(n int64) Value {
	return Value(qnanMask | (nanboxInt << coarseShift) | (uint64(n) & payMask48))
}

// FloatValue returns a Buzz float Value, canonicalising NaN inputs.
func FloatValue(f float64) Value {
	if math.IsNaN(f) {
		return Value(qnanMask | (nanboxNaN << coarseShift))
	}
	return Value(math.Float64bits(f))
}

// BoolValue returns True or False.
func BoolValue(b bool) Value {
	if b {
		return True
	}
	return False
}

// heapVal is the interface satisfied by all heap payload types.
// Mirrors value_safe.go so both safe and nanbox builds use interface-based storage.
type heapVal interface{ heapKind() valueTag }

// ─── Global heap table ────────────────────────────────────────────────────────
//
// All heap objects live in the global table anchored by gHeapPtr. Heap Values
// carry a 44-bit index into this slice; the stack is therefore pointerless
// ([]uint64) and requires no GC write barriers on push/pop/arithmetic.
//
// Reads are lock-free: gHeapGet loads the *[]heapVal atomic pointer and indexes
// the slice directly (no mutex). Writes hold gHeapMu to serialise concurrent
// appends, then atomically publish the new slice header via gHeapPtr.Store.
//
// Safety: an index only becomes reachable in a Value after gHeapAlloc returns,
// which is after the atomic store. Any goroutine that can observe the index in a
// Value must have received it through a happens-before channel that already
// includes the store, so the load in gHeapGet always sees a slice long enough to
// contain the index.
//
// A slot lives until the Owner holding it is released (see owner.go); a slot no
// owner holds lives for the process. Released slots are reused, so the table
// itself stops growing at the peak number of live objects.

var (
	gHeapMu  sync.Mutex
	gHeapPtr atomic.Pointer[[]heapVal]
)

func init() { //nolint:gochecknoinits // seeds the heap table so the hot-path Load is never nil; atomic.Pointer has no by-value initializer
	s := make([]heapVal, 0, 256)
	gHeapPtr.Store(&s)
	gHeapOwner = make([]*Owner, 0, 256)
}

var (
	// gHeapFree holds released slot indices; gHeapAlloc refills them before it
	// grows the table, so a daemon's table stops at its peak concurrent size.
	gHeapFree []uint64
	// gHeapOwner parallels the table: the owner of each slot, nil for none. It
	// is what lets a claim stop at another owner's values.
	gHeapOwner []*Owner
	// gHeapLive is the number of slots holding an object: table length minus
	// the free list.
	gHeapLive atomic.Int64
	// gHeapAllocs counts allocations monotonically. The attribution sampler
	// reads it: the table length stops growing once slots are reused, but a
	// line that allocates in a loop is still the line to name.
	gHeapAllocs atomic.Int64
	// gHeapUnowned is the number of live non-string slots no owner holds.
	// Written under gHeapMu.
	gHeapUnowned atomic.Int64
	// claimStack is the claim walk's work list, reused across walks. Only
	// touched under gHeapMu.
	claimStack []Value
)

// gHeapAlloc stores ptr in a free slot or a fresh one and hands it to o. The
// package-level value constructors pass nil: they have no VM to charge, so the
// slot stays until a VM adopts it (see VM.adopt) or a session claims it.
func gHeapAlloc(ptr heapVal, o *Owner) uint64 {
	gHeapMu.Lock()
	var idx uint64
	if n := len(gHeapFree); n > 0 {
		idx = gHeapFree[n-1]
		gHeapFree = gHeapFree[:n-1]
		(*gHeapPtr.Load())[idx] = ptr
	} else {
		s := *gHeapPtr.Load()
		idx = uint64(len(s))
		s = append(s, ptr)
		gHeapOwner = append(gHeapOwner, nil)
		gHeapPtr.Store(&s)
	}
	// Peak before live: a HeapStats reader that saw the new live count first
	// could otherwise observe objects > peak, contradicting "high-water mark".
	live := gHeapLive.Load() + 1
	if live > gHeapPeak.Load() {
		gHeapPeak.Store(live)
	}
	gHeapLive.Store(live)
	gHeapAllocs.Add(1)
	if o != nil {
		gHeapOwner[idx] = o
		o.slots = append(o.slots, idx)
	} else if ptr.heapKind() != tagStr {
		gHeapUnowned.Add(1)
	}
	gHeapMu.Unlock()
	return idx
}

// heapClaim is Owner.Claim on this representation.
func heapClaim(o *Owner, vals []Value) {
	gHeapMu.Lock()
	for _, v := range vals {
		walkLocked(o, v, nil)
	}
	gHeapMu.Unlock()
}

// heapSweeps says this representation has a table to free slots from.
const heapSweeps = true

// heapOwned is how many slots o holds. Only o's own goroutine changes the count.
func heapOwned(o *Owner) int { return len(o.slots) }

// intact reports whether v's slot still holds an object of v's kind. A stale
// value can name a slot since freed, poisoned or given to another kind.
func intact(v Value) bool {
	obj := (*gHeapPtr.Load())[uint64(v)&idxMaskHeap]
	return obj != nil && obj.heapKind() == v.tag()
}

// slotObject returns what v's slot holds, the identity a sweep keeps a slot by.
// An accessor will not do: some return a payload inside the slot's object.
func slotObject(v Value) any {
	return (*gHeapPtr.Load())[uint64(v)&idxMaskHeap]
}

// slotMarks is a mark's set of walked slots, one bit per table index.
type slotMarks struct{ bits []uint64 }

func (sm *slotMarks) reset() { clear(sm.bits) }

func (sm *slotMarks) has(idx uint64) bool {
	word := idx >> 6
	return word < uint64(len(sm.bits)) && sm.bits[word]&(1<<(idx&63)) != 0
}

// firstSlot marks v's slot and reports whether this is the walk's first visit
// to it. A stale value names a slot since freed or reused, and is never one.
func (m *marker) firstSlot(v Value) bool {
	if !intact(v) {
		return false
	}
	idx := uint64(v) & idxMaskHeap
	if m.slots.has(idx) {
		return false
	}
	word := idx >> 6
	if word >= uint64(len(m.slots.bits)) {
		m.slots.bits = append(m.slots.bits, make([]uint64, word+1-uint64(len(m.slots.bits)))...)
	}
	m.slots.bits[word] |= 1 << (idx & 63)
	return true
}

// heapSweep frees every slot o holds that m did not walk, and returns how many
// it freed. It touches no slot of another owner.
func heapSweep(o *Owner, m *marker) int {
	gHeapMu.Lock()
	defer gHeapMu.Unlock()
	s := *gHeapPtr.Load()
	kept := o.slots[:0]
	for _, idx := range o.slots {
		if m.slots.has(idx) || (m.byPointer && m.seen[s[idx]]) {
			kept = append(kept, idx)
			continue
		}
		gHeapOwner[idx] = nil
		uncount(s[idx])
		if poisonReleased {
			s[idx] = released{}
			continue
		}
		s[idx] = nil
		gHeapFree = append(gHeapFree, idx)
	}
	freed := len(o.slots) - len(kept)
	o.slots = kept
	gHeapLive.Add(-int64(freed))
	return freed
}

// uncount drops a freed slot's object from the counters that follow it.
func uncount(obj heapVal) {
	if s, ok := obj.(*strObj); ok && s.buf != nil {
		unbuffer(s.buf)
	}
}

// trackBuffered does nothing here: freeing a buffered str's slot uncounts it.
func trackBuffered(*strObj) {}

// heapRelease is Owner.Release on this representation.
func heapRelease(o *Owner, roots []Value) {
	gHeapMu.Lock()
	if len(roots) > 0 {
		seen := make(map[uint64]bool, len(o.slots))
		for _, v := range roots {
			walkLocked(o, v, seen)
		}
	}
	s := *gHeapPtr.Load()
	for _, idx := range o.slots {
		uncount(s[idx])
		s[idx] = nil
		gHeapOwner[idx] = nil
	}
	// See owner_race.go: a poisoned slot panics in gHeapGet instead of being
	// handed out again.
	if poisonReleased {
		for _, idx := range o.slots {
			s[idx] = released{}
		}
	} else {
		gHeapFree = append(gHeapFree, o.slots...)
	}
	gHeapLive.Add(-int64(len(o.slots)))
	o.slots = nil
	gHeapMu.Unlock()
}

// released marks a slot poisoned by heapRelease under the race detector.
type released struct{}

func (released) heapKind() valueTag { return tagNull }

// walkLocked gives o every unowned slot reachable from root; a slot's owner
// mark is also its visited mark, so a cycle terminates. With seen non-nil the
// walk also descends through slots o already holds, once each. Callers hold
// gHeapMu.
func walkLocked(o *Owner, root Value, seen map[uint64]bool) {
	s := *gHeapPtr.Load()
	stack := append(claimStack[:0], root)
	for len(stack) > 0 {
		v := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if !ownable(v) {
			continue
		}
		idx := uint64(v) & idxMaskHeap
		switch owner := gHeapOwner[idx]; {
		case owner == nil:
			if s[idx] == nil || interned(s[idx]) {
				continue
			}
			if poisonReleased {
				if _, gone := s[idx].(released); gone {
					continue
				}
			}
			gHeapOwner[idx] = o
			o.slots = append(o.slots, idx)
			gHeapUnowned.Add(-1)
		case owner == o && seen != nil && !seen[idx]:
			seen[idx] = true
		default:
			continue
		}
		stack = appendEdges(stack, s[idx], nil)
	}
	claimStack = stack[:0]
}

// interned reports whether obj is a str the intern table holds. Its slot is
// cached on the object for the life of the process, so no owner may take it.
func interned(obj heapVal) bool {
	str, ok := obj.(*strObj)
	return ok && str.heapIdx.Load() != 0
}

// attach gives v to the owner of container, if one holds it and none holds v.
// A host that stores a fresh value into a session's map hands it over here, so
// a member the host later overwrites is not stranded unowned.
func attach(container, v Value) {
	if !ownable(v) || !ownable(container) {
		return
	}
	gHeapMu.Lock()
	if owner := gHeapOwner[uint64(container)&idxMaskHeap]; owner != nil {
		walkLocked(owner, v, nil)
	}
	gHeapMu.Unlock()
}

// alloc interns ptr for vm's owner and returns its Value. VM code allocates
// through it rather than heapValue so the object dies with the session.
func alloc[T heapVal](vm *VM, tag valueTag, ptr T) Value {
	return encodeHeap(tag, gHeapAlloc(ptr, vm.owner))
}

// gHeapGet returns the heap object at idx. Lock-free: loads an atomic snapshot
// of the slice header and indexes it directly.
func gHeapGet(idx uint64) heapVal {
	o := (*gHeapPtr.Load())[idx]
	if poisonReleased {
		if _, ok := o.(released); ok {
			panic("buzz: value used after its session closed or collected it")
		}
	}
	return o
}

// heapFineFits fails to compile once the last heap tag, tagBoxUint64, outgrows
// the fine field. Point it at any new last heap tag. The overflow is otherwise
// silent: tagCell once decoded as tagStr.
const heapFineFits = uint64(fineMask) - uint64(tagBoxUint64-tagStr)

// int64Box and uint64Box hold an integer past the inline payload. A box holds no
// Value, so the collector frees it as it frees a str.
type (
	int64Box  struct{ bits uint64 }
	uint64Box struct{ bits uint64 }
)

func (*int64Box) heapKind() valueTag  { return tagBoxInt64 }
func (*uint64Box) heapKind() valueTag { return tagBoxUint64 }

// wideValue returns bits as an int64 Value, or as a uint64 one when unsigned is
// set. A value the payload holds is always inline, so it never equals a box.
// Any other is boxed in a slot o owns.
func wideValue(bits uint64, unsigned bool, o *Owner) Value {
	if unsigned {
		if bits <= payMask48 {
			return Value(qnanMask | (nanboxUint64 << coarseShift) | bits)
		}
		return encodeHeap(tagBoxUint64, gHeapAlloc(&uint64Box{bits}, o))
	}
	if n := int64(bits); n<<16>>16 == n {
		return Value(qnanMask | (nanboxInt64 << coarseShift) | (bits & payMask48))
	}
	return encodeHeap(tagBoxInt64, gHeapAlloc(&int64Box{bits}, o))
}

// wideBits returns the 64 bits of an int64 or uint64 Value, inline or boxed.
func (v Value) wideBits() uint64 {
	u := uint64(v)
	switch (u >> coarseShift) & 7 {
	case nanboxUint64:
		return u & payMask48
	case nanboxHeap:
		switch box := nanboxObj(v).(type) {
		case *int64Box:
			return box.bits
		case *uint64Box:
			return box.bits
		}
		return 0
	}
	return uint64(int64(u<<16) >> 16) // nanboxInt64: sign-extend from bit 47
}

// smallValue packs a sized value's payload, its SizedKind over its low 32 bits.
func smallValue(payload uint64) Value {
	return Value(qnanMask | (nanboxSmall << coarseShift) | payload)
}

// encodeHeap packs a valueTag and global heap index into a NaN-box heap-ref Value.
func encodeHeap(t valueTag, idx uint64) Value {
	fine := uint64(t - tagStr) // tagStr is the base of heap tags; fine kind 0=str, ...
	return Value(qnanMask | (nanboxHeap << coarseShift) | (fine << fineShift) | (idx & idxMaskHeap))
}

// heapValue interns ptr into the global heap table and returns the NaN-box Value.
// This is the shared constructor used by StringValue, ListValue, NewMap, etc.
func heapValue[T heapVal](tag valueTag, ptr T) Value {
	return encodeHeap(tag, gHeapAlloc(ptr, nil))
}

// internedStringValue returns the string Value for an interned *strObj, caching its
// global-heap index on the object (stored as index+1, 0 = unset) so every Value
// for the same content shares one heap entry instead of appending a fresh one on
// each StringValue call. This keeps string-churning loops (e.g. a sliding sub())
// from growing the never-freed heap. A lost CAS race orphans one heap slot,
// which is bounded and harmless since it still points at the same strObj.
func internedStringValue(o *strObj) Value {
	if e := o.heapIdx.Load(); e != 0 {
		return encodeHeap(tagStr, e-1)
	}
	idx := gHeapAlloc(o, nil)
	if !o.heapIdx.CompareAndSwap(0, idx+1) {
		idx = o.heapIdx.Load() - 1
	}
	return encodeHeap(tagStr, idx)
}

// sameObj reports heap identity. Callers have already verified a.tag() == b.tag(),
// so the fine-kind bits match; only the index varies between distinct objects.
func sameObj(a, b Value) bool {
	return uint64(a)&payMask48 == uint64(b)&payMask48
}

// value-level asX accessors: look up the global heap table.

func nanboxObj(v Value) heapVal            { return gHeapGet(uint64(v) & idxMaskHeap) }
func (v Value) asString() *strObj          { return nanboxObj(v).(*strObj) }
func (v Value) asUD() *udObj               { return nanboxObj(v).(*udObj) }
func (v Value) asList() *listObj           { return nanboxObj(v).(*listObj) }
func (v Value) asMap() *mapObj             { return nanboxObj(v).(*mapObj) }
func (v Value) asFun() *funObj             { return nanboxObj(v).(*funObj) }
func (v Value) asDirect() *directObj       { return nanboxObj(v).(*directObj) }
func (v Value) asObject() *objectInst      { return nanboxObj(v).(*objectInst) }
func (v Value) asObjectDef() *objectDefObj { return nanboxObj(v).(*objectDefObj) }
func (v Value) asEnumDef() *enumDefObj     { return nanboxObj(v).(*enumDefObj) }
func (v Value) asEnumVal() *enumValObj     { return nanboxObj(v).(*enumValObj) }
func (v Value) asIterState() *iterStateObj { return nanboxObj(v).(*iterStateObj) }
func (v Value) asRange() *rangeObj         { return nanboxObj(v).(*rangeObj) }
func (v Value) asFib() *fibObj             { return nanboxObj(v).(*fibObj) }
func (v Value) asPat() *patObj             { return nanboxObj(v).(*patObj) }
func (v Value) asCell() *cellObj           { return nanboxObj(v).(*cellObj) }
func (v Value) asType() *typeObj           { return nanboxObj(v).(*typeObj) }

// asObjDecl returns the *ast.ObjectDecl payload. Only valid when tag == tagObjDecl.
func (v Value) asObjDecl() *ast.ObjectDecl { return nanboxObj(v).(*objDeclPayload).ObjectDecl }

// VM-context accessors: delegate to the value-level forms (global heap).
func (vm *VM) asString(v Value) *strObj          { return v.asString() }
func (vm *VM) asList(v Value) *listObj           { return v.asList() }
func (vm *VM) asMap(v Value) *mapObj             { return v.asMap() }
func (vm *VM) asFun(v Value) *funObj             { return v.asFun() }
func (vm *VM) asDirect(v Value) *directObj       { return v.asDirect() }
func (vm *VM) asObject(v Value) *objectInst      { return v.asObject() }
func (vm *VM) asObjectDef(v Value) *objectDefObj { return v.asObjectDef() }
func (vm *VM) asEnumDef(v Value) *enumDefObj     { return v.asEnumDef() }
func (vm *VM) asEnumVal(v Value) *enumValObj     { return v.asEnumVal() }
func (vm *VM) asIterState(v Value) *iterStateObj { return v.asIterState() }
func (vm *VM) asRange(v Value) *rangeObj         { return v.asRange() }
func (vm *VM) asFib(v Value) *fibObj             { return v.asFib() }
func (vm *VM) asPat(v Value) *patObj             { return v.asPat() }
func (vm *VM) asCell(v Value) *cellObj           { return v.asCell() }
func (vm *VM) asObjDecl(v Value) *ast.ObjectDecl { return v.asObjDecl() }

// VM-context allocators: intern into the global heap under the VM's owner.
func (vm *VM) allocFun(ptr *funObj) Value             { return alloc(vm, tagFun, ptr) }
func (vm *VM) allocMap(ptr *mapObj) Value             { return alloc(vm, tagMap, ptr) }
func (vm *VM) allocFib(ptr *fibObj) Value             { return alloc(vm, tagFib, ptr) }
func (vm *VM) allocObject(ptr *objectInst) Value      { return alloc(vm, tagObject, ptr) }
func (vm *VM) allocObjectDef(ptr *objectDefObj) Value { return alloc(vm, tagObjectDef, ptr) }
func (vm *VM) allocIterState(ptr *iterStateObj) Value { return alloc(vm, tagIterState, ptr) }

// allocEnumVal interns one case of def under def's owner, falling back to vm's while
// def has none: the case lives in def's table, so it must last as long as def does.
// A nil vm leaves a case of an unowned def unowned, as def is.
func (vm *VM) allocEnumVal(def Value, ptr *enumValObj) Value {
	gHeapMu.Lock()
	o := gHeapOwner[uint64(def)&idxMaskHeap]
	gHeapMu.Unlock()
	if o == nil && vm != nil {
		o = vm.owner
	}
	return encodeHeap(tagEnumVal, gHeapAlloc(ptr, o))
}
