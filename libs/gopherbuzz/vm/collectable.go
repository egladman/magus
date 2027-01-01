package vm

import (
	"context"
	"sync/atomic"
)

// A collect() callback runs when the program cannot reach an object. The mark
// walks the interpreter's own roots, because a Go finalizer runs later, on
// another goroutine.

// vmCtxKey retrieves the running VM from the context a host callable receives.
type vmCtxKey struct{}

// FromContext returns the VM whose call is in progress, or nil. It is for the
// rare operation about the interpreter itself; `gc\collect()` is the only one.
func FromContext(ctx context.Context) *VM {
	v, _ := ctx.Value(vmCtxKey{}).(*VM)
	return v
}

// gcMinThreshold is the smallest registry length that arms an automatic sweep.
// Few types declare collect(). It bounds a program that allocates them in a
// loop and never calls gc\collect().
const gcMinThreshold = 256

// collectState is the registry and the roots a sweep marks from. An Owner holds
// one for all its VMs, so an instance outlives the call that made it. A VM with
// no owner keeps its own.
type collectState struct {
	collectables []*objectInst
	// threshold is the registry length that arms an automatic sweep, and sweeping
	// declines a sweep nested inside one already running.
	threshold int
	sweeping  bool
	// running holds every VM inside Exec, innermost last. A host callable that
	// calls back into Buzz leaves its outer VM here, so its frames stay roots.
	running []*VM
	// envs, results and pins are what a host holds between calls. They are each
	// session's globals, each depth's last result, and pinned values.
	envs    map[*Env]struct{}
	results []Value
	pins    map[*Pin]struct{}
	// built holds what a host built for its next call, until that call returns.
	built []Value
	// frees makes the owner free unreachable slots. liveAfter is its slot count
	// after the last free, and epoch counts its frees.
	frees     bool
	liveAfter int
	epoch     uint64
	// bufLive is the bytes of str buffer the owner holds, and bufAfter what it
	// held after the last free.
	bufLive  atomic.Int64
	bufAfter int64
	// holders and consts are roots outside any VM: values in a host's Go fields,
	// and the constants of compiled chunks. constObjs keeps consts free of repeats.
	holders   map[*holder]struct{}
	consts    []Value
	constObjs map[any]struct{}
	// mark is the marker every free of the owner reuses.
	mark *marker
}

func newCollectState() *collectState {
	return &collectState{threshold: gcMinThreshold}
}

// sweepState returns vm's registry, made on first use for a VM with no owner.
func (vm *VM) sweepState() *collectState {
	if vm.collect == nil {
		vm.collect = newCollectState()
	}
	return vm.collect
}

// markRunning records vm as inside Exec until Exec pops it.
func (vm *VM) markRunning() {
	st := vm.sweepState()
	st.running = append(st.running, vm)
	if vm.icacheEpoch != st.epoch {
		vm.dropInvokeCache()
	}
}

// unmarkRunning pops vm, the innermost running VM.
func (vm *VM) unmarkRunning() {
	st := vm.collect
	st.running[len(st.running)-1] = nil
	st.running = st.running[:len(st.running)-1]
}

// markRoots marks what the running VMs and the host can still reach.
func (st *collectState) markRoots(m *marker) {
	for _, vm := range st.running {
		m.markVM(vm)
	}
	for env := range st.envs {
		m.markEnv(env)
	}
	for _, v := range st.results {
		m.mark(v)
	}
	for _, v := range st.built {
		m.mark(v)
	}
	for pin := range st.pins {
		m.mark(pin.value)
	}
	for h := range st.holders {
		h.each(m.mark)
	}
	m.stack = append(m.stack, st.consts...)
	m.drain()
}

