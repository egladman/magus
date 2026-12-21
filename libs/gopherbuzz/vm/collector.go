package vm

import (
	"context"
	"slices"
	"sync/atomic"
	"time"
)

// CollectFloor is the fewest slots an owner takes between two frees, so a short
// program never pays for a mark.
const CollectFloor = 4096

// CollectBytes is the fewest bytes of str buffer an owner takes between two
// frees. It is small beside a Go heap, so that heap holds steady.
const CollectBytes = 4 << 20

var (
	collectRuns     atomic.Int64
	collectSwept    atomic.Int64
	collectDeferred atomic.Int64
	collectMarkTime atomic.Int64
)

// CollectStats counts what collecting owners have freed across the process.
type CollectStats struct {
	// Collections is how many times an owner marked and freed.
	Collections int
	// Swept is how many slots those collections freed.
	Swept int
	// Deferred counts ticks where a collection was due and could not run. A host
	// whose count only grows never reaches a point where freeing is safe.
	Deferred int
	// MarkTime is the total time spent marking.
	MarkTime time.Duration
}

// ReadCollectStats returns the process-wide collection counters. Safe to call
// from any goroutine.
func ReadCollectStats() CollectStats {
	return CollectStats{
		Collections: int(collectRuns.Load()),
		Swept:       int(collectSwept.Load()),
		Deferred:    int(collectDeferred.Load()),
		MarkTime:    time.Duration(collectMarkTime.Load()),
	}
}

// CollectsEagerly reports the test build that collects at every VM tick and call return.
const CollectsEagerly = collectEager

// frees reports whether o frees slots while its interpreters run.
func (o *Owner) frees() bool {
	return o != nil && o.collect != nil && o.collect.frees
}

// NewCollectingOwner returns an owner that frees the slots nothing reaches while
// its interpreters run, not only at Release. Its host pins every value it keeps
// across calls: a value only a Go variable names is freed.
func NewCollectingOwner() *Owner {
	st := newCollectState()
	st.frees = true
	return &Owner{collect: st}
}

// holder is one registered source of host-held values.
type holder struct {
	each func(mark func(Value))
}

// Roots registers each as a source of values the host keeps outside any
// interpreter, such as in a Go map. Every sweep calls it. The returned func
// removes it.
func (o *Owner) Roots(each func(mark func(Value))) (remove func()) {
	if o == nil {
		return func() {}
	}
	st := o.sweepState()
	if st.holders == nil {
		st.holders = map[*holder]struct{}{}
	}
	h := &holder{each: each}
	st.holders[h] = struct{}{}
	return func() { delete(st.holders, h) }
}

// RootConstants keeps a compiled chunk's constants for the owner's life. A
// function can run long after the call that compiled it has returned.
func (o *Owner) RootConstants(vals ...Value) {
	if o == nil || !heapSweeps {
		return
	}
	st := o.sweepState()
	if st.constObjs == nil {
		st.constObjs = map[any]struct{}{}
	}
	for _, v := range vals {
		if !ownable(v) {
			continue
		}
		obj := slotObject(v)
		if _, known := st.constObjs[obj]; known {
			continue
		}
		st.constObjs[obj] = struct{}{}
		st.consts = append(st.consts, v)
	}
}

// FreeIfDue frees the owner's unreachable slots when a collection is due. A
// session calls it as a call returns, to the host or to a native. A short call
// never reaches a tick, so a native that makes many would otherwise free none.
func (o *Owner) FreeIfDue() {
	if o == nil || !heapSweeps {
		return
	}
	st := o.collect
	if st == nil || !(st.frees || collectEager) {
		return
	}
	if collectEager || st.freeDue(o) {
		o.freeUnlessSweeping(nil)
	}
}

// freeUnlessSweeping frees o's unreachable slots and counts a deferral while
// collect() callbacks run. A native between two running interpreters keeps
// what it holds in the outer one's scratch roots.
func (o *Owner) freeUnlessSweeping(vm *VM) {
	st := o.collect
	if st.sweeping {
		collectDeferred.Add(1)
		return
	}
	o.free(vm)
	for _, running := range st.running {
		running.dropInvokeCache()
	}
}

// freeDue reports whether o has taken enough slots since its last free. The
// bound keeps the table within twice what is live.
func (st *collectState) freeDue(o *Owner) bool {
	// One slot can hold a long str, so slots alone would let bytes pile up.
	if st.bufLive.Load()-st.bufAfter >= max(CollectBytes, st.bufAfter) {
		return true
	}
	return heapOwned(o)-st.liveAfter >= max(CollectFloor, st.liveAfter)
}

