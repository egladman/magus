//go:build !buzz_safe && !buzz_unsafe

package vm

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ownedList allocates an empty list in a slot o holds.
func ownedList(o *Owner) Value {
	return encodeHeap(tagList, gHeapAlloc(&listObj{}, o))
}

func TestFreeKeepsAStrTheInterpreterReaches(t *testing.T) {
	owner := NewCollectingOwner()
	vm := NewVM(context.Background())
	vm.SetOwner(owner)
	onStack := vm.newString("held on the stack")
	inList := vm.newString("held in a list")
	dropped := vm.newString("held by nothing")
	list := encodeHeap(tagList, gHeapAlloc(&listObj{Items: []Value{inList}}, owner))
	vm.stack = append(vm.stack, onStack, list)

	owner.free(vm)
	assert.True(t, freed(dropped), "a str nothing reaches is freed")
	require.False(t, freed(onStack), "the str on the stack was freed")
	require.False(t, freed(inList), "the str a live list holds was freed")
	assert.Equal(t, "held in a list", inList.AsString())
}

func TestFreeTakesAHostMadeStrAndLeavesAnInternedOne(t *testing.T) {
	owner := NewCollectingOwner()
	made := StringValue("made by a host")
	kept := InternedString("kept by a host")
	owner.Claim(ListValue([]Value{made, kept}))

	owner.free(nil)
	assert.True(t, freed(made), "a claimed host str goes with the list that held it")
	assert.False(t, freed(kept), "an interned str is no session's to free")
	assert.Equal(t, "kept by a host", kept.AsString())
}

// fillToFloor makes a collection due by giving o a floor's worth of garbage.
func fillToFloor(o *Owner) {
	for range CollectFloor {
		ownedList(o)
	}
}

func TestFreeKeepsWhatAnInterpreterOrTheHostReaches(t *testing.T) {
	owner := NewCollectingOwner()
	vm := NewVM(context.Background())
	vm.SetOwner(owner)
	onStack, global, result := ownedList(owner), ownedList(owner), ownedList(owner)
	pinned, constant, held := ownedList(owner), ownedList(owner), ownedList(owner)
	dropped := ownedList(owner)
	vm.stack = append(vm.stack, onStack)
	env := NewEnv()
	env.Define("global", global)
	owner.RootEnv(env)
	owner.HoldResult(context.Background(), result)
	pin := owner.Pin(pinned)
	owner.RootConstants(constant)
	remove := owner.Roots(func(mark func(Value)) { mark(held) })

	owner.free(vm)
	assert.True(t, freed(dropped), "a value nothing reaches is freed")
	for name, v := range map[string]Value{
		"stack": onStack, "environment": global, "last result": result,
		"pin": pinned, "constants": constant, "host roots": held,
	} {
		assert.False(t, freed(v), "the value the %s held was freed", name)
	}

	pin.Release()
	remove()
	owner.free(vm)
	assert.True(t, freed(pinned), "a released pin lets its value go")
	assert.True(t, freed(held), "a removed root source lets its values go")
	assert.False(t, freed(constant), "a constant stays for the owner's life")
}

// A free touches only its owner's slots, though the mark walks through others.
func TestFreeLeavesAnotherOwnersAndUnownedSlots(t *testing.T) {
	owner, other := NewCollectingOwner(), new(Owner)
	theirs, unowned := ownedList(other), ListValue(nil)

	owner.free(nil)
	assert.False(t, freed(theirs), "another owner's slot was freed")
	assert.False(t, freed(unowned), "a slot nobody owns was freed")
	other.Release()
}

// collect() reads its receiver, so an instance and what it holds outlive every
// free until the registry sweep has called it.
func TestFreeKeepsAnInstanceUntilItsCollectorRuns(t *testing.T) {
	owner := NewCollectingOwner()
	vm := NewVM(context.Background())
	vm.SetOwner(owner)
	child := ownedList(owner)
	inst := &objectInst{
		Def:    &objectDefObj{Methods: []methodEntry{{Name: "collect"}}},
		Fields: []Value{child},
	}
	handle := encodeHeap(tagObject, gHeapAlloc(inst, owner))
	vm.trackCollectable(inst)

	owner.free(vm)
	assert.False(t, freed(handle), "an uncollected instance was freed")
	assert.False(t, freed(child), "what an uncollected instance holds was freed")

	n, err := vm.CollectUnreachable()
	require.NoError(t, err)
	require.Equal(t, 1, n)
	owner.free(vm)
	assert.True(t, freed(handle), "a collected instance is freed")
	assert.True(t, freed(child))
}