// trackCollectable records an instance whose type declares a `collect()` method, so
// CollectUnreachable can find it later. Instances without one are not tracked:
// nothing would ever be called on them, and the registry is walked per collection.
func (vm *VM) trackCollectable(inst *objectInst) {
	if inst == nil || inst.Def == nil {
		return
	}
	for _, m := range inst.Def.Methods {
		if m.Name == "collect" {
			st := vm.sweepState()
			st.collectables = append(st.collectables, inst)
			return
		}
	}
}

// maybeCollect sweeps once the registry outgrows its threshold, so a program
// that never calls `gc\collect()` does not keep every collectable. The caller
// makes the new instance reachable first, or this sweep collects it.
func (vm *VM) maybeCollect() error {
	if st := vm.sweepState(); len(st.collectables) < st.threshold {
		return nil
	}
	_, err := vm.CollectUnreachable()
	return err
}

// CollectUnreachable calls `collect()` on every tracked instance the program
// cannot reach, and returns how many it called. It sweeps the registry, not
// the heap, so the cost follows the number of collectables. A collected
// instance leaves the registry, so its collect() runs at most once.
func (vm *VM) CollectUnreachable() (int, error) {
	st := vm.sweepState()
	// A collector may allocate a collectable or call gc\collect(). A nested
	// sweep would collect an instance twice, and the enclosing one already
	// covers everything unreachable.
	if st.sweeping || len(st.collectables) == 0 {
		return 0, nil
	}
	st.sweeping = true
	defer func() { st.sweeping = false }()
	m := &marker{live: map[*objectInst]bool{}, seen: map[any]bool{}}
	// A running VM's frames are roots even when no operand stack holds its fiber
	// handle: an inline `resume &work()` never binds one.
	m.markVM(vm)
	st.markRoots(m)

	// A collector may append to the registry. Those entries are this sweep's
	// output, so the loop ranges a snapshot and grown returns what arrived.
	snapshot := st.collectables
	grown := func() []*objectInst { return st.collectables[len(snapshot):] }

	var kept []*objectInst
	var collected int
	for i, inst := range snapshot {
		if m.live[inst] {
			kept = append(kept, inst)
			continue
		}
		if err := vm.callCollector(inst); err != nil {
			// A collector that failed stays tracked, or a later sweep would hide
			// the failure. snapshot[i:] is the tail this sweep did not visit.
			st.collectables = append(append(kept, snapshot[i:]...), grown()...)
			return collected, err
		}
		collected++
	}
	st.collectables = append(kept, grown()...)
	// Doubling keeps a program holding N collectables to O(log N) sweeps. Both
	// the automatic and the explicit sweep reach this line; the early returns
	// swept nothing.
	st.threshold = max(gcMinThreshold, 2*len(st.collectables))
	return collected, nil
}

// callCollector invokes an instance's `collect()` method.
func (vm *VM) callCollector(inst *objectInst) error {
	for _, m := range inst.Def.Methods {
		if m.Name != "collect" {
			continue
		}
		if m.Fn == nil {
			return nil
		}
		// Bound to this receiver: a collector reads `this`, and the entry in the
		// vtable is the unbound definition shared by every instance.
		fn := *m.Fn
		fn.This = heapValue(tagObject, inst)
		// A fresh VM: re-entering vm mid-execution walks off its frames. It is
		// made on vm's context, so what the collector allocates joins this registry.
		callVM := NewVM(vm.ctx)
		if err := callVM.Call(heapValue(tagFun, &fn), nil); err != nil {
			return err
		}
		_, err := callVM.Exec()
		return err
	}
	return nil
}

// marker is one sweep's mark: the instances found live, what was already
// walked, and the values still to walk.
type marker struct {
	// live is nil for a mark that only frees slots: nothing reads it then.
	live map[*objectInst]bool
	// seen holds what has no slot: scopes, interpreters and instances named by
	// pointer. slots holds every value walked.
	seen  map[any]bool
	slots slotMarks
	// byPointer says markObject put an instance in seen, so a sweep reads both.
	byPointer bool
	stack     []Value
}

