package vm

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fillRegistry puts n placeholder entries in vm's registry, enough to arm the
// automatic sweep.
func fillRegistry(vm *VM, n int) {
	// A "collect" entry with a nil Fn is callCollector's no-op, so a sweep can run
	// over these without any of them executing Buzz.
	def := &objectDefObj{Methods: []methodEntry{{Name: "collect"}}}
	for i := 0; i < n; i++ {
		vm.sweepState().collectables = append(vm.sweepState().collectables, &objectInst{Def: def})
	}
}

// A declined sweep returns (0, nil), the same as a sweep that found nothing.
// A collector that allocates reaches maybeCollect while the enclosing sweep
// runs. Doubling the threshold then would count instances about to be dropped.
func TestMaybeCollectLeavesTheThresholdAloneWhenTheSweepIsDeclined(t *testing.T) {
	vm := NewVM(context.Background())
	fillRegistry(vm, gcMinThreshold)
	vm.sweepState().sweeping = true // an enclosing sweep is mid-flight

	before := vm.sweepState().threshold
	require.NoError(t, vm.maybeCollect())
	assert.Equal(t, before, vm.sweepState().threshold,
		"a declined sweep collected nothing, so the threshold has no new live count to double")
	assert.Len(t, vm.sweepState().collectables, gcMinThreshold, "and it must not have dropped anything")
}

// When a sweep does run, the threshold moves. Otherwise a program holding N
// collectables sweeps on every allocation past the minimum.
func TestMaybeCollectRaisesTheThresholdAfterARealSweep(t *testing.T) {
	vm := NewVM(context.Background())
	fillRegistry(vm, gcMinThreshold)

	require.NoError(t, vm.maybeCollect())
	assert.Equal(t, gcMinThreshold, vm.sweepState().threshold,
		"nothing survived, so the threshold returns to its floor")

	// Now with survivors: everything stays live, so the next sweep is deferred until
	// the registry has roughly doubled.
	vm.sweepState().collectables = nil
	vm.sweepState().threshold = gcMinThreshold
	fillRegistry(vm, gcMinThreshold)
	live := make([]Value, 0, gcMinThreshold)
	for _, inst := range vm.sweepState().collectables {
		live = append(live, heapValue(tagObject, inst))
	}
	vm.stack = append(vm.stack, live...)

	require.NoError(t, vm.maybeCollect())
	assert.Equal(t, 2*gcMinThreshold, vm.sweepState().threshold,
		"every entry survived, so the threshold doubles off the live count")
	assert.Len(t, vm.sweepState().collectables, gcMinThreshold, "and every entry is still tracked")
}

// The recompute lives in CollectUnreachable, so an explicit gc\collect() that
// empties the registry lowers a threshold an automatic sweep had raised.
func TestExplicitCollectLowersTheThreshold(t *testing.T) {
	vm := NewVM(context.Background())
	vm.sweepState().threshold = 8192 // as a previous automatic sweep over a large live set left it
	fillRegistry(vm, 8)              // far below it, so maybeCollect would not fire

	n, err := vm.CollectUnreachable()
	require.NoError(t, err)
	assert.Equal(t, 8, n, "all eight were unreachable")
	assert.Equal(t, gcMinThreshold, vm.sweepState().threshold,
		"the registry is empty now, so the threshold returns to its floor")
}

// TestCollectUnreachableDeclinesWhileSweeping pins the guard itself. Re-entering
// would walk a registry the enclosing sweep is midway through and call collect() a
// second time on an instance already collected.
func TestCollectUnreachableDeclinesWhileSweeping(t *testing.T) {
	vm := NewVM(context.Background())
	fillRegistry(vm, 4)
	vm.sweepState().sweeping = true

	n, err := vm.CollectUnreachable()
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Len(t, vm.sweepState().collectables, 4, "the enclosing sweep still owns these")
}

// A collector runs on the sweeping VM's Go stack, so it counts against its depth.
func TestACollectorPastTheCapFailsWithTheSentinel(t *testing.T) {
	vm := NewVM(context.Background())
	vm.depth = maxFrames
	collect := &funObj{Chunk: &Chunk{}}
	inst := &objectInst{Def: &objectDefObj{Methods: []methodEntry{{Name: "collect", Fn: collect}}}}
	require.ErrorIs(t, vm.callCollector(inst), ErrStackOverflow)
}