func TestFreeAtTickWaitsForItsFloorAndForCollectors(t *testing.T) {
	if collectEager {
		t.Skip("collecting at every instruction collects before the floor")
	}
	owner := NewCollectingOwner()
	vm := NewVM(context.Background())
	vm.SetOwner(owner)
	dropped := ownedList(owner)
	vm.collect.running = []*VM{vm}

	vm.freeAtTick()
	assert.False(t, freed(dropped), "a collection ran below its floor")

	fillToFloor(owner)
	vm.collect.sweeping = true
	deferred := ReadCollectStats().Deferred
	vm.freeAtTick()
	assert.False(t, freed(dropped), "a collection ran while collect() callbacks ran")
	assert.Greater(t, ReadCollectStats().Deferred, deferred, "the deferral is counted")

	vm.collect.sweeping = false
	collections := ReadCollectStats().Collections
	vm.freeAtTick()
	assert.True(t, freed(dropped), "a due collection frees at the tick")
	assert.Greater(t, ReadCollectStats().Collections, collections)
}

// A native sits between two running interpreters. The inner one collects, and
// what the native holds in the outer one's scratch roots stays.
func TestFreeAtTickKeepsWhatAnOuterNativeHolds(t *testing.T) {
	owner := NewCollectingOwner()
	outer, inner := NewVM(context.Background()), NewVM(context.Background())
	outer.SetOwner(owner)
	inner.SetOwner(owner)
	onStack, held, inSpan := ownedList(owner), ownedList(owner), ownedList(owner)
	written, dropped := ownedList(owner), ownedList(owner)
	outer.stack = append(outer.stack, onStack)
	outer.hold(held)
	span := []Value{inSpan, Null}
	outer.holdSpan(span)
	span[1] = written
	outer.icache = []icacheEntry{{recv: onStack}}
	fillToFloor(owner)
	inner.collect.running = []*VM{outer, inner}

	inner.freeAtTick()
	assert.True(t, freed(dropped), "two running interpreters put the collection off")
	for name, v := range map[string]Value{
		"stack": onStack, "scratch roots": held, "span": inSpan, "span, written later": written,
	} {
		assert.False(t, freed(v), "the value the outer interpreter's %s held was freed", name)
	}
	assert.Equal(t, icacheEntry{}, outer.icache[0], "the outer interpreter kept a cached call target")

	outer.dropScratch()
	fillToFloor(owner)
	inner.freeAtTick()
	assert.True(t, freed(held), "a returned native's scratch roots still held a value")
	assert.True(t, freed(written))
}

func TestANativesReturnDropsItsScratchRoots(t *testing.T) {
	owner := NewCollectingOwner()
	vm := NewVM(context.Background())
	vm.SetOwner(owner)
	native := newDirect("holds", func(context.Context, []Value) (Value, error) {
		vm.hold(ownedList(owner))
		vm.holdSpan([]Value{ownedList(owner)})
		return Null, nil
	})

	_, err := vm.interceptCall(native, nil)
	require.NoError(t, err)
	assert.Empty(t, vm.scratch)
	assert.Empty(t, vm.spans)
}

// A native that calls back into the session keeps every result until it
// returns. The host keeps only its last one.
func TestHoldResultKeepsEveryResultOfARunningNative(t *testing.T) {
	owner := NewCollectingOwner()
	vm := NewVM(context.Background())
	vm.SetOwner(owner)
	first, second := ownedList(owner), ownedList(owner)
	fromHost, replaced := ownedList(owner), ownedList(owner)
	vm.collect.running = []*VM{vm}

	owner.HoldResult(vm.ctx, first)
	owner.HoldResult(vm.ctx, second)
	owner.HoldArgs(vm.ctx, fromHost)
	owner.free(vm)
	assert.False(t, freed(first), "a native's earlier result was freed")
	assert.False(t, freed(second))
	assert.False(t, freed(fromHost), "an argument a native passed was freed")

	vm.dropScratch()
	vm.collect.running = nil
	owner.HoldResult(vm.ctx, replaced)
	owner.HoldResult(vm.ctx, fromHost)
	owner.HoldArgs(context.Background(), first)
	owner.free(nil)
	assert.True(t, freed(replaced), "the host's earlier result stayed held")
	assert.True(t, freed(first), "a host call's argument stayed held")
	assert.False(t, freed(fromHost), "the host's last result was freed")
}

// A host that builds a call's arguments with calls of its own keeps each of
// them until the call that takes them returns.
func TestHoldResultKeepsWhatAHostBuiltUntilAnOrdinaryCallReturns(t *testing.T) {
	owner := NewCollectingOwner()
	vm := NewVM(context.Background())
	vm.SetOwner(owner)
	first, second := ownedList(owner), ownedList(owner)
	building := WithBuiltResults(context.Background())

	owner.HoldResult(building, first)
	owner.HoldResult(building, second)
	owner.free(nil)
	assert.False(t, freed(first), "an argument was freed while the host built the next")
	assert.False(t, freed(second))

	answer := ownedList(owner)
	owner.HoldResult(context.Background(), answer)
	owner.free(nil)
	assert.True(t, freed(first), "a built argument stayed held after its call returned")
	assert.True(t, freed(second))
	assert.False(t, freed(answer))
}