// reset empties m for another mark and keeps what it allocated.
func (m *marker) reset() {
	clear(m.seen)
	m.slots.reset()
	m.byPointer = false
	m.stack = m.stack[:0]
}

// mark records every instance v reaches.
func (m *marker) mark(v Value) {
	m.stack = pushOwnable(m.stack, v)
	m.drain()
}

// markVM records every instance a VM's stack and frames reach.
func (m *marker) markVM(vm *VM) {
	m.stack = appendVMEdges(m.stack, vm, m.seen)
	m.drain()
}

// markEnv records every instance an environment chain reaches.
func (m *marker) markEnv(env *Env) {
	m.stack = appendEnvEdges(m.stack, env, m.seen)
	m.drain()
}

func (m *marker) drain() {
	for len(m.stack) > 0 {
		v := m.stack[len(m.stack)-1]
		m.stack = m.stack[:len(m.stack)-1]
		if !m.firstSlot(v) {
			continue
		}
		obj := edgeHolder(v)
		if m.live != nil {
			if inst, ok := obj.(*objectInst); ok {
				m.live[inst] = true
			}
		}
		m.stack = appendEdges(m.stack, obj, m.seen)
	}
}

// edgeHolder returns the object behind a value that can hold other values, or
// nil. Every tag is listed, so a new kind has to say which it is.
func edgeHolder(v Value) any {
	switch v.tag() {
	case tagDirect:
		return v.asDirect()
	case tagObject:
		return v.asObject()
	case tagList:
		return v.asList()
	case tagMap:
		return v.asMap()
	case tagFun:
		return v.asFun()
	case tagObjectDef:
		return v.asObjectDef()
	case tagEnumDef:
		return v.asEnumDef()
	case tagEnumVal:
		return v.asEnumVal()
	case tagIterState:
		return v.asIterState()
	case tagFib:
		return v.asFib()
	case tagCell:
		return v.asCell()
	case tagNull, tagBool, tagInt, tagFloat, tagStr, tagRange, tagPat, tagType, tagUD, tagObjDecl,
		tagInt64, tagUint64, tagSmall, tagBoxInt64, tagBoxUint64:
		return nil
	}
	return nil
}

// firstVisit records p in seen and reports whether it was new. A nil seen
// records nothing, so every visit is a first one.
func firstVisit(seen map[any]bool, p any) bool {
	if seen == nil {
		return true
	}
	if seen[p] {
		return false
	}
	seen[p] = true
	return true
}

// optimization: push only what an owner can hold; the rest is dropped anyway.
// measured: BenchmarkClaimIntList -17% sec/op (benchstat, n=10).
// trade-off: a tag check per value instead of one bulk append.
// assumes: every walk drops whatever ownable rejects.
func pushOwnable(stack []Value, vals ...Value) []Value {
	for _, v := range vals {
		if ownable(v) {
			stack = append(stack, v)
		}
	}
	return stack
}

// appendEdges pushes every value obj holds: the one edge list for mark and claim.
// A non-nil seen also follows scopes, each once: an instance's type and any
// declaring environment. A claim passes nil: another session may own a scope.
func appendEdges(stack []Value, obj any, seen map[any]bool) []Value {
	switch obj := obj.(type) {
	case *directObj:
		return pushOwnable(stack, obj.captures...)
	case *listObj:
		return pushOwnable(stack, obj.Items...)
	case *mapObj:
		// A key may itself be an object.
		return pushOwnable(pushOwnable(stack, obj.Vals...), obj.keyVals...)
	case *funObj:
		return appendFunEdges(stack, obj, seen)
	case *objectInst:
		stack = pushOwnable(stack, obj.Fields...)
		if obj.nativePayload != nil {
			stack = pushOwnable(stack, obj.nativePayload.value)
		}
		if seen != nil && obj.Def != nil && firstVisit(seen, obj.Def) {
			stack = appendDefEdges(stack, obj.Def, seen)
		}
		return stack
	case *objectDefObj:
		return appendDefEdges(stack, obj, seen)
	case *enumDefObj:
		return pushOwnable(pushOwnable(stack, obj.Values...), obj.vals...)
	case *enumValObj:
		return pushOwnable(stack, obj.Val)
	case *cellObj:
		return pushOwnable(stack, obj.v)
	case *iterStateObj:
		return appendIterEdges(stack, obj, seen)
	case *fibObj:
		return appendFibEdges(stack, obj, seen)
	}
	return stack
}