// freeAtTick frees the owner's unreachable slots when a collection is due.
func (vm *VM) freeAtTick() {
	st := vm.collect
	if !heapSweeps || st == nil || vm.owner == nil || !(st.frees || collectEager) {
		return
	}
	if collectEager || st.freeDue(vm.owner) {
		vm.owner.freeUnlessSweeping(vm)
	}
}

// collects reports whether a collection can free a value vm's native holds.
func (vm *VM) collects() bool {
	return heapSweeps && (collectEager || vm.owner.frees())
}

// hold keeps vals reachable until the native vm is running returns.
func (vm *VM) hold(vals ...Value) {
	if vm.collects() {
		vm.scratch = pushOwnable(vm.scratch, vals...)
	}
}

// holdSpan keeps every value of span reachable until vm's native returns. It
// reads span at each collection, so a later write into it is covered.
func (vm *VM) holdSpan(span []Value) {
	if vm.collects() && len(span) != 0 {
		vm.spans = append(vm.spans, span)
	}
}

// dropScratch forgets what the native that just returned held.
func (vm *VM) dropScratch() {
	clear(vm.scratch)
	vm.scratch = vm.scratch[:0]
	clear(vm.spans)
	vm.spans = vm.spans[:0]
}

// callOutsideExec runs a native for a VM that is not inside Exec. The VM joins
// the running list, so a nested collection marks the native's arguments.
func (vm *VM) callOutsideExec(callee Value, args []Value) (Value, error) {
	vm.markRunning()
	defer vm.unmarkRunning()
	vm.hold(callee)
	vm.hold(args...)
	return vm.interceptCall(vm.asDirect(callee), args)
}

// innermost returns the running VM that ctx's native belongs to, or nil when
// ctx carries no running VM of o.
func (o *Owner) innermost(ctx context.Context) *VM {
	caller := FromContext(ctx)
	if caller == nil || caller.owner != o || o.collect == nil {
		return nil
	}
	if slices.Contains(o.collect.running, caller) {
		return caller
	}
	return nil
}

// HoldArgs keeps vals reachable for a call a native makes back into the
// session, until that native returns. A call from the host holds nothing: the
// host pins what it keeps. A ctx that names no running VM may still come from
// a native, so every running VM holds vals.
func (o *Owner) HoldArgs(ctx context.Context, vals ...Value) {
	if o == nil || o.collect == nil {
		return
	}
	if caller := o.innermost(ctx); caller != nil {
		caller.hold(vals...)
		return
	}
	for _, running := range o.collect.running {
		running.hold(vals...)
	}
}

type builtResultsKey struct{}

// WithBuiltResults marks ctx for a host that builds one call's arguments with
// several calls of its own, as an encoder does. Each result of a call on ctx
// stays held until a call on an unmarked context returns.
func WithBuiltResults(ctx context.Context) context.Context {
	return context.WithValue(ctx, builtResultsKey{}, true)
}

func buildsResults(ctx context.Context) bool {
	marked, _ := ctx.Value(builtResultsKey{}).(bool)
	return marked
}

// dropInvokeCache forgets every cached call target. An entry compares a
// receiver by its slot, and a freed slot can come back holding another object.
func (vm *VM) dropInvokeCache() {
	clear(vm.icache)
	vm.icacheEpoch = vm.collect.epoch
}

// free marks from vm and the owner's roots, then frees every slot the owner
// holds that the mark missed. vm is nil between calls.
func (o *Owner) free(vm *VM) {
	st := o.sweepState()
	start := time.Now()
	// optimization: one marker per owner, walked values kept as a bit per slot.
	//   measured: BenchmarkCollectPinned 2.0 to 0.57 ms/op, 2.1 to 0.33 MB/op (median, n=6 and n=8).
	//   trade-off: the owner keeps one bit per slot of the process table.
	//   assumes: a mark runs no program code, so no second mark starts inside one.
	if st.mark == nil {
		st.mark = &marker{seen: map[any]bool{}}
	}
	m := st.mark
	m.reset()
	m.markVM(vm)
	st.markRoots(m)
	// An instance stays, with all it holds, until its collect() has run.
	for _, inst := range st.collectables {
		m.markObject(inst)
	}
	collectMarkTime.Add(int64(time.Since(start)))
	collectSwept.Add(int64(heapSweep(o, m)))
	collectRuns.Add(1)
	st.liveAfter = heapOwned(o)
	st.bufAfter = st.bufLive.Load()
	st.epoch++
}

// markObject records inst and every instance it reaches.
func (m *marker) markObject(inst *objectInst) {
	if !firstVisit(m.seen, inst) {
		return
	}
	m.byPointer = true
	if m.live != nil {
		m.live[inst] = true
	}
	m.stack = appendEdges(m.stack, inst, m.seen)
	m.drain()
}