// A native may call back on a context it kept from before its call, which
// names no VM. Its results and arguments stay held until it returns.
func TestHoldResultOnAContextWithNoVMIsKeptByEveryRunningVM(t *testing.T) {
	owner := NewCollectingOwner()
	vm := NewVM(context.Background())
	vm.SetOwner(owner)
	first, second, passed := ownedList(owner), ownedList(owner), ownedList(owner)
	vm.collect.running = []*VM{vm}

	owner.HoldResult(context.Background(), first)
	owner.HoldResult(context.Background(), second)
	owner.HoldArgs(context.Background(), passed)
	owner.free(vm)
	assert.False(t, freed(first), "an earlier result was freed while its native ran")
	assert.False(t, freed(second))
	assert.False(t, freed(passed), "an argument was freed while its native ran")

	vm.dropScratch()
	vm.collect.running = nil
	owner.HoldResult(context.Background(), second)
	owner.free(nil)
	assert.True(t, freed(first), "a result stayed held after its native returned")
	assert.True(t, freed(passed))
}

// A call returns to a native of a running interpreter as often as to the host.
func TestFreeIfDueFreesAsACallReturnsToANative(t *testing.T) {
	if collectEager {
		t.Skip("collecting at every instruction collects before the floor")
	}
	owner := NewCollectingOwner()
	vm := NewVM(context.Background())
	vm.SetOwner(owner)
	onStack, dropped := ownedList(owner), ownedList(owner)
	vm.stack = append(vm.stack, onStack)
	vm.collect.running = []*VM{vm}

	owner.FreeIfDue()
	assert.False(t, freed(dropped), "a collection ran below its floor")

	fillToFloor(owner)
	owner.FreeIfDue()
	assert.True(t, freed(dropped), "a due collection waited for the outermost call")
	assert.False(t, freed(onStack), "the running interpreter's stack was freed")
}

// An owner that did not ask to collect frees nothing before its release.
func TestAnOwnerFreesNothingUnlessItCollects(t *testing.T) {
	if collectEager {
		t.Skip("collecting at every instruction makes every owner collect")
	}
	owner := new(Owner)
	dropped := ownedList(owner)
	fillToFloor(owner)

	owner.FreeIfDue()
	assert.False(t, freed(dropped))
	owner.Release()
}

// A cached call target names its receiver by slot. Another interpreter of the
// owner drops its own cache the next time it runs.
func TestAFreeDropsEveryInvokeCache(t *testing.T) {
	owner := NewCollectingOwner()
	vm := NewVM(context.Background())
	vm.SetOwner(owner)
	vm.icache = []icacheEntry{{recv: ownedList(owner)}}

	owner.free(nil)
	vm.markRunning()
	assert.Equal(t, icacheEntry{}, vm.icache[0])
}

func TestIntactRejectsAValueWhoseSlotWasReleased(t *testing.T) {
	var owner Owner
	v := ownedList(&owner)
	require.True(t, intact(v))

	owner.Release()
	assert.False(t, intact(v))
}

func TestAFreeIsDueOnceLongStrsHoldEnoughBytes(t *testing.T) {
	owner := NewCollectingOwner()
	vm := NewVM(context.Background())
	vm.SetOwner(owner)
	st := owner.collect
	require.False(t, st.freeDue(owner), "an empty owner has nothing to free")

	vm.startBuffer("", make([]byte, CollectBytes))
	require.True(t, st.freeDue(owner), "one slot holding CollectBytes makes a free due")

	owner.free(nil)
	assert.Zero(t, st.bufLive.Load(), "the freed str still counts its bytes")
	assert.False(t, st.freeDue(owner))
}

// BenchmarkCollectPinned frees 10000 dead strs under an owner that pins 10000
// five-field instances: a mark that keeps nearly all it walks.
func BenchmarkCollectPinned(b *testing.B) {
	owner := NewCollectingOwner()
	def := &objectDefObj{Name: "Row"}
	text := InternedString("pinned row text")
	rows := make([]Value, 10000)
	for i := range rows {
		inst := &objectInst{Def: def, Fields: []Value{text, IntValue(int64(i)), text, text, text}}
		rows[i] = encodeHeap(tagObject, gHeapAlloc(inst, owner))
	}
	pin := owner.Pin(encodeHeap(tagList, gHeapAlloc(&listObj{Items: rows}, owner)))
	defer pin.Release()
	b.ReportAllocs()
	for b.Loop() {
		for range 10000 {
			gHeapAlloc(&strObj{V: "dead"}, owner)
		}
		owner.free(nil)
	}
}