func appendFunEdges(stack []Value, fo *funObj, seen map[any]bool) []Value {
	stack = pushOwnable(stack, fo.Upvals...)
	stack = pushOwnable(stack, fo.This)
	if seen != nil {
		stack = appendEnvEdges(stack, fo.Env, seen)
	}
	return stack
}

func appendDefEdges(stack []Value, def *objectDefObj, seen map[any]bool) []Value {
	for i := range def.StaticFields {
		stack = pushOwnable(stack, def.StaticFields[i].Val)
	}
	if seen == nil {
		return stack
	}
	for _, methods := range [2][]methodEntry{def.Methods, def.Statics} {
		for _, entry := range methods {
			if entry.Fn != nil && firstVisit(seen, entry.Fn) {
				stack = appendFunEdges(stack, entry.Fn, seen)
			}
		}
	}
	return appendEnvEdges(stack, def.Env, seen)
}

// appendIterEdges pushes what a loop still holds. While a foreach runs, its
// collection may be reachable only from here.
func appendIterEdges(stack []Value, is *iterStateObj, seen map[any]bool) []Value {
	if is == nil {
		return stack
	}
	if is.list != nil {
		stack = pushOwnable(stack, is.list.Items...)
	}
	if is.mapObj != nil {
		stack = pushOwnable(pushOwnable(stack, is.mapObj.Vals...), is.mapObj.keyVals...)
	}
	stack = pushOwnable(stack, is.enumCases...)
	if is.fib != nil && (seen == nil || firstVisit(seen, is.fib)) {
		stack = appendFibEdges(stack, is.fib, seen)
	}
	return stack
}

// appendFibEdges pushes a fiber's cached result or throw and what its own VM holds. The
// program can still resume a suspended fiber, so its locals are live.
func appendFibEdges(stack []Value, fb *fibObj, seen map[any]bool) []Value {
	if fb == nil {
		return stack
	}
	stack = pushOwnable(stack, fb.returnVal)
	if thrown, ok := ThrownValue(fb.err); ok {
		stack = pushOwnable(stack, thrown)
	}
	return appendVMEdges(stack, fb.vm, seen)
}

// appendVMEdges pushes a VM's operand stack and every frame's receiver and
// upvalues, plus each frame's environment when scopes are followed.
func appendVMEdges(stack []Value, vm *VM, seen map[any]bool) []Value {
	if vm == nil || !firstVisit(seen, vm) {
		return stack
	}
	stack = pushOwnable(stack, vm.stack...)
	stack = pushOwnable(stack, vm.scratch...)
	for _, span := range vm.spans {
		stack = pushOwnable(stack, span...)
	}
	// A pooled iterator outlives its loop and is reused by the next one.
	for i := range vm.iterPool {
		stack = pushOwnable(stack, vm.iterPool[i].val)
	}
	for i := range vm.frames {
		fr := &vm.frames[i]
		stack = pushOwnable(stack, fr.this)
		if fr.fun != nil {
			stack = pushOwnable(stack, fr.fun.Upvals...)
		}
		if seen != nil {
			stack = appendEnvEdges(stack, fr.env, seen)
		}
	}
	return stack
}

// appendEnvEdges pushes what an environment chain holds, each scope once.
func appendEnvEdges(stack []Value, env *Env, seen map[any]bool) []Value {
	for e := env; e != nil && firstVisit(seen, e); e = e.parent {
		stack = pushOwnable(stack, e.slots...)
	}
	return stack
}
