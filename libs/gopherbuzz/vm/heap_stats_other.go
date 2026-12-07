//go:build buzz_safe || buzz_unsafe

package vm

import "runtime"

// The safe and unsafe value representations hold heap objects as ordinary Go
// pointers, so there is no global table to count and none of the pinning the
// nanbox build's accounting exists to diagnose can occur. Everything here but
// the interning counters reports nothing, and the interpreter's sampling hook
// compiles to a no-op.

// HeapStats is a snapshot of the global object heap. This build has no table,
// so only the string counters move: interning pins strings here too.
type HeapStats struct {
	Objects         int
	Peak            int
	InternedStrings int
	InternedBytes   int
	// UnownedObjects is 0: the collector reclaims every object here.
	UnownedObjects int
	// BufferedStrings and BufferedBytes count the buffered strings made and
	// the arrays their buffers allocated. The collector reclaims both here,
	// so they count what was made, not what is held.
	BufferedStrings int
	BufferedBytes   int
}

// ReadHeapStats reports the string counters. The table counts are zero:
// this build has no global heap table.
func ReadHeapStats() HeapStats {
	return HeapStats{
		InternedStrings: int(internedStrings.Load()),
		InternedBytes:   int(internedBytes.Load()),
		BufferedStrings: int(bufferedStrings.Load()),
		BufferedBytes:   int(bufferedBytes.Load()),
	}
}

// ResetHeapStats does nothing: there is no peak or attribution to rebase.
func ResetHeapStats() {}

// HeapSite is one source position and the heap growth attributed to it.
type HeapSite struct {
	Site    string
	Objects int64
}

// HeapHotSites reports nothing: this build has no heap growth to attribute.
func HeapHotSites(int) ([]HeapSite, bool) { return nil, false }

// heapSampleMask is set so the interpreter's masked check never fires.
const heapSampleMask = ^uint64(0)

// sampleHeapGrowth is a no-op; the call site is unreachable given heapSampleMask.
func sampleHeapGrowth(*frame, *int) {}

// HeapProfile reports nothing: this build has no global heap table.
func HeapProfile() map[string]int { return nil }

// heapSweeps says this build has no table: Go's collector frees its objects.
const heapSweeps = false

// heapOwned reports 0: an owner holds no slots on this build.
func heapOwned(*Owner) int { return 0 }

// intact reports true: a value here is a Go pointer, never a stale slot.
func intact(Value) bool { return true }

// slotObject returns the object a mark visits once. A value that holds no other
// has none: nothing here is swept, so only the walk needs an identity.
func slotObject(v Value) any { return edgeHolder(v) }

// trackBuffered uncounts o when Go's collector frees it, the only free event
// this build has.
func trackBuffered(o *strObj) { runtime.AddCleanup(o, unbuffer, o.buf) }

// slotMarks is empty: with no table, seen holds every object walked.
type slotMarks struct{}

func (*slotMarks) reset() {}

// firstSlot records v's object in seen and reports whether it was new.
func (m *marker) firstSlot(v Value) bool {
	slot := slotObject(v)
	return slot != nil && firstVisit(m.seen, slot)
}

// heapSweep frees nothing: this build has no slots.
func heapSweep(*Owner, *marker) int { return 0 }

// heapLen reports 0: this build has no global heap table to seed from.
func heapLen() int { return 0 }