// TestAFiberTreeSharesOneRegistry covers the registry a fiber tree shares.
func TestAFiberTreeSharesOneRegistry(t *testing.T) {
	root := NewVM(context.Background())
	fiber := newFiberVM(root)
	nested := newFiberVM(fiber)

	assert.Same(t, root.collect, fiber.collect)
	assert.Same(t, root.collect, nested.collect, "however deep the fiber nesting")

	inst := &objectInst{Def: &objectDefObj{Methods: []methodEntry{{Name: "collect"}}}}
	nested.trackCollectable(inst)
	assert.Len(t, root.collect.collectables, 1, "tracked through any VM in the tree")
}

// VMs under one owner share its registry, so an instance is still tracked
// after the VM that made it is gone.
func TestVMsOfOneOwnerShareItsRegistry(t *testing.T) {
	owner := &Owner{}
	first, second := NewVM(context.Background()), NewVM(context.Background())
	first.SetOwner(owner)
	second.SetOwner(owner)

	fillRegistry(first, 1)

	assert.Len(t, second.collect.collectables, 1)
}

// A sweep keeps what the host holds between calls: a rooted environment, the
// last result and a pin. Nothing on any VM's stack names them.
func TestASweepKeepsWhatTheHostHolds(t *testing.T) {
	owner := &Owner{}
	vm := NewVM(context.Background())
	vm.SetOwner(owner)
	fillRegistry(vm, 4)
	held := vm.sweepState().collectables
	env := NewEnv()
	env.Define("global", heapValue(tagObject, held[0]))
	owner.RootEnv(env)
	owner.HoldResult(context.Background(), heapValue(tagObject, held[1]))
	pin := owner.Pin(heapValue(tagObject, held[2]))

	n, err := vm.CollectUnreachable()
	require.NoError(t, err)
	assert.Equal(t, 1, n, "only the instance nothing holds is collected")

	owner.UnrootEnv(env)
	owner.HoldResult(context.Background(), Null)
	pin.Release()
	n, err = vm.CollectUnreachable()
	require.NoError(t, err)
	assert.Equal(t, 3, n, "each is collected once the host lets go")
}

// A VM inside Exec stays a root for a sweep another VM of the owner asks for.
// A host callable that calls back into Buzz makes that pair.
func TestASweepMarksEveryRunningVM(t *testing.T) {
	owner := &Owner{}
	outer, inner := NewVM(context.Background()), NewVM(context.Background())
	outer.SetOwner(owner)
	inner.SetOwner(owner)
	fillRegistry(outer, 1)
	outer.stack = append(outer.stack, heapValue(tagObject, outer.collect.collectables[0]))
	outer.collect.running = append(outer.collect.running, outer)

	n, err := inner.CollectUnreachable()
	require.NoError(t, err)
	assert.Zero(t, n, "the outer call still holds the instance")
}

// A sweep keeps an instance held only through a type's static field, an enum
// case's value, a function's defining scope, or its holder's own type.
func TestASweepFollowsEveryEdgeAValueHolds(t *testing.T) {
	vm := NewVM(context.Background())
	fillRegistry(vm, 6)
	held := vm.sweepState().collectables
	inst := func(i int) Value { return heapValue(tagObject, held[i]) }
	scope, typeScope := NewEnv(), NewEnv()
	scope.Define("kept", inst(2))
	typeScope.Define("kept", inst(3))
	method := &funObj{Upvals: []Value{inst(4)}}
	typed := &objectInst{Def: &objectDefObj{Env: typeScope, Methods: []methodEntry{{Name: "m", Fn: method}}}}
	vm.stack = append(vm.stack,
		heapValue(tagObjectDef, &objectDefObj{StaticFields: []staticFieldEntry{{Name: "s", Val: inst(0)}}}),
		heapValue(tagEnumVal, &enumValObj{Val: inst(1)}),
		heapValue(tagFun, &funObj{Env: scope}),
		heapValue(tagObject, typed),
	)

	n, err := vm.CollectUnreachable()
	require.NoError(t, err)
	assert.Equal(t, 1, n, "only the instance nothing reaches is collected")
}
