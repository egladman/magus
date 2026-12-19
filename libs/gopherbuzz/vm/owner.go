package vm

import "context"

// Owner is the set of heap-table slots one holder releases together. A slot
// belongs to the first owner that allocates or claims it, and a Value stays
// valid until its owner releases it. A session whose values others read must
// not close. An interned string has no owner. Only the default representation
// has a table. A nil *Owner claims nothing.
type Owner struct {
	slots []uint64 // guarded by gHeapMu
	// collect is made on first use. Only the goroutine running the owner's
	// session touches it.
	collect *collectState
}

// sweepState returns the registry and roots every VM of the owner shares.
func (o *Owner) sweepState() *collectState {
	if o.collect == nil {
		o.collect = newCollectState()
	}
	return o.collect
}

// RootEnv keeps env's globals reachable in every sweep until UnrootEnv. A
// session roots its environment, since no call's frames hold it between calls.
func (o *Owner) RootEnv(env *Env) {
	if o == nil {
		return
	}
	st := o.sweepState()
	if st.envs == nil {
		st.envs = map[*Env]struct{}{}
	}
	st.envs[env] = struct{}{}
}

// UnrootEnv drops env from the roots, for a session that closes before its owner.
func (o *Owner) UnrootEnv(env *Env) {
	if o != nil {
		delete(o.sweepState().envs, env)
	}
}

// HoldResult keeps a call's result reachable for whoever made the call on ctx.
// A native keeps it until the native returns. The host keeps it until its next
// call returns, or under WithBuiltResults until an ordinary call returns. A ctx
// naming no running VM may come from a native, so every running VM keeps it.
func (o *Owner) HoldResult(ctx context.Context, v Value) {
	if o == nil {
		return
	}
	if caller := o.innermost(ctx); caller != nil {
		caller.hold(v)
		return
	}
	st := o.sweepState()
	for _, running := range st.running {
		running.hold(v)
	}
	if len(st.running) == 0 {
		if buildsResults(ctx) {
			st.built = pushOwnable(st.built, v)
			return
		}
		clear(st.built)
		st.built = st.built[:0]
	}
	depth := min(len(st.running), len(st.results))
	st.results = append(st.results[:depth], v)
}

// Pin is a host's hold on a value it keeps across calls.
type Pin struct {
	state *collectState
	value Value
}

// Pin keeps v, and everything reachable from it, a root until the pin is
// released. A host holding a value in a Go variable across calls needs one: no
// VM's stack names the value between calls.
func (o *Owner) Pin(v Value) *Pin {
	if o == nil {
		return &Pin{value: v}
	}
	st := o.sweepState()
	if st.pins == nil {
		st.pins = map[*Pin]struct{}{}
	}
	pin := &Pin{state: st, value: v}
	st.pins[pin] = struct{}{}
	return pin
}

// Value returns the pinned value.
func (p *Pin) Value() Value { return p.value }

// Release ends the hold. Releasing twice is harmless.
func (p *Pin) Release() {
	if p.state != nil {
		delete(p.state.pins, p)
	}
}

// Claim takes each of vals and everything reachable from it that no owner
// holds yet, stopping at any slot already held.
func (o *Owner) Claim(vals ...Value) {
	if o != nil {
		heapClaim(o, vals)
	}
}

// Release frees every slot the owner holds and forgets them, after first taking
// every unowned slot reachable from roots. Claim stops at a held slot, so a
// value a host stored into a claimed container past the owner's notice (a
// method merged into a module table, an enum set on a namespace) is found only
// by this deeper walk, which looks through the owner's own slots; Session.Close
// passes its globals and native modules. Slots another owner holds still bound
// it. A second pass would take what a reused slot now holds, so Session releases once. Any Value into a released slot is dangling:
// reading it panics, even once another object reuses the slot.
func (o *Owner) Release(roots ...Value) {
	if o != nil {
		heapRelease(o, roots)
	}
}

// PoisonsFreedSlots reports a build that never hands a freed slot out again, so
// its table grows with every free. It is true under the race detector.
const PoisonsFreedSlots = poisonReleased

// ownable reports whether v is a heap Value a walk must visit. An interned str
// passes here and is turned away at its slot, where the walk can tell.
func ownable(v Value) bool { return v.tag() >= tagStr }

// SetOwner makes o the owner of everything vm allocates or adopts from here on.
// Child VMs (fibers, callbacks) inherit it from the VM on their context.
func (vm *VM) SetOwner(o *Owner) {
	vm.owner = o
	if o != nil {
		vm.collect = o.sweepState()
	}
}

// adopt takes a value a host callable returned into vm. Host code builds values
// with the package-level constructors, which have no owner to charge, so the
// boundary where the value enters the VM is where it acquires one.
func (vm *VM) adopt(v Value) {
	if ownable(v) {
		vm.owner.Claim(v)
	}
}
