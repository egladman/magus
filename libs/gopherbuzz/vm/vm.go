package vm

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
)

// maxFrames caps the call-stack depth to prevent runaway recursion from
// exhausting host memory. 1000 frames is generous for any real Buzz program.
const maxFrames = 1000

// ErrStackOverflow is the error a call raises past maxFrames frames. Frames
// count across every VM nested on one Go stack. A script catch binds its
// message as a str, whether the recursion was direct or ran through a host
// callable. Uncaught, it reaches the host, which tests it with errors.Is.
var ErrStackOverflow = fmt.Errorf("buzz: call stack overflow (limit %d)", maxFrames)

// yieldSignal is returned by OpYield to suspend the fiber's exec() call.
// resume() in stdlib.go catches this and saves the fiber's VM state implicitly
// (the VM IS the state — its frames+stack are left intact).
type yieldSignal struct{ value Value }

func (*yieldSignal) Error() string { return "buzz: fiber yield" }

// frame is a single activation record.
// optimization: frames are stored in a pre-allocated []frame (not []*frame) to
// eliminate one heap allocation per call. env is used only for globals and
// closures; local variables use stack slots [base..base+localCount).
// measured: BenchmarkFib allocs/op: 16M → ~0.
// trade-off: frame slice may grow; capacity is pre-set to 16.
// assumes: no concurrent access; one VM per goroutine.
type frame struct {
	chunk *Chunk
	ip    int
	env   *Env    // definition-time env for variable lookup (globals + closures)
	fun   *funObj // current closure (nil for top-level); for OpGetUpvalue/OpSetUpvalue
	base  int     // stack index where this frame's register window begins
	retSP int     // stack index to restore on return
	// this is the bound receiver for a method call (the object whose method this
	// frame is executing), or Null for a plain function / top-level. Read by
	// OpLoadThis. Set from fn.This in OpCall/call, replacing the old per-call
	// newEnv+define("this") — see the optimization note in OpCall.
	this Value
	// act numbers this activation once it accumulates a str, and is 0 until
	// then: see accumulate.
	act uint64
}

// catchEntry records a try/catch handler for structured error propagation.
type catchEntry struct {
	frameIdx int // index into vm.frames of the frame that contains the handler
	stackLen int // stack depth at OpTryBegin (restored on throw)
	catchIP  int // instruction pointer of the catch handler in that frame's chunk
}

// envNameEntry caches a resolved name→slot mapping for the VM's inline name cache.
type envNameEntry struct {
	env  *Env
	slot int32
}

// icacheEntry is one slot in the per-VM OpInvoke inline cache: the member a
// monomorphic method call site resolved last time, for an immutable-map receiver
// (NBody's math.sqrt(d2)) or a builtin one (a loop's xs.append(j)).
// The chunk pointer is part of the key because a different chunk re-using the
// same ip would name a different member — within one chunk an ip always names
// the same member, so (chunk, ip) pins the name and recv pins the receiver
// object. recv is the receiver Value itself (a heap index); identical bits ⇒ the
// same pinned heap object, so the compare needs no heap dereference.
//
// direct and callee are alternatives, never both: direct holds a builtin's
// callable, which OpInvoke runs without ever building a Value for it (see
// newDirect), and callee holds a member that had to be materialised.
type icacheEntry struct {
	chunk  *Chunk
	recv   Value
	callee Value
	direct *directObj
}

// mcacheEntry is one slot in the per-VM member-access inline cache.
// The verification key is (chunk, def): the cache is indexed by instruction ip
// alone, and different chunks reuse the same ip range, so an entry must name the
// chunk it was learned in. Two chunks can each have a member access at the same
// ip on the *same* object type but for *different* fields, and a def-only check
// would serve the other chunk's field index. With the chunk pinned, the def
// pointer then guards receiver polymorphism at that exact instruction, and idx
// is the correct field index without any string comparison.
// The zero value (def==nil) is a guaranteed miss since inst.Def is never nil.
type mcacheEntry struct {
	def   *objectDefObj
	chunk *Chunk
	idx   int32
	_     int32 // pad to 24 bytes for aligned access
}

// vm executes compiled Buzz chunks. It is package-internal; embedders run code
// through Session (Exec/ExecChunk/CallValue), never by constructing a vm.
type VM struct {
	ctx context.Context
	// owner holds every heap slot this VM allocates or adopts; nil means the
	// slots belong to nobody and live for the process. See Owner.
	owner *Owner
	// interceptor sees each call into a native; nil runs them directly. It
	// comes from the ctx the VM is built on, so fibers and callbacks inherit it.
	interceptor CallInterceptor
	// tracer is told of each instruction and native entry; nil in normal runs.
	tracer Tracer
	// collect tracks instances whose type declares a `collect()` method, and the
	// roots a sweep marks from. VMs under one owner share it.
	collect *collectState
	stack   []Value
	frames  []frame // value slice: no pointer per frame
	// depth is the call depth the VM starts at. SetContext takes it from the VM
	// on the context, so recursion through any nested VM counts against maxFrames.
	depth       int
	catchStack  []catchEntry
	cancelN     int            // per-VM back-edge counter; avoids false sharing of a global
	ncache      []envNameEntry // inline name cache; indexed by chunk const-pool index
	ncacheChunk *Chunk         // chunk for which ncache entries are valid
	ncacheEnv   *Env           // resolving env those entries were resolved against
	// mcache is a per-instruction inline cache for OpGetMember/OpSetMember on
	// object receivers. Each entry stores the chunk it was learned in, the
	// objectDef pointer, and the field index for the last object type seen at that
	// IP. The hit check is two pointer compares (entry.chunk == f.chunk &&
	// entry.def == inst.Def); a miss scans and relearns. Indexed by instruction
	// position (f.ip-1). Grow-only and never reset — a stale entry (polymorphic
	// receiver, or a different chunk re-using the same ip after a call) fails the
	// verification and is relearned; it can never yield the wrong field. Per-VM so
	// concurrent VMs sharing a *Chunk never race. See mcacheEntry.
	mcache []mcacheEntry
	// icache is the per-instruction inline cache for OpInvoke on immutable-map
	// receivers (std-module method calls like math.sqrt). Grow-only, never reset:
	// a stale entry (different chunk or receiver at this ip) fails the
	// (chunk, recv) verification and is relearned, so it can never call the wrong
	// member. Per-VM, so concurrent VMs sharing a *Chunk never race. See
	// icacheEntry and OpInvoke.
	icache []icacheEntry
	// icacheEpoch is the owner's free count icache was last valid for.
	icacheEpoch uint64
	// Debugger step hook. nil in every normal run (set only while a magus.pry()
	// session is stepping), so the per-instruction gate `if vm.stepHook != nil`
	// is a single perfectly-predicted branch off the hot path; see the dispatch
	// loop. Requires the chunk to carry line info (CompileOptions.DebugLines).
	stepHook func(StepEvent, DebugFrame)
	stepMask StepMask
	lastLine int // last source line a StepLine event fired for; 0 = none yet
	// heapTick counts instructions for the masked heap-growth sample; heapLastLen
	// is the process allocation count at the previous sample. See heapattr.go.
	//
	// heapLastLen is SEEDED at construction rather than left at zero. Zero would
	// make a fresh VM's first sample compute grown = every allocation the process
	// ever made and charge all of it to whichever line the tick happened to land
	// on, which under the daemon is every earlier run's work, attributed to an
	// innocent line.
	heapTick    uint64
	heapLastLen int
	// faultHook, if set, is notified when this VM faults: FaultPanic for a Go panic
	// recovered in Exec, FaultHostError for a host callable error raised as a throw.
	// nil in every normal run, so the single `if vm.faultHook != nil` guard at each
	// fault site is a perfectly-predicted not-taken branch off the hot path, exactly
	// like stepHook. Set/cleared only between runs, never concurrently with Exec.
	faultHook func(FaultKind)
	// strScratch is a reusable byte buffer for OpBuildStr string interpolation.
	// It is grown to the largest interpolation seen and never shrunk, so a loop
	// that builds strings reuses one backing array instead of allocating a fresh
	// strings.Builder per iteration. See OpBuildStr.
	strScratch []byte
	// isFiber marks this VM as running inside a fiber. When true, OpYield suspends
	// execution and returns a yieldSignal; when false, OpYield dismisses the value
	// and pushes Null, continuing normally (upstream parity: yields are dismissed
	// outside a fiber context without error).
	isFiber bool
	// iterPool caches one iterState per stack slot that has ever hosted a foreach.
	// A foreach's iterState lives at a fixed stack slot for the loop's duration and
	// never escapes to Buzz code, so it is created (and interned into the global
	// heap) once per slot and reused for every later foreach there, instead of
	// allocating + interning a fresh one each iteration. This keeps iteration
	// allocation-free after warmup and stops per-iteration growth of the global
	// heap table. Per-VM, so concurrent VMs never share iter state. See
	// iterStateForSlot.
	iterPool []iterSlot
	// scratch and spans are roots for what this VM's native holds in Go locals
	// while a nested interpreter runs. The native's return drops both.
	scratch []Value
	spans   [][]Value
	// raw holds raw locals' untagged bits, slot for slot beside stack, so no
	// walk that reads stack as Values ever meets them. See PromoteRawLocals.
	raw []uint64
}

// iterSlot pools one iterState for a single stack slot: the interned Value pushed
// onto the value stack and the *iterStateObj it resolves to. See iterStateForSlot.
type iterSlot struct {
	obj *iterStateObj
	val Value
}

func NewVM(ctx context.Context) *VM {
	vm := &VM{
		ctx:         ctx,
		stack:       make([]Value, 0, 64),
		frames:      make([]frame, 0, 16),
		heapLastLen: heapLen(),
	}
	// A VM made inside a host callable (a callback, a fiber, a collector) runs for
	// the session of the VM on that context. It takes that owner and registry.
	if parent := FromContext(ctx); parent != nil {
		vm.owner = parent.owner
		vm.collect = parent.sweepState()
	}
	vm.interceptor, _ = ctx.Value(callInterceptorKey{}).(CallInterceptor)
	vm.tracer, _ = vm.interceptor.(Tracer)
	// The VM is reachable from the context every host callable receives, which is
	// what lets `gc\collect()` ask the interpreter about its own reachability. It is
	// the only operation that needs this; everything else works from its arguments.
	vm.SetContext(ctx)
	return vm
}

// CallDirect calls a host function value from inside a host callable.
func CallDirect(ctx context.Context, fn Value, args []Value) (Value, error) {
	vm := FromContext(ctx)
	if vm == nil || fn.tag() != tagDirect {
		return Null, fmt.Errorf("buzz: %s is not a host function", fn.buzzKind())
	}
	return vm.asDirect(fn).Fn(ctx, args)
}

// newFiberVM creates a VM that runs as a fiber (OpYield suspends instead of
// dismissing). It is made on its creator's context, so both share one registry.
func newFiberVM(parent *VM) *VM {
	vm := NewVM(parent.ctx)
	vm.isFiber = true
	return vm
}

// ncacheEnsure allocates or validates vm.ncache for the given (chunk, env)
// pair. Called lazily on first name-op cache miss to avoid allocating for
// chunks that never execute name ops (e.g. pure slot-mode function bodies).
//
// The cache is keyed by env as well as chunk because a single chunk may run
// under different envs across invocations: a this-bound method builds a fresh
// callEnv per call (see OpCall), and `this` resolves through OpLoadName. Keying
// on chunk alone would let one instance's `this` slot be served to another's
// method call. Plain functions reuse one closure env (fn.Env) for every call,
// and top-level code runs under one env, so the hot paths (Fib recursion,
// LoopSum) still hit the cache — only per-instance method bodies re-resolve.
func (vm *VM) ncacheEnsure(chunk *Chunk, env *Env) {
	if vm.ncacheChunk == chunk && vm.ncacheEnv == env && vm.ncache != nil {
		return
	}
	n := len(chunk.Consts)
	if cap(vm.ncache) >= n {
		vm.ncache = vm.ncache[:n]
		for i := range vm.ncache {
			vm.ncache[i] = envNameEntry{}
		}
	} else {
		vm.ncache = make([]envNameEntry, n)
	}
	vm.ncacheChunk = chunk
	vm.ncacheEnv = env
}

// mcacheLearn records (chunk, def, idx) for the member-access instruction at
// ip, growing the per-VM cache slice as needed. The zero value (def==nil) is a
// safe miss sentinel so no explicit init is needed for new slots.
func (vm *VM) mcacheLearn(ip int, chunk *Chunk, def *objectDefObj, idx int32) {
	vm.mcache = growCache(vm.mcache, ip)
	vm.mcache[ip] = mcacheEntry{def: def, chunk: chunk, idx: idx}
}

// optimization: grow an inline cache geometrically, never to exactly ip+1.
// measured: BenchmarkInvokeSites, median of 6 runs on a swapping machine.
// Invoke 495ms->0.56ms, 264MB->1MB/op. Member 733ms->0.30ms, 296MB->0.7MB/op.
// trade-off: up to twice the slots a chunk needs.
func growCache[T any](s []T, ip int) []T {
	if ip < len(s) {
		return s
	}
	if ip < cap(s) {
		return s[:ip+1]
	}
	grown := make([]T, ip+1, max(ip+1, 2*cap(s)))
	copy(grown, s)
	return grown
}

// icacheLearn records e for the OpInvoke instruction at ip, growing the per-VM
// cache as needed. Callers must only pass a resolution that stays valid for
// e.recv for as long as that object lives (see icacheEntry).
func (vm *VM) icacheLearn(ip int, e icacheEntry) {
	vm.icache = growCache(vm.icache, ip)
	vm.icache[ip] = e
}

// run executes chunk inside env and returns the program's result.
func (vm *VM) Run(chunk *Chunk, env *Env) (Value, error) {
	vm.stack = vm.stack[:0]
	vm.frames = vm.frames[:0]
	// Reserve the top-level register window for slot-based locals (chunks
	// compiled without SharedGlobals). base=0, so locals occupy stack[0..n) and
	// the operand stack grows above them — the same layout OpCall builds for a
	// callee frame. localCount is 0 for shared-globals chunks, so this is a
	// no-op there.
	if n := chunk.LocalCount; n > 0 {
		if n > cap(vm.stack) {
			vm.stack = make([]Value, n, n*2)
		} else {
			vm.stack = vm.stack[:n]
		}
		for i := range vm.stack[:n] {
			vm.stack[i] = Null
		}
	}
	// Size the member-access inline cache to the top-level chunk once, reusing the
	// backing array across runs (capacity check, like ncache). This turns the
	// otherwise-incremental mcacheLearn growth into a single up-front sizing; called
	// chunks whose ips exceed this still grow lazily. No clear needed — every read
	// verifies its hint, so reused entries are harmless.
	if n := len(chunk.Code); cap(vm.mcache) >= n {
		vm.mcache = vm.mcache[:n]
	} else {
		vm.mcache = make([]mcacheEntry, n)
	}
	vm.frames = append(vm.frames, frame{chunk: chunk, ip: 0, env: env, base: 0, retSP: 0})
	if v, ok, err := vm.jitRun(); ok {
		return v, err
	}
	return vm.Exec()
}

func (vm *VM) push(v Value) { vm.stack = append(vm.stack, v) }

func (vm *VM) pop() Value {
	n := len(vm.stack) - 1
	v := vm.stack[n]
	vm.stack[n] = Null // clear for GC
	vm.stack = vm.stack[:n]
	return v
}

func (vm *VM) peek() Value { return vm.stack[len(vm.stack)-1] }

// dropWindowThreshold is the callee-window slot count above which frame
// teardown eagerly nil-clears the dropped slots to release their heap refs.
//
// optimization: clearing every dropped window unconditionally measured +13.5% on
//
//	Fib (benchstat n=10) — most frames span only a handful of slots whose
//	contents are overwritten by the next call's pushes, so eager clearing is
//	pure overhead. Wide windows (many locals/temporaries, each a potential heap
//	pointer) are where un-cleared slots pin the most memory, so the OpReturn/
//	OpReturnNull handlers clear only past this slot-count threshold (inline, to
//	stay on the dispatch fast path). A small-frame return pays one length
//	compare — within noise on Fib (benchstat n=10, p=0.09).
//	trade-off: a small window keeps its heap refs reachable until those slots
//	  are reused by a later call at the same depth (bounded by the stack
//	  high-water mark, and reclaimed when the VM is collected) — benign for the
//	  short-lived per-target sessions magus runs.
const dropWindowThreshold = 32

// replaceTop2 collapses the top two stack slots into one: it overwrites the
// second-from-top with v and shrinks the stack by one, clearing the dropped
// top slot so the backing array retains no heap reference.
//
// optimization: binary operators consume two operands and produce one. Doing that
//
//	in place avoids the pop+pop+push trio (two reslices + two nil-clears + one
//	append/grow-check) the naive form pays — a net saving of one append and one
//	nil-clear per arithmetic/comparison op. The int fast paths inline an even
//	leaner variant that skips the clear entirely, since an int operand's obj is
//	already nil (nothing to release). LoopSum's hot loop runs three binary ops
//	per iteration, so this is squarely on the critical path.
//	measured: LoopSum -16%, Fib -4% ns/op (benchstat n=10); see bench file.
//	assumes: caller has already read both operands; len(vm.stack) >= 2.
func (vm *VM) replaceTop2(v Value) {
	sp := len(vm.stack)
	vm.stack[sp-1] = Null
	vm.stack[sp-2] = v
	vm.stack = vm.stack[:sp-1]
}

// checkCancel is called on backward jumps and function calls to honour context
// cancellation.
// optimization: checking every 256 events amortises the channel-select overhead.
// measured: N=256 reduced cancel-check cost to <1% of loop time.
// trade-off: up to 256 extra operations before cancellation is noticed.
// assumes: ctx.Done() closed only when ctx is cancelable; fast path otherwise.
func (vm *VM) checkCancel() error {
	vm.cancelN++
	if vm.cancelN&255 != 0 {
		return nil
	}
	select {
	case <-vm.ctx.Done():
		return vm.ctx.Err()
	default:
		return nil
	}
}

func (vm *VM) Exec() (retVal Value, rerr error) {
	vm.markRunning()
	defer func() {
		vm.unmarkRunning()
		if r := recover(); r != nil {
			if vm.faultHook != nil {
				vm.faultHook(FaultPanic)
			}
			rerr = fmt.Errorf("buzz: internal error: %v", r)
		}
	}()

	if len(vm.frames) == 0 {
		return Null, nil
	}
	// optimization: hoist the active frame pointer and its code slice into locals so
	//   the per-instruction dispatch path avoids re-deriving &vm.frames[len-1] (a
	//   length load + bounds check + address-of) and re-dereferencing f.chunk.Code
	//   (two pointer hops to a slice header) on every opcode. f and code are
	//   refreshed only at the sites that mutate vm.frames — a call into a Buzz fn,
	//   the two returns, throw-unwind, and the implicit end-of-chunk return; direct
	//   calls stay in-frame and need no refresh.
	//   measured: BenchmarkStringInterp -15.6%, LoopSum -8.7%, ForeachMap -7.1%,
	//     Fib -3.9% ns/op; geomean -6.1% across the suite, 0 alloc change
	//     (benchstat, n=10, Go 1.25.10, amd64); see bench/dispatch_hoist.txt.
	//   trade-off: every frame-mutating opcode MUST reload both f and code or it
	//     will read a stale (or realloc'd-away) frame; the refresh sites are
	//     enumerated above and each is commented "refresh f/code".
	//   assumes: one VM per goroutine — vm.frames is never mutated concurrently.
	f := &vm.frames[len(vm.frames)-1]
	code := f.chunk.Code
	// optimization: no per-instruction `f.ip >= len(code)` bound check. The compiler
	//   guarantees every chunk ends in a terminating OpReturn/OpReturnNull (emitted
	//   unconditionally at each chunk-creation site), so control flow can never
	//   fall off the end — ip always lands on the terminator first, which pops the
	//   frame and refreshes code. That trailing OpReturnNull does byte-for-byte the
	//   same cleanup the old implicit-end branch did, so dropping the branch is a
	//   pure win: it ran on every opcode and showed up as ~16% of Fib's profile.
	//   measured: Fib 158->154ms (-2.5%); call-heavy code benefits most, tight
	//     backward-jump loops (LoopSum) are unchanged as that branch was already
	//     perfectly predicted there.
	//   assumes: chunk invariant above; a malformed chunk lacking a terminator
	//     would index out of range (caught by the recover at the top of exec).
	//
	// optimization: hoist stepHook nil-ness into a local bool so the per-instruction
	//   branch reads a register/stack slot rather than dereferencing vm.stepHook
	//   (a function-pointer field inside the VM struct) on every opcode. In normal
	//   (non-debug) runs debug is false and the compiler can predict all six hook
	//   guards in the loop as not-taken without a memory access.
	//   assumes: the hook changes only between runs or inside a native call,
	//     as magus.pry() arms a step. Both native call sites re-read it, so
	//     the cost is one load per native call and none per instruction.
	debug := vm.stepHook != nil
	tracer := vm.tracer
	for {
		ins := fetch(code, f.ip) // unchecked fetch; see fetch_unsafe.go (chunk-terminator invariant)
		f.ip++

		// Heap growth attribution. One AND and a not-taken branch 4095 times out
		// of 4096; see heapattr.go for why the sampling lives here rather than in
		// the allocator.
		vm.heapTick++
		if vm.heapTick&heapSampleMask == 0 {
			sampleHeapGrowth(f, &vm.heapLastLen)
			vm.freeAtTick()
		}

		// Debugger line hook. In normal runs debug is false and this entire
		// block is a single correctly-predicted not-taken branch. When a pry()
		// session is stepping, it fires once per source-line change before
		// the line's first instruction executes. frameToDebug reads
		// lineAt(f.ip-1) — the instruction just fetched — matching this call site.
		if debug || tracer != nil {
			if debug && vm.stepMask&MaskLine != 0 {
				if line := f.chunk.lineAt(f.ip - 1); line != 0 && line != vm.lastLine {
					vm.lastLine = line
					vm.stepHook(StepLine, frameToDebug(f))
				}
			}
			if tracer != nil {
				tracer.Op(vm, f.chunk, f.ip-1, len(vm.frames))
			}
		}

		switch ins.Op {
		case OpNop:

		case OpPop:
			vm.pop()

		case OpLoadConst:
			vm.push(vget(f.chunk.Consts, int(ins.A)))

		case OpLoadNull:
			vm.push(Null)

		case OpLoadTrue:
			vm.push(True)

		case OpLoadFalse:
			vm.push(False)

		case OpLoadName:
			constIdx := int(ins.A)
			if vm.ncacheChunk == f.chunk && vm.ncacheEnv == f.env && constIdx < len(vm.ncache) {
				if e := vm.ncache[constIdx]; e.env != nil {
					vm.push(e.env.slots[e.slot])
					continue
				}
			}
			name := vm.asString(f.chunk.Consts[constIdx]).V
			v, env, slot, ok := f.env.getWithSlot(name)
			if !ok {
				return Null, errorUndefinedVar(name)
			}
			vm.ncacheEnsure(f.chunk, f.env)
			vm.ncache[constIdx] = envNameEntry{env: env, slot: slot}
			vm.push(v)

		case OpStoreName:
			// optimization: store *consumes* its operand (pop, not peek). Assignment
			//   is statement-only in buzz (AST has AssignStmt, no AssignExpr) and
			//   compileAssign is OpStoreName's sole emitter, so the stored value is
			//   never read back — the compiler no longer emits the trailing OpPop
			//   it used to pair with the old peek form. This is the OpSetLocal
			//   convention (which already pops), now matched for the Env path.
			//   Removes one full opcode dispatch + one pop per name assignment;
			//   LoopSum does two per iteration.
			//   measured: BenchmarkLoopSumShared -6.3% ns/op (benchstat, n=10).
			//   assumes: OpStoreName has no consumer of its result — guaranteed
			//     while assignment stays statement-only (no AssignExpr in the AST).
			constIdx := int(ins.A)
			if vm.ncacheChunk == f.chunk && vm.ncacheEnv == f.env && constIdx < len(vm.ncache) {
				if e := vm.ncache[constIdx]; e.env != nil {
					e.env.slots[e.slot] = vm.pop()
					continue
				}
			}
			name := vm.asString(f.chunk.Consts[constIdx]).V
			_, env, slot, ok := f.env.getWithSlot(name)
			if !ok {
				return Null, errorAssignUndefined(name)
			}
			env.slots[slot] = vm.pop()
			vm.ncacheEnsure(f.chunk, f.env)
			vm.ncache[constIdx] = envNameEntry{env: env, slot: slot}

		case OpDefName:
			name := vm.asString(f.chunk.Consts[ins.A]).V
			f.env.define(name, vm.pop())

		case OpPushScope:
			f.env = newEnv(f.env)

		case OpPopScope:
			f.env = f.env.parent

		case OpGetLocal:
			vm.push(vget(vm.stack, f.base+int(ins.A)))

		case OpSetLocal:
			vm.stack[f.base+int(ins.A)] = vm.pop()

		case OpNewCell:
			// Boxes the slot in place, keeping whatever it already holds -- which is how a
			// captured PARAMETER keeps its argument.
			vm.stack[f.base+int(ins.A)] = alloc(vm, tagCell, &cellObj{v: vget(vm.stack, f.base+int(ins.A))})

		case OpGetLocalCell:
			vm.push(vm.asCell(vget(vm.stack, f.base+int(ins.A))).v)

		case OpSetLocalCell:
			vm.asCell(vm.stack[f.base+int(ins.A)]).v = vm.pop()

		case OpGetUpvalue:
			// Every upvalue is a cell: a captured local is boxed by its owning frame's
			// prologue, and a capture-of-a-capture propagates that same cell.
			vm.push(vm.asCell(vget(f.fun.Upvals, int(ins.A))).v)

		case OpSetUpvalue:
			vm.asCell(f.fun.Upvals[ins.A]).v = vm.pop()

		case OpLoadThis:
			vm.push(f.this)

		case OpNeg:
			v := vm.pop()
			switch v.tag() {
			case tagInt:
				vm.push(IntValue(-int64(v.num())))
			case tagFloat:
				vm.push(FloatValue(-v.AsFloat()))
			default:
				r, err := vm.slowNeg(v)
				if err != nil {
					return Null, err
				}
				vm.push(r)
			}

		case OpNot:
			vm.push(BoolValue(!vm.pop().Bool()))

		case OpAdd:
			sp := len(vm.stack)
			right, left := vm.stack[sp-1], vm.stack[sp-2]
			// optimization: int+int fast path inlined, in place — no clear needed
			// because the dropped int operand carries no heap reference.
			if left.tag() == tagInt && right.tag() == tagInt {
				vm.stack[sp-2] = IntValue(int64(left.num()) + int64(right.num()))
				vm.stack = vm.stack[:sp-1]
				continue
			}
			// optimization: float+float fast path — see floatBinop. A float carries no
			// heap ref, so the dropped slot needs no clear (mirrors the int path).
			if left.tag() == tagFloat && right.tag() == tagFloat {
				vm.stack[sp-2] = FloatValue(left.AsFloat() + right.AsFloat())
				vm.stack = vm.stack[:sp-1]
				continue
			}
			r, err := vm.slowAdd(left, right)
			if err != nil {
				return Null, err
			}
			vm.replaceTop2(r)

		case OpSub:
			sp := len(vm.stack)
			right, left := vm.stack[sp-1], vm.stack[sp-2]
			// optimization: int-int fast path.
			if left.tag() == tagInt && right.tag() == tagInt {
				vm.stack[sp-2] = IntValue(int64(left.num()) - int64(right.num()))
				vm.stack = vm.stack[:sp-1]
				continue
			}
			// optimization: float+float fast path; see OpAdd.
			if left.tag() == tagFloat && right.tag() == tagFloat {
				vm.stack[sp-2] = FloatValue(left.AsFloat() - right.AsFloat())
				vm.stack = vm.stack[:sp-1]
				continue
			}
			r, err := vm.slowSub(left, right)
			if err != nil {
				return Null, err
			}
			vm.replaceTop2(r)

		case OpMul:
			sp := len(vm.stack)
			right, left := vm.stack[sp-1], vm.stack[sp-2]
			if left.tag() == tagInt && right.tag() == tagInt {
				vm.stack[sp-2] = IntValue(int64(left.num()) * int64(right.num()))
				vm.stack = vm.stack[:sp-1]
				continue
			}
			// optimization: float+float fast path; see OpAdd.
			if left.tag() == tagFloat && right.tag() == tagFloat {
				vm.stack[sp-2] = FloatValue(left.AsFloat() * right.AsFloat())
				vm.stack = vm.stack[:sp-1]
				continue
			}
			r, err := vm.slowMul(left, right)
			if err != nil {
				return Null, err
			}
			vm.replaceTop2(r)

		case OpDiv:
			sp := len(vm.stack)
			right, left := vm.stack[sp-1], vm.stack[sp-2]
			if left.tag() == tagInt && right.tag() == tagInt && right.num() != 0 {
				vm.stack[sp-2] = IntValue(int64(left.num()) / int64(right.num()))
				vm.stack = vm.stack[:sp-1]
				continue
			}
			// optimization: float/float fast path; see OpAdd. A zero divisor falls
			// through so arith() raises buzz's float divide-by-zero error.
			if left.tag() == tagFloat && right.tag() == tagFloat && right.AsFloat() != 0 {
				vm.stack[sp-2] = FloatValue(left.AsFloat() / right.AsFloat())
				vm.stack = vm.stack[:sp-1]
				continue
			}
			r, err := vm.slowDiv(left, right)
			if err != nil {
				return Null, err
			}
			vm.replaceTop2(r)

		case OpMod:
			sp := len(vm.stack)
			right, left := vm.stack[sp-1], vm.stack[sp-2]
			if left.tag() == tagInt && right.tag() == tagInt && right.num() != 0 {
				vm.stack[sp-2] = IntValue(floorMod(int64(left.num()), int64(right.num())))
				vm.stack = vm.stack[:sp-1]
				continue
			}
			r, err := vm.slowMod(left, right)
			if err != nil {
				return Null, err
			}
			vm.replaceTop2(r)

		case OpEqual:
			sp := len(vm.stack)
			right, left := vm.stack[sp-1], vm.stack[sp-2]
			// optimization: int==int fast path, in place — mirrors the OpLess/Le/Gt/Ge
			// inline paths. Skips the valuesEqual call + tag switch for the common
			// case, and skips the clear since neither int operand holds a heap ref.
			if left.tag() == tagInt && right.tag() == tagInt {
				vm.stack[sp-2] = BoolValue(left.num() == right.num())
				vm.stack = vm.stack[:sp-1]
				continue
			}
			// optimization: float==float fast path; matches valuesEqual's tagFloat case.
			if left.tag() == tagFloat && right.tag() == tagFloat {
				vm.stack[sp-2] = BoolValue(left.AsFloat() == right.AsFloat())
				vm.stack = vm.stack[:sp-1]
				continue
			}
			vm.replaceTop2(BoolValue(vm.slowEqual(left, right)))

		case OpNotEqual:
			sp := len(vm.stack)
			right, left := vm.stack[sp-1], vm.stack[sp-2]
			// optimization: int!=int fast path; see OpEqual.
			if left.tag() == tagInt && right.tag() == tagInt {
				vm.stack[sp-2] = BoolValue(left.num() != right.num())
				vm.stack = vm.stack[:sp-1]
				continue
			}
			// optimization: float!=float fast path; see OpEqual.
			if left.tag() == tagFloat && right.tag() == tagFloat {
				vm.stack[sp-2] = BoolValue(left.AsFloat() != right.AsFloat())
				vm.stack = vm.stack[:sp-1]
				continue
			}
			vm.replaceTop2(BoolValue(!vm.slowEqual(left, right)))

		case OpLess:
			sp := len(vm.stack)
			right, left := vm.stack[sp-1], vm.stack[sp-2]
			// optimization: int comparison fast path.
			if left.tag() == tagInt && right.tag() == tagInt {
				vm.stack[sp-2] = BoolValue(int64(left.num()) < int64(right.num()))
				vm.stack = vm.stack[:sp-1]
				continue
			}
			// optimization: float<>float fast path; see OpAdd.
			if left.tag() == tagFloat && right.tag() == tagFloat {
				vm.stack[sp-2] = BoolValue(left.AsFloat() < right.AsFloat())
				vm.stack = vm.stack[:sp-1]
				continue
			}
			r, err := vm.slowCompare(OpLess, left, right)
			if err != nil {
				return Null, err
			}
			vm.replaceTop2(r)

		case OpLessEqual:
			sp := len(vm.stack)
			right, left := vm.stack[sp-1], vm.stack[sp-2]
			if left.tag() == tagInt && right.tag() == tagInt {
				vm.stack[sp-2] = BoolValue(int64(left.num()) <= int64(right.num()))
				vm.stack = vm.stack[:sp-1]
				continue
			}
			// optimization: float<>float fast path; see OpAdd.
			if left.tag() == tagFloat && right.tag() == tagFloat {
				vm.stack[sp-2] = BoolValue(left.AsFloat() <= right.AsFloat())
				vm.stack = vm.stack[:sp-1]
				continue
			}
			r, err := vm.slowCompare(OpLessEqual, left, right)
			if err != nil {
				return Null, err
			}
			vm.replaceTop2(r)

		case OpGreater:
			sp := len(vm.stack)
			right, left := vm.stack[sp-1], vm.stack[sp-2]
			if left.tag() == tagInt && right.tag() == tagInt {
				vm.stack[sp-2] = BoolValue(int64(left.num()) > int64(right.num()))
				vm.stack = vm.stack[:sp-1]
				continue
			}
			// optimization: float<>float fast path; see OpAdd.
			if left.tag() == tagFloat && right.tag() == tagFloat {
				vm.stack[sp-2] = BoolValue(left.AsFloat() > right.AsFloat())
				vm.stack = vm.stack[:sp-1]
				continue
			}
			r, err := vm.slowCompare(OpGreater, left, right)
			if err != nil {
				return Null, err
			}
			vm.replaceTop2(r)

		case OpGreaterEqual:
			sp := len(vm.stack)
			right, left := vm.stack[sp-1], vm.stack[sp-2]
			if left.tag() == tagInt && right.tag() == tagInt {
				vm.stack[sp-2] = BoolValue(int64(left.num()) >= int64(right.num()))
				vm.stack = vm.stack[:sp-1]
				continue
			}
			// optimization: float<>float fast path; see OpAdd.
			if left.tag() == tagFloat && right.tag() == tagFloat {
				vm.stack[sp-2] = BoolValue(left.AsFloat() >= right.AsFloat())
				vm.stack = vm.stack[:sp-1]
				continue
			}
			r, err := vm.slowCompare(OpGreaterEqual, left, right)
			if err != nil {
				return Null, err
			}
			vm.replaceTop2(r)

		case OpJump:
			if int(ins.A) <= f.ip-1 {
				if err := vm.checkCancel(); err != nil {
					return Null, err
				}
			}
			f.ip = int(ins.A)

		case OpJumpFalse:
			if !vm.pop().Bool() {
				// A backward conditional jump is a loop back-edge (do..until
				// compiles its repeat edge here); poll cancellation like OpJump
				// so the loop stays killable. Forward exits skip the check.
				if int(ins.A) <= f.ip-1 {
					if err := vm.checkCancel(); err != nil {
						return Null, err
					}
				}
				f.ip = int(ins.A)
			}

		case OpJumpTrue:
			if vm.pop().Bool() {
				if int(ins.A) <= f.ip-1 {
					if err := vm.checkCancel(); err != nil {
						return Null, err
					}
				}
				f.ip = int(ins.A)
			}

		case OpJumpFalsePeek:
			if !vm.peek().Bool() {
				f.ip = int(ins.A)
			}

		case OpJumpTruePeek:
			if vm.peek().Bool() {
				f.ip = int(ins.A)
			}

		case OpJumpIfNull:
			if vm.peek().IsNull() {
				vm.pop()
			} else {
				f.ip = int(ins.A)
			}

		case OpGetMember:
			// Inline-cached member read. For an object receiver, the mcache entry at
			// this IP stores (chunk, objectDefObj*, fieldIdx). A hit is two pointer
			// compares — no string comparison needed. On a miss the field index is
			// found by name scan and learned. Non-object receivers (maps, lists, …)
			// use getMember.
			obj := vm.pop()
			var inst *objectInst
			if obj.tag() == tagObject {
				inst = vm.asObject(obj)
				if ip := f.ip - 1; ip < len(vm.mcache) {
					if e := vm.mcache[ip]; e.def == inst.Def && e.chunk == f.chunk {
						vm.push(inst.Fields[e.idx])
						continue
					}
				}
			}
			// optimization: a cache hit never reads the member's name.
			//   measured: BenchmarkFieldAccess 37.9 to 35.7 ms/op (median, n=8).
			//   trade-off: none past the order of two reads.
			name := vm.asString(f.chunk.Consts[ins.A]).V
			if inst != nil {
				ip := f.ip - 1
				if hit := inst.Def.fieldIndex(name); hit >= 0 {
					vm.mcacheLearn(ip, f.chunk, inst.Def, int32(hit))
					vm.push(inst.Fields[hit])
					continue
				}
			}
			v, err := getMember(vm, obj, name)
			if err != nil {
				return Null, err
			}
			vm.push(v)

		case OpSetMember:
			// Inline-cached member store; mirror of OpGetMember. Hit: pointer compare,
			// direct indexed write. Miss: name scan + learn. Unknown fields → setMember.
			name := vm.asString(f.chunk.Consts[ins.A]).V
			val := vm.pop()
			obj := vm.pop()
			if obj.tag() == tagObject {
				inst := vm.asObject(obj)
				if !inst.Mut {
					return Null, errorImmutable("object")
				}
				ip := f.ip - 1
				if ip < len(vm.mcache) {
					if e := vm.mcache[ip]; e.def == inst.Def && e.chunk == f.chunk {
						inst.Fields[e.idx] = val
						continue
					}
				}
				if hit := inst.Def.fieldIndex(name); hit >= 0 {
					vm.mcacheLearn(ip, f.chunk, inst.Def, int32(hit))
					inst.Fields[hit] = val
					continue
				}
			}
			if err := setMember(vm, obj, name, val); err != nil {
				return Null, err
			}

		case OpGetField:
			// Flat-field read: ins.A is the compile-time field index (declaration order).
			// Direct indexed load — no string compare. Falls back to name-based getMember
			// only when the receiver is not a typed object instance.
			obj := vm.pop()
			if obj.tag() == tagObject {
				inst := vm.asObject(obj)
				if h := int(ins.A); h < len(inst.Fields) {
					vm.push(inst.Fields[h])
					continue
				}
			}
			name := vm.asString(f.chunk.Consts[ins.B]).V
			v, err := getMember(vm, obj, name)
			if err != nil {
				return Null, err
			}
			vm.push(v)

		case OpSetField:
			// Flat-field store; mirror of OpGetField.
			val := vm.pop()
			obj := vm.pop()
			if obj.tag() == tagObject {
				inst := vm.asObject(obj)
				if !inst.Mut {
					return Null, errorImmutable("object")
				}
				if h := int(ins.A); h < len(inst.Fields) {
					inst.Fields[h] = val
					continue
				}
			}
			name := vm.asString(f.chunk.Consts[ins.B]).V
			if err := setMember(vm, obj, name, val); err != nil {
				return Null, err
			}

		case OpGetIndex:
			idx := vm.pop()
			obj := vm.pop()
			v, err := indexGet(vm, obj, idx, ins.A != 0)
			if err != nil {
				return Null, err
			}
			vm.push(v)

		case OpSetIndex:
			val := vm.pop()
			idx := vm.pop()
			obj := vm.pop()
			if err := setIndex(vm, obj, idx, val); err != nil {
				return Null, err
			}

		case OpNewList:
			n := int(ins.A)
			items := make([]Value, n)
			for i := n - 1; i >= 0; i-- {
				items[i] = vm.pop()
			}
			vm.push(alloc(vm, tagList, &listObj{Items: items, Mut: ins.B&InstrMutBit != 0}))

		case OpNewMap:
			// optimization: read k/v pairs directly from stack — no intermediate slice.
			n := int(ins.A)
			m := newMapObj()
			m.Mut = ins.B&InstrMutBit != 0
			base := len(vm.stack) - n*2
			for i := 0; i < n; i++ {
				k := vm.stack[base+i*2]
				v := vm.stack[base+i*2+1]
				m.setVal(k, v)
			}
			vm.stack = vm.stack[:base]
			vm.push(vm.allocMap(m))

		case OpNewClosure:
			fc := f.chunk.Funs[ins.A]
			var upvals []Value
			if len(fc.UpvalInfos) > 0 {
				upvals = make([]Value, len(fc.UpvalInfos))
				for i, info := range fc.UpvalInfos {
					if info.IsLocal {
						upvals[i] = vm.stack[f.base+int(info.Index)]
					} else if f.fun == nil {
						// A transitive capture with no enclosing closure to take it from. Only the
						// top-level frame has f.fun == nil, and the top-level compiler never records
						// an upvalue (resolveUpvalue bails when parent == nil), so this is
						// unreachable. Leaving the slot as the zero Value would put a NON-CELL in
						// Upvals, which OpGetUpvalue derefs unconditionally: a wild read.
						// Fail loudly instead of corrupting.
						return Null, fmt.Errorf("buzz: internal error: transitive upvalue %d captured from a frame with no closure", i)
					} else {
						upvals[i] = f.fun.Upvals[info.Index]
					}
				}
			}
			// Propagate the enclosing receiver so a closure created inside a method
			// body still sees `this`. Previously `this` lived in the captured Env;
			// now it rides in frame.this, so we copy it onto the new closure (whose
			// own frame.this will be seeded from here when it is later called). A
			// closure that is itself later bound as a method (getMember) overwrites
			// This with its actual receiver, so seeding the lexical one here is only
			// the default for free-standing closures defined in a method.
			fo := &funObj{Params: fc.Params, Chunk: fc, Env: f.env, Upvals: upvals, This: f.this}
			vm.push(vm.allocFun(fo))

		case OpCall:
			argCount := int(ins.A)
			stackLen := len(vm.stack)
			calleeIdx := stackLen - argCount - 1
			callee := vm.stack[calleeIdx]

			switch callee.tag() {
			case tagDirect:
				directFn := vm.asDirect(callee)
				// optimization: pass the operand-stack window directly instead of
				//   copying args into a fresh slice per call. A direct callable runs
				//   synchronously and never mutates this VM's stack mid-call — it
				//   receives only (ctx, args), and the session-bound direct callables that do
				//   run Buzz code (resume/dispatch) drive a separate newVM, so the
				//   window stays stable for the call's duration. The Callable
				//   no-retain contract (see session.go) forbids holding the slice
				//   past return, so a future push can safely reuse the backing array.
				//   measured: see bench/directargs.txt (BenchmarkDirectCall).
				//   trade-off: a misbehaving Callable that retains args would observe
				//     later stack writes; the contract is documented at the type.
				//   assumes: direct callables don't retain args (audited: stdlib, ffi, and the
				//     magus host bindings all copy out or consume synchronously).
				result, err := vm.interceptCall(directFn, vm.stack[calleeIdx+1:stackLen])
				debug = vm.stepHook != nil // the native may have armed or cleared a step
				if err != nil {
					if vm.suspendedAtCall(err, calleeIdx) {
						return Null, err
					}
					if vm.raiseHostError(err) {
						f = &vm.frames[len(vm.frames)-1] // refresh f/code: frames unwound
						code = f.chunk.Code
						continue
					}
					return Null, err
				}
				vm.adopt(result)
				vm.stack[calleeIdx] = result
				vm.stack = vm.stack[:calleeIdx+1]

			case tagFun:
				fn := vm.asFun(callee)
				if fn.Chunk == nil {
					return Null, errorNoChunk()
				}
				if vm.depth+len(vm.frames) >= maxFrames {
					if vm.raiseStackOverflow(ErrStackOverflow) {
						f = &vm.frames[len(vm.frames)-1] // refresh f/code: frames unwound
						code = f.chunk.Code
						continue
					}
					return Null, ErrStackOverflow
				}
				if err := vm.checkCancel(); err != nil {
					return Null, err
				}
				// optimization: the ordinary call path builds the frame inline (rather
				//   than via enterFun, which OpInvoke shares) so the hot recursive
				//   call path stays branch-lean — routing it through the out-of-line
				//   enterFun measured ~+3% on BenchmarkFib and ~+12% on BenchmarkCall.
				//   Receiver rides in frame.this (fn.This), not a per-call Env; see
				//   the frame.this note and OpInvoke for the method fast path.
				base := calleeIdx + 1
				need := base + fn.Chunk.LocalCount
				if need > len(vm.stack) {
					vm.growWindow(need)
				} else {
					vm.stack = vm.stack[:need] // truncate extra args if any
				}
				vm.frames = append(vm.frames, frame{
					chunk: fn.Chunk,
					ip:    0,
					env:   fn.Env,
					fun:   fn,
					base:  base,
					retSP: calleeIdx,
					this:  fn.This,
				})
				f = &vm.frames[len(vm.frames)-1] // refresh f/code: frame pushed (slice may realloc)
				code = f.chunk.Code
				if debug {
					vm.lastLine = 0 // new frame: let its first line fire
					if vm.stepMask&MaskCall != 0 {
						vm.stepHook(StepCall, frameToDebug(f))
					}
				}

			case tagEnumDef:
				// `Suit(0)`: an enum is callable on one of its case VALUES and
				// answers the matching case, or null when no case carries it.
				res, err := vm.enumFromValue(callee, vm.stack[calleeIdx+1:stackLen])
				if err != nil {
					return Null, err
				}
				vm.stack[calleeIdx] = res
				vm.stack = vm.stack[:calleeIdx+1]

			default:
				return Null, errorNotCallable(callee)
			}

		case OpInvoke:
			// obj.name(args): stack holds receiver arg0…argN. Resolve name on the
			// receiver and call it. For an object method we enter it directly with
			// frame.this = receiver, reusing the receiver's slot as the return slot
			// and the arg run as the register window — no bound *funObj is built.
			// Anything else (a field/map entry holding a callable) falls back to the
			// general dispatch via getMember, which is the rare path.
			argCount := int(ins.B)
			stackLen := len(vm.stack)
			recvIdx := stackLen - argCount - 1
			receiver := vm.stack[recvIdx]
			name := vm.asString(f.chunk.Consts[ins.A]).V

			if receiver.tag() == tagObject {
				instance := vm.asObject(receiver)
				// A method shadowed by a like-named field is read as the field value
				// (matching getMember's field-first order) and dispatched generally.
				if instance.Def.fieldIndex(name) < 0 {
					if m, ok := instance.Def.method(name); ok {
						// Enter the method with the receiver as this; args already sit
						// at recvIdx+1…stackLen. The receiver slot (recvIdx) becomes the
						// return slot, exactly like OpCall's callee slot.
						if err := vm.enterFun(m, recvIdx+1, recvIdx, receiver); err != nil {
							if vm.raiseStackOverflow(err) {
								f = &vm.frames[len(vm.frames)-1] // refresh f/code: frames unwound
								code = f.chunk.Code
								continue
							}
							return Null, err
						}
						f = &vm.frames[len(vm.frames)-1] // refresh f/code: frame pushed
						code = f.chunk.Code
						if debug {
							vm.lastLine = 0
							if vm.stepMask&MaskCall != 0 {
								vm.stepHook(StepCall, frameToDebug(f))
							}
						}
						continue
					}
				}
			}

			// Foo.make(args): a static method is called on the type value with no
			// receiver, so enter it with this = Null. Mirrors the object-method fast
			// path above; the receiver slot becomes the return slot.
			if receiver.tag() == tagObjectDef {
				if s, ok := vm.asObjectDef(receiver).staticMethod(name); ok {
					if err := vm.enterFun(s, recvIdx+1, recvIdx, Null); err != nil {
						if vm.raiseStackOverflow(err) {
							f = &vm.frames[len(vm.frames)-1] // refresh f/code: frames unwound
							code = f.chunk.Code
							continue
						}
						return Null, err
					}
					f = &vm.frames[len(vm.frames)-1]
					code = f.chunk.Code
					if debug {
						vm.lastLine = 0
						if vm.stepMask&MaskCall != 0 {
							vm.stepHook(StepCall, frameToDebug(f))
						}
					}
					continue
				}
			}

			// Fallback: resolve the member (field value, map entry, list/str/enum
			// member) and dispatch it like an ordinary call. getMember may bind a
			// method here (e.g. when recv is a map whose entry is a bound method),
			// which is the uncommon path this opcode deliberately doesn't optimize.
			//
			// optimization: a builtin method resolves to a freshly bound callable on
			//   every property access, and on the nanbox build every Value takes a
			//   slot in an append-only object heap that is never reclaimed — so
			//   `xs.append(j)` in a loop pinned one object per iteration, which no
			//   amount of better Buzz could avoid. builtinMethod hands back the
			//   callable itself and this arm invokes it in place, so the Value is
			//   never built; only a property access that is NOT called
			//   (`final f = xs.append;`) still allocates one, via getMember.
			//   measured: direct heap slots for a 10/100/1000-iteration append loop
			//     went 15/105/1005 to a constant 5.
			//
			// optimization: an (chunk, ip, receiver) hit skips resolution entirely —
			//   mapMethod's string switch and the map hash lookup for an immutable-map
			//   receiver (the `math` module in NBody's math.sqrt(d2)), which is the
			//   per-call dispatch the NBody profile spent ~3% in (getMember →
			//   mapaccess2_faststr), and the builtin string switch for the monomorphic
			//   `xs.append(j)` / `s.sub(i, k)` loops. A mutable map is never learned:
			//   only its Mut flag and its keys are read at resolution time, and its keys
			//   can change under the cache.
			//   measured: BenchmarkComparison/NBody/Warm/Gopherbuzz (benchstat n=6);
			//     Mandelbrot/LoopSum unaffected (slot-mode, no OpInvoke).
			ip := f.ip - 1
			callee := Null        // a materialised member, when one had to be built
			var direct *directObj // a builtin invoked in place; no Value exists for it
			cached := false
			if ip < len(vm.icache) {
				if e := vm.icache[ip]; e.chunk == f.chunk && e.recv == receiver {
					callee, direct, cached = e.callee, e.direct, true
				}
			}
			if !cached {
				if receiver.tag() == tagMap {
					// A stored key wins over a like-named builtin, exactly as in
					// getMember — the rule is repeated here rather than delegated so a
					// field read costs one map lookup instead of two. Keep the two in step.
					m := vm.asMap(receiver)
					if v, ok := m.get(name); ok {
						callee = v
						if !m.Mut {
							vm.icacheLearn(ip, icacheEntry{chunk: f.chunk, recv: receiver, callee: v})
						}
					} else if d := mapMethod(vm, receiver, name); d != nil {
						direct = d
						if !m.Mut {
							vm.icacheLearn(ip, icacheEntry{chunk: f.chunk, recv: receiver, direct: d})
						}
					}
					// A name the map holds neither as a key nor as a builtin leaves callee
					// Null, which errorNotCallable reports below.
				} else if d := builtinMethod(vm, receiver, name); d != nil {
					direct = d
					// recv pins the exact receiver object, and every field a builtin
					// closure reads at build time (a list's or map's Mut) is fixed at
					// construction, so the built callable stays valid for that object.
					vm.icacheLearn(ip, icacheEntry{chunk: f.chunk, recv: receiver, direct: d})
				} else {
					// Not a builtin receiver: an object field, a static field, an enum
					// case — resolve it generally and dispatch it as an ordinary call.
					c, err := getMember(vm, receiver, name)
					if err != nil {
						return Null, err
					}
					callee = c
				}
			}
			if direct == nil && callee.tag() == tagDirect {
				direct = vm.asDirect(callee)
			}
			switch {
			case direct != nil:
				result, ferr := vm.interceptCall(direct, vm.stack[recvIdx+1:stackLen])
				debug = vm.stepHook != nil // the native may have armed or cleared a step
				if ferr != nil {
					// The method-call path, which is how a host module's function is
					// actually reached (`probe.wait()`), so it is where a suspending
					// native most often arrives.
					if vm.suspendedAtCall(ferr, recvIdx) {
						return Null, ferr
					}
					if vm.raiseHostError(ferr) {
						f = &vm.frames[len(vm.frames)-1] // refresh f/code: frames unwound
						code = f.chunk.Code
						continue
					}
					return Null, ferr
				}
				vm.adopt(result)
				vm.stack[recvIdx] = result
				vm.stack = vm.stack[:recvIdx+1]
			case callee.tag() == tagFun:
				fn := vm.asFun(callee)
				if err := vm.enterFun(fn, recvIdx+1, recvIdx, fn.This); err != nil {
					if vm.raiseStackOverflow(err) {
						f = &vm.frames[len(vm.frames)-1] // refresh f/code: frames unwound
						code = f.chunk.Code
						continue
					}
					return Null, err
				}
				f = &vm.frames[len(vm.frames)-1] // refresh f/code: frame pushed
				code = f.chunk.Code
				if debug {
					vm.lastLine = 0
					if vm.stepMask&MaskCall != 0 {
						vm.stepHook(StepCall, frameToDebug(f))
					}
				}
			default:
				if callee.IsNull() && !hasStoredKey(vm, receiver, name) {
					return Null, errorUnknownMethod(f, receiver, name)
				}
				return Null, errorNotCallable(callee)
			}

		case OpReturn:
			rv := vm.pop()
			vm.purgeCatchFrame(len(vm.frames) - 1)
			retSP := f.retSP
			vm.frames = vm.frames[:len(vm.frames)-1]
			if len(vm.stack)-retSP > dropWindowThreshold {
				clear(vm.stack[retSP:]) // release a fat window's heap refs; see dropWindowThreshold
			}
			vm.stack = vm.stack[:retSP]
			if len(vm.frames) == 0 {
				return rv, nil
			}
			f = &vm.frames[len(vm.frames)-1] // refresh f/code: frame popped
			code = f.chunk.Code
			if debug {
				vm.lastLine = 0 // back in caller frame: re-fire its current line
				if vm.stepMask&MaskReturn != 0 {
					vm.stepHook(StepReturn, frameToDebug(f))
				}
			}
			vm.push(rv)

		case OpReturnNull:
			vm.purgeCatchFrame(len(vm.frames) - 1)
			retSP := f.retSP
			vm.frames = vm.frames[:len(vm.frames)-1]
			if len(vm.stack)-retSP > dropWindowThreshold {
				clear(vm.stack[retSP:]) // release a fat window's heap refs; see dropWindowThreshold
			}
			vm.stack = vm.stack[:retSP]
			if len(vm.frames) == 0 {
				return Null, nil
			}
			f = &vm.frames[len(vm.frames)-1] // refresh f/code: frame popped
			code = f.chunk.Code
			if debug {
				vm.lastLine = 0 // back in caller frame: re-fire its current line
				if vm.stepMask&MaskReturn != 0 {
					vm.stepHook(StepReturn, frameToDebug(f))
				}
			}
			vm.push(Null)

		case OpNewObject:
			cv := f.chunk.Consts[ins.A]
			if cv.tag() == tagObjDecl {
				if err := vm.buildObjectDef(vm.asObjDecl(cv), int(ins.B), int(ins.C), f.env); err != nil {
					return Null, err
				}
			} else {
				typeName := vm.asString(cv).V
				if err := vm.buildObjectVal(typeName, int(ins.B&^InstrMutBit), f.env, ins.B&InstrMutBit != 0); err != nil {
					return Null, err
				}
			}

		case OpIterInit:
			iter := vm.pop()
			// The iterState occupies this stack slot for the whole loop and never
			// escapes, so it is pooled per slot and reused rather than freshly
			// allocated + interned each iteration (see iterStateForSlot).
			s := len(vm.stack)
			st := vm.iterStateForSlot(s)
			switch iter.tag() {
			case tagList:
				st.list = vm.asList(iter)
			case tagStr:
				st.strBytes = []byte(vm.asString(iter).V)
			case tagEnumDef:
				st.enumCases = vm.enumCases(iter)
			case tagMap:
				st.mapObj = vm.asMap(iter)
			case tagRange:
				r := vm.asRange(iter)
				st.rng = r
				st.rangeIdx = r.Lo
			case tagFib:
				st.fib = iter.asFib()
			default:
				return Null, errorCannotIterate(iter)
			}
			vm.push(vm.iterPool[s].val)

		case OpIterNext:
			state := vm.asIterState(vm.peek())
			wantKey := ins.B == 1
			done := false
			if state.list != nil {
				if state.idx < len(state.list.Items) {
					if wantKey {
						vm.push(IntValue(int64(state.idx)))
					}
					vm.push(state.list.Items[state.idx])
					state.idx++
				} else {
					done = true
				}
			} else if state.enumCases != nil {
				if state.idx < len(state.enumCases) {
					if wantKey {
						vm.push(IntValue(int64(state.idx)))
					}
					vm.push(state.enumCases[state.idx])
					state.idx++
				} else {
					done = true
				}
			} else if state.strBytes != nil {
				// Yields one-BYTE strings, not codepoints: upstream's foreach.buzz
				// interpolates each element back together and compares to the original,
				// which bytes satisfy as well as runes did, and unlike runes they
				// survive arbitrary binary rather than decoding it to U+FFFD.
				if state.idx < len(state.strBytes) {
					if wantKey {
						vm.push(IntValue(int64(state.idx)))
					}
					vm.push(StringValue(string(state.strBytes[state.idx : state.idx+1])))
					state.idx++
				} else {
					done = true
				}
			} else if state.mapObj != nil {
				m := state.mapObj
				if state.idx < len(m.Keys) {
					if wantKey {
						vm.push(m.keyVals[state.idx]) // pre-built StringValue, zero alloc
					}
					vm.push(m.Vals[state.idx])
					state.idx++
				} else {
					done = true
				}
			} else if state.rng != nil {
				// Ranges are half-open: a..b yields the integers from a up to (but not
				// including) b, and descends when a > b. The iteration key is the
				// zero-based step count.
				r := state.rng
				if r.Lo <= r.Hi {
					if state.rangeIdx < r.Hi {
						if wantKey {
							vm.push(IntValue(state.rangeIdx - r.Lo))
						}
						vm.push(IntValue(state.rangeIdx))
						state.rangeIdx++
					} else {
						done = true
					}
				} else {
					if state.rangeIdx > r.Hi {
						if wantKey {
							vm.push(IntValue(r.Lo - state.rangeIdx))
						}
						vm.push(IntValue(state.rangeIdx))
						state.rangeIdx--
					} else {
						done = true
					}
				}
			} else if state.fib != nil {
				val, fdone, err := vm.fiberIterNext(state.fib)
				if err != nil {
					if vm.raiseHostError(err) {
						f = &vm.frames[len(vm.frames)-1] // refresh f/code: frames unwound
						code = f.chunk.Code
						continue
					}
					return Null, err
				}
				if fdone {
					done = true
				} else {
					if wantKey {
						vm.push(IntValue(int64(state.idx)))
					}
					vm.push(val)
					state.idx++
				}
			} else {
				done = true
			}
			if done {
				vm.pop() // pop iterState
				f.ip = int(ins.A)
			}

		case OpRange:
			hi := vm.pop()
			lo := vm.pop()
			if lo.tag() != tagInt || hi.tag() != tagInt {
				return Null, errorRangeOperands(lo, hi)
			}
			// Owned: an unowned slot here outlives the session, one per
			// execution of the range expression.
			vm.push(alloc(vm, tagRange, &rangeObj{Lo: lo.AsInt(), Hi: hi.AsInt()}))

		case OpIs:
			name := vm.asString(f.chunk.Consts[ins.A]).V
			val := vm.pop()
			// B's low bit marks a nullable annotation (`x is int?`). The compiler already
			// stripped the "?" and reduced the name, so this stays a flag test.
			vm.push(BoolValue((ins.B&1 == 1 && val.tag() == tagNull) || vm.inhabits(val, name, f, ins)))

		case OpMatchTest:
			cond := vm.pop()
			subject := vm.pop()
			hit, err := vm.matchTest(subject, cond)
			if err != nil {
				return Null, err
			}
			// A `<Node>` arm is an `is` test, so it carries the same identity check.
			if cond.tag() == tagType && subject.tag() != tagType {
				if ins.B&IsProtocolBit != 0 {
					hit = subject.Conforms(vm.asString(f.chunk.Consts[ins.A]).V)
				} else if hit {
					hit = vm.sameTypeDef(subject, f, ins.C)
				}
			}
			vm.push(BoolValue(hit))

		case OpAs:
			name := vm.asString(f.chunk.Consts[ins.A]).V
			val := vm.pop()
			if ins.B&1 == 1 {
				// `as?` is upstream's CHECKED cast, not a conversion: it yields the value
				// when it already inhabits the type and null when it does not. Routing it
				// through buzzCast instead made `12 as? str` answer "12" rather than null,
				// because that helper coerces. Bare `as` below keeps coercing, which is a
				// gopherbuzz divergence its own testdata relies on (3.9 as int == 3).
				if vm.inhabits(val, name, f, ins) {
					vm.push(val)
				} else {
					vm.push(Null)
				}
				break
			}
			result, err := vm.buzzCast(val, name)
			if err != nil {
				if vm.raiseCast(err) {
					f = &vm.frames[len(vm.frames)-1] // refresh f/code: frames unwound
					code = f.chunk.Code
					continue
				}
				return Null, err
			}
			vm.push(result)

		case OpTryBegin:
			vm.catchStack = append(vm.catchStack, catchEntry{
				frameIdx: len(vm.frames) - 1,
				stackLen: len(vm.stack),
				catchIP:  int(ins.A),
			})

		case OpTryEnd:
			if len(vm.catchStack) > 0 {
				vm.catchStack = vm.catchStack[:len(vm.catchStack)-1]
			}

		case OpThrow:
			errVal := vm.pop()
			if len(vm.catchStack) == 0 {
				return Null, errorUncaught(errVal)
			}
			entry := vm.catchStack[len(vm.catchStack)-1]
			vm.catchStack = vm.catchStack[:len(vm.catchStack)-1]
			// Unwind frames back to the try handler frame.
			vm.frames = vm.frames[:entry.frameIdx+1]
			vm.stack = vm.stack[:entry.stackLen]
			f = &vm.frames[len(vm.frames)-1] // refresh f/code: frames unwound
			code = f.chunk.Code
			f.ip = entry.catchIP
			vm.push(errVal) // catch body receives the error value on top of stack

		case OpYield:
			val := vm.pop()
			// The yield expression evaluates to the yielded value itself, matching
			// upstream Buzz: `final a = yield 7;` binds a == 7 after the fiber is
			// resumed. (Upstream resume passes no separate value back in; the
			// expression result is the value that was yielded.) Push it as the result
			// that the instruction after OpYield reads on the next Exec.
			vm.push(val)
			if vm.isFiber {
				// Fiber context: suspend. Frames+stack (including the value just
				// pushed) are preserved; the next Exec() continues past this instruction.
				return Null, &yieldSignal{value: val}
			}
			// Non-fiber context: yield is dismissed per upstream semantics — the value
			// is already on the stack as the expression result, execution continues.

		case OpFiber:
			// stack: fn arg0…argN → suspended fib
			argc := int(ins.A)
			args := make([]Value, argc)
			for i := argc - 1; i >= 0; i-- {
				args[i] = vm.pop()
			}
			fn := vm.pop()
			if fn.tag() != tagFun {
				return Null, fmt.Errorf("buzz: '&' requires a Buzz function, got %s", fn.buzzKind())
			}
			fibVM := newFiberVM(vm)
			if err := fibVM.Call(fn, args); err != nil {
				return Null, err
			}
			vm.push(vm.allocFib(&fibObj{vm: fibVM, status: fibSuspended}))

		case OpBuildStr:
			// optimization: build the interpolation into the per-VM strScratch byte
			//   buffer, then string()-copy out once. A single pass over the A stack
			//   values already eliminated the A-1 intermediate strObj allocations a
			//   chained OpAdd would make; reusing strScratch across calls now also
			//   eliminates the per-call strings.Builder backing allocation, so a
			//   loop that interpolates pays one (amortised) buffer growth instead of
			//   a fresh heap alloc each iteration. The final string([]byte) is the
			//   only remaining allocation and is unavoidable (the result must own
			//   its bytes — strScratch is overwritten on the next call).
			//   measured: see bench/buildstr.txt (BenchmarkStringInterp).
			//   trade-off: strScratch is retained for the VM's lifetime, sized to the
			//     largest interpolation seen — bounded and reclaimed with the VM.
			//   assumes: the produced string copies its bytes (string(buf) does), so
			//     overwriting strScratch on the next OpBuildStr is safe.
			n := int(ins.A)
			parts := vm.stack[len(vm.stack)-n:]
			// A long leading str is the accumulator of `s = "{s}{x}"`, and
			// appendString extends it. A short one stays here: routing it
			// through cost BenchmarkStringInterp 12%.
			first := Null
			buf := vm.strScratch[:0]
			for i, p := range parts {
				switch p.tag() {
				case tagStr:
					s := vm.asString(p)
					if i == 0 && (ins.B != 0 || s.buf != nil || len(s.V) >= strBufThreshold) {
						first = p
						continue
					}
					buf = append(buf, s.V...)
				case tagInt:
					// optimization: an int part is formatted into the scratch buffer.
					//   measured: BenchmarkStringInterp 7.55 to 6.53 us/op (median, n=8).
					//   trade-off: the int format lives here and in Value.String.
					buf = strconv.AppendInt(buf, int64(p.num()), 10)
				default:
					buf = append(buf, p.String()...)
				}
			}
			vm.strScratch = buf // retain the (possibly grown) backing array
			vm.stack = vm.stack[:len(vm.stack)-n]
			if first.tag() == tagStr {
				if ins.B != 0 {
					vm.push(vm.accumulate(f, first, buf))
				} else {
					vm.push(vm.appendString(first, buf))
				}
			} else {
				vm.push(vm.newString(string(buf)))
			}

		case OpBinLC:
			// optimization: fused GetLocal;LoadConst;<binop>. Reads the local and the
			//   constant directly — eliminating two pushes, two pops, and two switch
			//   dispatches per occurrence — then runs the SAME polymorphic op as the
			//   unfused form, so it stays correct when an any-typed operand defeats
			//   the static type the checker inferred.
			//   A = slot; B = const index (low 24 bits) | sub-opcode (high 8 bits).
			//   C == 0 (3-instruction fusion): skip two OpNops, push result (or absorb
			//     a following SetLocal at runtime when dst==src1).
			//   C > 0 (4-instruction register form, Pass 1C): skip three OpNops and
			//     write the result directly to stack[frame.base + C - 1]; the SetLocal
			//     was absorbed at compile time so no runtime check is needed.
			//   optimization (P1-M5): bit 31 of B = "both operands are statically proven
			//     int" (set by FusePeephole when OpGetLocal.B==sInt && const is tagInt).
			//     When set, skip the two runtime tag comparisons entirely — sub-opcode
			//     is still in bits 30-24, masked with 0x7F; const index in bits 23-0.
			bothInt := ins.B < 0 // bit 31
			sub := OpCode(uint32(ins.B) >> 24 & 0x7F)
			left := vget(vm.stack, f.base+int(ins.A))
			right := vget(f.chunk.Consts, int(ins.B&0xFFFFFF))
			dst := ins.C
			if dst > 0 {
				f.ip += 3
			} else {
				f.ip += 2
			}
			if bothInt || (left.tag() == tagInt && right.tag() == tagInt) {
				a, b := int64(left.num()), int64(right.num())
				switch sub {
				case OpAdd:
					r := IntValue(a + b)
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = r
					} else if code[f.ip].Op == OpSetLocal && code[f.ip].A == ins.A {
						vm.stack[f.base+int(ins.A)] = r
						f.ip++
					} else {
						vm.push(r)
					}
					continue
				case OpSub:
					r := IntValue(a - b)
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = r
					} else if code[f.ip].Op == OpSetLocal && code[f.ip].A == ins.A {
						vm.stack[f.base+int(ins.A)] = r
						f.ip++
					} else {
						vm.push(r)
					}
					continue
				case OpMul:
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = IntValue(a * b)
					} else {
						vm.push(IntValue(a * b))
					}
					continue
				case OpLess:
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = BoolValue(a < b)
					} else {
						vm.push(BoolValue(a < b))
					}
					continue
				case OpLessEqual:
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = BoolValue(a <= b)
					} else {
						vm.push(BoolValue(a <= b))
					}
					continue
				case OpGreater:
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = BoolValue(a > b)
					} else {
						vm.push(BoolValue(a > b))
					}
					continue
				case OpGreaterEqual:
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = BoolValue(a >= b)
					} else {
						vm.push(BoolValue(a >= b))
					}
					continue
				case OpEqual:
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = BoolValue(a == b)
					} else {
						vm.push(BoolValue(a == b))
					}
					continue
				case OpNotEqual:
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = BoolValue(a != b)
					} else {
						vm.push(BoolValue(a != b))
					}
					continue
				case OpMod, OpDiv:
					r, err := intArith(sub, a, b)
					if err != nil {
						return Null, err
					}
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = r
					} else {
						vm.push(r)
					}
					continue
				}
			}
			// optimization: float+float fast path for the fused superinstruction — the
			// float kernels' inner-loop locals (Mandelbrot zx/zy, NBody accumulators)
			// land here. floatBinop returns ok==false for OpMod / float divide-by-zero,
			// which fall through to applyBinop so arith() reports the exact error.
			if left.tag() == tagFloat && right.tag() == tagFloat {
				if r, ok := floatBinop(sub, left.AsFloat(), right.AsFloat()); ok {
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = r
					} else if code[f.ip].Op == OpSetLocal && code[f.ip].A == ins.A {
						vm.stack[f.base+int(ins.A)] = r
						f.ip++
					} else {
						vm.push(r)
					}
					continue
				}
			}
			r, err := applyBinop(vm, sub, left, right)
			if err != nil {
				return Null, err
			}
			if dst > 0 {
				vm.stack[f.base+int(dst-1)] = r
			} else {
				vm.push(r)
			}

		case OpBinLL:
			// optimization: fused GetLocal;GetLocal;<binop>. Reads both locals directly,
			// eliminating two pushes, two pops, and two switch dispatches per use.
			//   A = left slot; B = right slot (low 16 bits) | sub-opcode (high 16 bits).
			//   C == 0 (3-instruction fusion): skip two OpNops, push result (or absorb
			//     a following SetLocal at runtime when dst==src1).
			//   C > 0 (4-instruction register form, Pass 1L): skip three OpNops and
			//     write the result directly to stack[frame.base + C - 1]; the SetLocal
			//     was absorbed at compile time so no runtime check is needed.
			//   optimization (P1-M5): bit 31 of B = "both operands are statically proven
			//     int" (set by FusePeephole when both OpGetLocal.B==sInt). When set,
			//     skip the two runtime tag comparisons; sub-op masked with 0x7FFF.
			bothInt := ins.B < 0 // bit 31
			sub := OpCode(uint32(ins.B) >> 16 & 0x7FFF)
			left := vget(vm.stack, f.base+int(ins.A))
			right := vget(vm.stack, f.base+int(ins.B&0xFFFF))
			dst := ins.C
			if dst > 0 {
				f.ip += 3
			} else {
				f.ip += 2
			}
			if bothInt || (left.tag() == tagInt && right.tag() == tagInt) {
				a, b := int64(left.num()), int64(right.num())
				switch sub {
				case OpAdd:
					r := IntValue(a + b)
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = r
					} else if code[f.ip].Op == OpSetLocal && code[f.ip].A == ins.A {
						vm.stack[f.base+int(ins.A)] = r
						f.ip++
					} else {
						vm.push(r)
					}
					continue
				case OpSub:
					r := IntValue(a - b)
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = r
					} else if code[f.ip].Op == OpSetLocal && code[f.ip].A == ins.A {
						vm.stack[f.base+int(ins.A)] = r
						f.ip++
					} else {
						vm.push(r)
					}
					continue
				case OpMul:
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = IntValue(a * b)
					} else {
						vm.push(IntValue(a * b))
					}
					continue
				case OpLess:
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = BoolValue(a < b)
					} else {
						vm.push(BoolValue(a < b))
					}
					continue
				case OpLessEqual:
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = BoolValue(a <= b)
					} else {
						vm.push(BoolValue(a <= b))
					}
					continue
				case OpGreater:
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = BoolValue(a > b)
					} else {
						vm.push(BoolValue(a > b))
					}
					continue
				case OpGreaterEqual:
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = BoolValue(a >= b)
					} else {
						vm.push(BoolValue(a >= b))
					}
					continue
				case OpEqual:
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = BoolValue(a == b)
					} else {
						vm.push(BoolValue(a == b))
					}
					continue
				case OpNotEqual:
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = BoolValue(a != b)
					} else {
						vm.push(BoolValue(a != b))
					}
					continue
				case OpMod, OpDiv:
					r, err := intArith(sub, a, b)
					if err != nil {
						return Null, err
					}
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = r
					} else {
						vm.push(r)
					}
					continue
				}
			}
			// optimization: float+float fast path for the fused superinstruction — the
			// float kernels' inner-loop locals (Mandelbrot zx/zy, NBody accumulators)
			// land here. floatBinop returns ok==false for OpMod / float divide-by-zero,
			// which fall through to applyBinop so arith() reports the exact error.
			if left.tag() == tagFloat && right.tag() == tagFloat {
				if r, ok := floatBinop(sub, left.AsFloat(), right.AsFloat()); ok {
					if dst > 0 {
						vm.stack[f.base+int(dst-1)] = r
					} else if code[f.ip].Op == OpSetLocal && code[f.ip].A == ins.A {
						vm.stack[f.base+int(ins.A)] = r
						f.ip++
					} else {
						vm.push(r)
					}
					continue
				}
			}
			r, err := applyBinop(vm, sub, left, right)
			if err != nil {
				return Null, err
			}
			if dst > 0 {
				vm.stack[f.base+int(dst-1)] = r
			} else {
				vm.push(r)
			}

		case OpCmpLC:
			// optimization: fused GetLocal;LoadConst;<cmp>;JumpFalse.
			//   A = local slot; B = const-pool index (low 24)|cmp-op (high 8).
			//   Jump target is in code[f.ip].A (the first absorbed OpNop); skip 3 NOPs.
			sub := OpCode(uint32(ins.B) >> 24)
			left := vget(vm.stack, f.base+int(ins.A))
			right := vget(f.chunk.Consts, int(ins.B&0xFFFFFF))
			target := int(code[f.ip].A)
			f.ip += 3 // skip 3 OpNop slots
			var cond bool
			if left.tag() == tagInt && right.tag() == tagInt {
				a, b := int64(left.num()), int64(right.num())
				switch sub {
				case OpLess:
					cond = a < b
				case OpLessEqual:
					cond = a <= b
				case OpGreater:
					cond = a > b
				case OpGreaterEqual:
					cond = a >= b
				case OpEqual:
					cond = a == b
				case OpNotEqual:
					cond = a != b
				}
			} else if left.tag() == tagFloat && right.tag() == tagFloat {
				// optimization: float loop-condition fast path (e.g. `while (x < 10.0)`),
				// mirroring the int arm — skips applyBinopâcompareâasNumeric.
				a, b := left.AsFloat(), right.AsFloat()
				switch sub {
				case OpLess:
					cond = a < b
				case OpLessEqual:
					cond = a <= b
				case OpGreater:
					cond = a > b
				case OpGreaterEqual:
					cond = a >= b
				case OpEqual:
					cond = a == b
				case OpNotEqual:
					cond = a != b
				}
			} else {
				r, err := applyBinop(vm, sub, left, right)
				if err != nil {
					return Null, err
				}
				cond = r.Bool()
			}
			if !cond {
				f.ip = target
			}

		case OpCheckType:
			// Assert the narrowed value's runtime type (peek, leave it for the store
			// that follows). Inserted by the compiler where an any-typed value enters
			// a typed slot, so a mistyped any fails with a clear error instead of
			// silently corrupting a slot a later read trusts.
			v := vm.peek()
			ok := false
			switch ins.A {
			case CheckInt:
				ok = v.tag() == tagInt
			case CheckFloat:
				ok = v.tag() == tagFloat
			case CheckStr:
				ok = v.tag() == tagStr
			case CheckBool:
				ok = v.tag() == tagBool
			case CheckNonNull:
				ok = v.tag() != tagNull
			}
			if !ok {
				return Null, errorCheckType(ins.A, v)
			}

		default:
			// Cold-opcode arm. The bitwise family has no case of its own (a new
			// case body costs the whole suite 25-55% — README, "Performance
			// design"), so it rides the jump table's fall-through into a
			// //go:noinline helper, which also reports a genuinely unknown opcode.
			if err := vm.execCold(ins); err != nil {
				if vm.raiseCast(err) {
					f = &vm.frames[len(vm.frames)-1] // refresh f/code: frames unwound
					code = f.chunk.Code
					continue
				}
				return Null, err
			}
		}
	}
}

// Dispatch-loop error constructors. Each is //go:noinline so the fmt.Errorf
// call — and the []any boxing + string-conversion temporaries it needs — lives
// in the helper's frame rather than inline in Exec. Exec is one ~37 KB function
// whose stack frame is sized by the union of every case's locals, and it sits at
// a register-pressure cliff (a stray hoisted slice header measurably regressed
// the suite), so keeping these cold formatting paths out of its body shrinks the
// frame the hot dispatch loop runs under. This is the Go-expressible form of the
// hot/cold splitting the Deegen interpreter does via LLVM — the only layout lever
// Go gives you is moving cold code into separate functions.
//
// measured: Exec text 36786→34226 B, frame locals 0x3f0→0x3a8; BenchmarkFib
//
//	-3.70%, BenchmarkMethodCall -7.47% (benchstat n=10, p=0.000, amd64); the
//	call/return-heavy handlers (OpCall/OpReturn/OpInvoke) benefit most as the
//	freed frame relieves register pressure they shared with the cold paths.
//	Arithmetic-loop benches (LoopSum/LoopEq/Call) unchanged, as expected.
//	trade-off: error paths now pay one non-inlined call — they are cold by
//	construction (type errors, undefined names, overflow), never on a hot path.
//
//go:noinline
func errorUndefinedVar(name string) error {
	return fmt.Errorf("buzz: undefined variable %q", name)
}

//go:noinline
func errorAssignUndefined(name string) error {
	return fmt.Errorf("buzz: cannot assign to undefined variable %q", name)
}

//go:noinline
func errorCannotNegate(v Value) error { return fmt.Errorf("buzz: cannot negate %s", v.buzzKind()) }

//go:noinline
func errorCannotBitwise(op OpCode, v Value) error {
	return fmt.Errorf("buzz: cannot apply %q to %s: bitwise operators require int operands",
		opSymbol(op), v.buzzKind())
}

//go:noinline
func errorNoChunk() error { return fmt.Errorf("buzz: function has no compiled chunk") }

//go:noinline
func errorNotCallable(v Value) error { return fmt.Errorf("buzz: %s is not callable", v.buzzKind()) }

// errorUnknownMethod reports a call to a member the receiver does not have, at the
// call's source line: the checker cannot catch it when the receiver is untyped.
//
//go:noinline
func errorUnknownMethod(f *frame, receiver Value, name string) error {
	msg := fmt.Sprintf("unknown method %s on %s", name, receiver.buzzKind())
	line := f.chunk.lineAt(f.ip - 1)
	switch {
	case line == 0:
		return fmt.Errorf("buzz: %s", msg)
	case f.chunk.SourceFile != "":
		return fmt.Errorf("buzz: %s:%d: %s", f.chunk.SourceFile, line, msg)
	}
	return fmt.Errorf("buzz: line %d: %s", line, msg)
}

// hasStoredKey reports whether receiver is a map holding name, so a null found
// there is a stored value rather than a missing method.
func hasStoredKey(vm *VM, receiver Value, name string) bool {
	if receiver.tag() != tagMap {
		return false
	}
	_, ok := vm.asMap(receiver).get(name)
	return ok
}

// enumFromValue implements `Suit(v)`, the reverse of `Suit.hearts.value`: it
// returns the case whose value equals v, or null if none does. The result is
// optional precisely because the lookup can miss.
func (vm *VM) enumFromValue(enum Value, args []Value) (Value, error) {
	if len(args) != 1 {
		return Null, fmt.Errorf("buzz: enum %s takes exactly one value, got %d", vm.asEnumDef(enum).Name, len(args))
	}
	for i, cv := range vm.asEnumDef(enum).Values {
		if valuesEqual(cv, args[0]) {
			return vm.enumCase(enum, i), nil
		}
	}
	return Null, nil
}

//go:noinline
func errorCannotIterate(v Value) error {
	return fmt.Errorf("buzz: cannot iterate over %s", v.buzzKind())
}

// fiberIterNext drives one step of `foreach (x in &fib())`: it resumes the fiber
// and reports the next yielded value, or done=true once the fiber completes
// without yielding. It mirrors session.builtinResume but stays in-package so
// OpIterNext needs only a small branch plus this out-of-line call (keeping the
// resume machinery out of Exec's hot switch — see README on the I-cache budget).
//
//go:noinline
func (vm *VM) fiberIterNext(f *fibObj) (Value, bool, error) {
	if f.status == fibDone {
		return Null, true, f.err
	}
	f.vm.SetContext(vm.ctx)
	f.status = fibRunning
	res, err := f.vm.Exec()
	if err != nil {
		if ys, ok := err.(*yieldSignal); ok {
			f.status = fibSuspended
			return ys.value, false, nil
		}
		f.status = fibDone
		f.err = err
		return Null, true, err
	}
	f.status = fibDone
	f.returnVal = res
	return Null, true, nil
}

// iterStateForSlot returns the pooled iterState for stack slot s, reset for a
// fresh iteration. The object — and its single global-heap interning — is created
// lazily the first time a foreach runs at that slot and reused for every later
// foreach there.
//
// Reuse is safe because no two live iterStates ever share a slot: the value stack
// holds one value per slot, and a loop keeps its iterState parked at slot s until
// it ends (nested loops and nested calls run at strictly higher slots). Early
// exits (break/return/throw) abandon the slot's value by truncating the stack
// without releasing the pool entry; the next foreach at slot s just resets and
// reuses the pooled object. The full reset (*obj = iterStateObj{}) also drops the
// reference to the previously iterated collection, so the pool retains at most
// one collection per slot — strictly less than the old path, which pinned every
// iterState (and its collection) in the never-freed global heap.
func (vm *VM) iterStateForSlot(s int) *iterStateObj {
	for len(vm.iterPool) <= s {
		vm.iterPool = append(vm.iterPool, iterSlot{})
	}
	slot := &vm.iterPool[s]
	if slot.obj == nil {
		slot.obj = &iterStateObj{}
		slot.val = vm.allocIterState(slot.obj)
	}
	*slot.obj = iterStateObj{}
	return slot.obj
}

//go:noinline
func errorRangeOperands(lo, hi Value) error {
	return fmt.Errorf("buzz: range operands must be int, got %s..%s", lo.buzzKind(), hi.buzzKind())
}

//go:noinline
func errorUncaught(v Value) error {
	return &uncaughtError{value: v, msg: "buzz: uncaught error: " + v.String()}
}

// uncaughtError is a throw its own VM did not catch. A parent VM
// resuming the fiber catches the value itself, with its type.
// The message is rendered at the throw: the value may be released
// before anyone reads Error.
type uncaughtError struct {
	value Value
	msg   string
}

func (e *uncaughtError) Error() string { return e.msg }

// ThrownValue returns the value err threw, when err is a throw no try caught. A
// host that wrapped the throw made an error of its own, which answers false.
func ThrownValue(err error) (Value, bool) {
	if ue, ok := err.(*uncaughtError); ok {
		return ue.value, true
	}
	return Null, false
}

// NativeTypeKey identifies a native type across import aliases.
// A Buzz identifier cannot shadow this binding.
func NativeTypeKey(qualifiedName string) string { return "\x00native:" + qualifiedName }

// caughtValue renders a host error as the value a `catch` binds.
//
// An ordinary error becomes its message, which is what upstream Buzz does and what this
// package's conformance fixtures pin: a host failure surfaces as a str. Changing that for
// every error would make this VM disagree with the language it implements, for the
// convenience of one embedder.
//
// An error implementing StructuredError becomes a MAP instead. That is the embedder's
// opt-in: it decides which of its errors carry identity worth branching on, and gets a
// value a caller can index rather than a sentence to substring-match. An embedder wanting
// EVERY error indexable makes every error implement the interface; that uniformity is its
// policy to set, not this VM's.
//
// "message" is filled from Error() when the embedder omits it, so a caught map is always
// printable.
//
// A throw from another VM is caught as the value thrown. A host that
// wrapped one keeps its wrapping message.
func (vm *VM) caughtValue(env *Env, err error) Value {
	if thrown, ok := ThrownValue(err); ok {
		return thrown
	}
	var se StructuredError
	if !errors.As(err, &se) {
		return StringValue(err.Error())
	}
	fields := se.BuzzError()
	if len(fields) == 0 {
		return StringValue(err.Error())
	}
	if _, ok := fields["message"]; !ok {
		fields = withMessage(fields, err.Error())
	}
	// A TypedError presents as a real object so a typed catch can select it; anything
	// else stays a map, which is all `catch (e)` ever needed.
	var te TypedError
	if errors.As(err, &te) && te.BuzzErrorType() != "" {
		name := te.BuzzErrorType()
		if bound, ok := env.get(NativeTypeKey(name)); ok && bound.tag() == tagObjectDef {
			// A typed catch compares definition pointers. Resolve the host's exact
			// namespace binding and lay out fields in declaration order.
			def := vm.asObjectDef(bound)
			values := make([]Value, len(def.Fields))
			for i, field := range def.Fields {
				values[i] = Null
				if value, found := fields[field.Name]; found {
					values[i] = StringValue(value)
				}
			}
			return heapValue(tagObject, &objectInst{Def: def, Fields: values})
		}
		return errorObjectValue(name, fields)
	}
	m := NewMap()
	for k, v := range fields {
		m.MapSet(k, StringValue(v))
	}
	return m
}

// withMessage returns fields plus a "message" entry, without mutating the map the
// embedder handed back.
func withMessage(fields map[string]string, msg string) map[string]string {
	out := make(map[string]string, len(fields)+1)
	for k, v := range fields {
		out[k] = v
	}
	out["message"] = msg
	return out
}

// errorObjectValue builds a one-off object instance of typeName carrying fields, so
// `is typeName` holds for it. The definition is synthesized here rather than looked
// up: a host error's type exists to be CAUGHT, and requiring the embedder to also
// declare it in Buzz source would make a typed raise a two-place change.
//
// Field order is sorted so the instance is deterministic across runs (a Go map has
// none), which keeps a debug rendering and a bytecode round-trip stable.
func errorObjectValue(typeName string, fields map[string]string) Value {
	names := make([]string, 0, len(fields))
	for k := range fields {
		names = append(names, k)
	}
	sort.Strings(names)
	def := &objectDefObj{Name: typeName}
	vals := make([]Value, len(names))
	for i, n := range names {
		def.Fields = append(def.Fields, ast.ObjField{Name: n})
		vals[i] = StringValue(fields[n])
	}
	return heapValue(tagObject, &objectInst{Def: def, Fields: vals})
}

//go:noinline
func errorUnknownOpcode(op OpCode) error { return fmt.Errorf("buzz: unknown opcode %d", op) }

//go:noinline
func errorCheckType(code int32, v Value) error {
	switch code {
	case CheckNonNull:
		return fmt.Errorf("buzz: force-unwrap of null value")
	}
	want := "value"
	switch code {
	case CheckInt:
		want = "int"
	case CheckFloat:
		want = "double"
	case CheckStr:
		want = "str"
	case CheckBool:
		want = "bool"
	}
	return fmt.Errorf("buzz: expected %s, got %s", want, v.buzzKind())
}

// enterFun pushes a new frame for a Buzz function call. The caller has already
// laid the callee's arguments on the stack at [base, base+argCount); base is the
// frame's register-window origin, retSP is the stack index to restore on return,
// and this is the receiver bound into frame.this (Null for a plain function).
//
// Shared by OpCall and OpInvoke so the method fast path and the ordinary call
// path build identical frames — OpInvoke just supplies an explicit receiver and
// an already-resolved *funObj, avoiding the bound-funObj allocation getMember
// would otherwise make. The caller refreshes its hoisted f/code after this
// returns (the frames slice may have grown).
//
// optimization: the register-window growth (the make+copy+nil-fill that only fires
//
//	when the callee's window doesn't fit in the current stack length) lives in
//	growWindow, marked noinline, so enterFun stays small enough for the inliner
//	to fold it into the OpCall/OpInvoke dispatch arms. Keeping enterFun inlinable
//	is what holds the hot recursive-call path (BenchmarkFib) at parity after the
//	OpCall refactor — an out-of-line call per invocation measured ~+3% on Fib.
//	measured: see bench/methodcall.txt.
func (vm *VM) enterFun(fn *funObj, base, retSP int, this Value) error {
	if fn.Chunk == nil {
		return fmt.Errorf("buzz: function has no compiled chunk")
	}
	if vm.depth+len(vm.frames) >= maxFrames {
		return ErrStackOverflow
	}
	if err := vm.checkCancel(); err != nil {
		return err
	}
	need := base + fn.Chunk.LocalCount
	if need > len(vm.stack) {
		vm.growWindow(need)
	} else {
		vm.stack = vm.stack[:need] // truncate extra args if any
	}
	vm.frames = append(vm.frames, frame{
		chunk: fn.Chunk,
		ip:    0,
		env:   fn.Env,
		fun:   fn,
		base:  base,
		retSP: retSP,
		this:  this,
	})
	return nil
}

// growWindow extends the operand stack to length need, reallocating if it
// outgrows cap, and nil-fills the newly exposed slots. Split out of enterFun
// (and marked noinline) so the common in-place case keeps enterFun inlinable;
// this branch fires only when a callee's register window doesn't fit.
//
//go:noinline
func (vm *VM) growWindow(need int) {
	stackLen := len(vm.stack)
	if need > cap(vm.stack) {
		ns := make([]Value, need, need*2)
		copy(ns, vm.stack[:stackLen])
		vm.stack = ns
	} else {
		vm.stack = vm.stack[:need]
	}
	for i := stackLen; i < need; i++ {
		vm.stack[i] = Null
	}
}

// call dispatches a function call. Used by external callers (CallValue, eval).
// Unlike OpCall, this pushes args explicitly since they're not already on the stack.
func (vm *VM) Call(callee Value, args []Value) error {
	switch callee.tag() {
	case tagDirect:
		result, err := vm.callOutsideExec(callee, args)
		if err != nil {
			return err
		}
		vm.adopt(result)
		vm.push(result)
		return nil

	case tagFun:
		return vm.pushFrame(vm.asFun(callee), args)

	default:
		return fmt.Errorf("buzz: %s is not callable", callee.buzzKind())
	}
}

// pushFrame pushes fn's frame for Exec to run. Unlike Call it never hands
// args to a host function, so args does not escape.
func (vm *VM) pushFrame(fn *funObj, args []Value) error {
	if fn.Chunk == nil {
		return fmt.Errorf("buzz: function has no compiled chunk")
	}
	if vm.depth+len(vm.frames) >= maxFrames {
		return ErrStackOverflow
	}
	base := len(vm.stack)
	// Push args into slot positions 0..argCount-1
	for _, arg := range args {
		vm.push(arg)
	}
	// Pre-allocate remaining local slots
	localCount := fn.Chunk.LocalCount
	for i := len(args); i < localCount; i++ {
		vm.push(Null)
	}
	// Receiver rides in frame.this, not a per-call Env — see OpCall.
	vm.frames = append(vm.frames, frame{
		chunk: fn.Chunk,
		ip:    0,
		env:   fn.Env,
		fun:   fn,
		base:  base,
		retSP: base, // truncate back to base on return (no callee on stack)
		this:  fn.This,
	})
	return nil
}

// Invoke runs receiver.name(args) to completion: the embedder's OpInvoke, resolving
// through getMember as OpInvoke's slow path does. The call site is where Buzz checks
// the method exists and the argument count, and an embedder skips it, so both are
// checked here rather than leaving a short argument list to run with Null parameters.
// Like Call it needs a VM with no frames of its own.
func (vm *VM) Invoke(receiver Value, name string, args []Value) (Value, error) {
	callee, err := getMember(vm, receiver, name)
	if err != nil {
		return Null, err
	}
	switch callee.tag() {
	case tagFun:
		fn := vm.asFun(callee)
		if fn.Chunk == nil {
			return Null, fmt.Errorf("buzz: method %s has no compiled chunk", name)
		}
		if want := len(fn.Chunk.Params); len(args) != want {
			return Null, fmt.Errorf("buzz: method %s on %s takes %d argument(s), got %d", name, receiver.buzzKind(), want, len(args))
		}
		if err := vm.Call(callee, args); err != nil {
			return Null, err
		}
		return vm.Exec()
	case tagDirect:
		// A builtin or a host closure runs in place and leaves no frame for Exec.
		result, err := vm.callOutsideExec(callee, args)
		if err != nil {
			return Null, err
		}
		vm.adopt(result)
		return result, nil
	}
	if callee.IsNull() && !hasStoredKey(vm, receiver, name) {
		return Null, fmt.Errorf("buzz: unknown method %s on %s", name, receiver.buzzKind())
	}
	return Null, errorNotCallable(callee)
}

// buildObjectDef pops (name, closure) pairs and creates an objectDefObj. The
// static-field (name, value) pairs sit above them on the stack, so they come off
// first (see compileObjectDecl).
func (vm *VM) buildObjectDef(decl *ast.ObjectDecl, methodCount, staticFieldCount int, env *Env) error {
	statics := make([]staticFieldEntry, staticFieldCount)
	for i := staticFieldCount - 1; i >= 0; i-- {
		val := vm.pop()
		name := vm.pop()
		if name.tag() != tagStr {
			return fmt.Errorf("buzz: object static field name is not a string")
		}
		statics[i] = staticFieldEntry{Name: vm.asString(name).V, Val: val}
	}
	type method struct {
		name string
		fun  *funObj
	}
	methods := make([]method, methodCount)
	for i := methodCount - 1; i >= 0; i-- {
		fn := vm.pop()
		if fn.tag() != tagFun {
			return fmt.Errorf("buzz: object method is not a function")
		}
		name := vm.pop()
		if name.tag() != tagStr {
			return fmt.Errorf("buzz: object method name is not a string")
		}
		methods[i] = method{vm.asString(name).V, vm.asFun(fn)}
	}
	def := &objectDefObj{
		Name:         decl.Name,
		Fields:       decl.Fields,
		StaticFields: statics,
		Conforms:     decl.Conforms,
		Env:          env,
	}
	// Emitted closures align by index with decl.Methods minus its extern methods,
	// which emit nothing (see compileObjectDecl), so route each into the instance
	// vtable or the statics table accordingly.
	declared := make([]*ast.FunDecl, 0, len(decl.Methods))
	for _, m := range decl.Methods {
		if !m.IsExtern {
			declared = append(declared, m)
		}
	}
	for i, m := range methods {
		entry := methodEntry{Name: m.name, Fn: m.fun}
		if i < len(declared) && declared[i].IsStatic {
			def.Statics = append(def.Statics, entry)
		} else {
			def.Methods = append(def.Methods, entry)
		}
	}
	vm.push(vm.allocObjectDef(def))
	return nil
}

// buildObjectVal pops (name, value) pairs and creates an objectInst with flat field storage.
func (vm *VM) buildObjectVal(typeName string, fieldCount int, env *Env, mut bool) error {
	type fieldPair struct {
		name string
		val  Value
	}
	pairs := make([]fieldPair, fieldCount)
	for i := fieldCount - 1; i >= 0; i-- {
		val := vm.pop()
		name := vm.pop()
		if name.tag() != tagStr {
			return fmt.Errorf("buzz: object field name is not a string")
		}
		pairs[i] = fieldPair{vm.asString(name).V, val}
	}
	defVal, ok := env.get(typeName)
	if !ok {
		return fmt.Errorf("buzz: unknown object type %q", typeName)
	}
	if defVal.tag() != tagObjectDef {
		return fmt.Errorf("buzz: %q is not an object type", typeName)
	}
	def := vm.asObjectDef(defVal)
	flatFields := make([]Value, len(def.Fields))
	for i := range flatFields {
		flatFields[i] = Null // NaN-box zero value is float 0.0, not Null
	}
	for _, p := range pairs {
		if j := def.fieldIndex(p.name); j >= 0 {
			flatFields[j] = p.val
		}
	}
	inst := &objectInst{Def: def, Fields: flatFields, Mut: mut}
	vm.trackCollectable(inst)
	vm.push(vm.allocObject(inst))
	// After the push, never before: a sweep cannot see an instance that is not yet
	// on the stack, and would collect the one just built.
	return vm.maybeCollect()
}

// raiseHostError implements throw semantics for an error returned by a host
// (Go-side) callable: like upstream Buzz's `!>` errors, a host failure is a
// catchable Buzz error, not a VM abort. It unwinds to the innermost active try
// handler — exactly OpThrow's discipline — and delivers the message as a str
// for the catch body. It reports false, leaving all state untouched, when no
// handler is active or the error is a control-flow sentinel (fiber yield,
// context cancellation), which must keep propagating to the embedder.
// Callers must refresh their cached frame/code pointers on true.
func (vm *VM) raiseHostError(err error) bool {
	// Filter control-flow sentinels first: a fiber yield or a context cancellation
	// must keep propagating to the embedder and is not a fault. (Reordered ahead of
	// the catch-stack check below; both branches still return false, so the raise
	// decision is unchanged: only the fault hook now sees genuine host errors.)
	if _, ok := err.(*yieldSignal); ok {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	// An overflow in a nested VM raises as the direct path raises it.
	if errors.Is(err, ErrStackOverflow) {
		return vm.raiseStackOverflow(err)
	}
	// A genuine host error, whether or not a handler catches it below.
	if vm.faultHook != nil {
		vm.faultHook(FaultHostError)
	}
	if len(vm.catchStack) == 0 {
		return false
	}
	caught := vm.caughtValue(vm.unwindToCatch().env, err)
	vm.adopt(caught)
	vm.push(caught)
	return true
}

// raiseStackOverflow throws ErrStackOverflow into Buzz with its own message,
// however a nested VM or host callable wrapped err. It reports false, touching
// nothing, for any other error or with no handler. Callers must refresh their
// cached frame/code pointers on true.
//
//go:noinline
func (vm *VM) raiseStackOverflow(err error) bool {
	if !errors.Is(err, ErrStackOverflow) || len(vm.catchStack) == 0 {
		return false
	}
	vm.unwindToCatch()
	vm.push(StringValue(ErrStackOverflow.Error()))
	return true
}

// raiseCast throws a castError into Buzz; the catch binds its message. It
// reports false, touching nothing, for any other error or with no handler.
// Callers must refresh their cached frame/code pointers on true.
//
//go:noinline
func (vm *VM) raiseCast(err error) bool {
	var ce *castError
	if !errors.As(err, &ce) || len(vm.catchStack) == 0 {
		return false
	}
	vm.unwindToCatch()
	vm.push(StringValue(ce.msg))
	return true
}

// unwindToCatch pops the innermost try handler, unwinds frames and stack to
// it, points its frame at the catch body and returns that frame. The catch
// stack must not be empty.
func (vm *VM) unwindToCatch() *frame {
	entry := vm.catchStack[len(vm.catchStack)-1]
	vm.catchStack = vm.catchStack[:len(vm.catchStack)-1]
	vm.frames = vm.frames[:entry.frameIdx+1]
	vm.stack = vm.stack[:entry.stackLen]
	f := &vm.frames[len(vm.frames)-1]
	f.ip = entry.catchIP
	return f
}

// purgeCatchFrame removes all catch entries that belong to the given frame index.
// Called on frame exit (return / implicit return) to prevent stale catch handlers.
func (vm *VM) purgeCatchFrame(frameIdx int) {
	for len(vm.catchStack) > 0 && vm.catchStack[len(vm.catchStack)-1].frameIdx >= frameIdx {
		vm.catchStack = vm.catchStack[:len(vm.catchStack)-1]
	}
}

// IsProtocolBit is set in the B operand of an OpIs, OpAs or OpMatchTest whose
// A operand holds a protocol's qualified name. A protocol binds no definition
// to compare, so the test is the object's declared conformance and nothing else.
const IsProtocolBit int32 = 2

// inhabits answers the type test of OpIs or OpAs instruction ins for v.
func (vm *VM) inhabits(v Value, name string, f *frame, ins Instr) bool {
	if ins.B&IsProtocolBit != 0 {
		return v.Conforms(name)
	}
	return vm.buzzIsType(v, name) && vm.sameTypeDef(v, f, ins.C)
}

// sameTypeDef reports whether v, which already matched an OpIs, OpAs or
// OpMatchTest type by name, belongs to the very object or enum the annotation names. keyConst is the
// instruction's C operand: one past the const holding that type's Env key, or 0
// when the compiler named no declared type. Two modules may each declare a Node,
// and only the one in scope at the test answers. A key that resolves to no type
// definition (a chunk compiled before C carried it, a host type) keeps the name
// match.
func (vm *VM) sameTypeDef(v Value, f *frame, keyConst int32) bool {
	if keyConst == 0 {
		return true
	}
	def, ok := f.env.get(vm.asString(f.chunk.Consts[keyConst-1]).V)
	if !ok {
		return true
	}
	switch {
	case def.tag() == tagObjectDef && v.tag() == tagObject:
		return vm.asObject(v).Def == vm.asObjectDef(def)
	case def.tag() == tagEnumDef && v.tag() == tagEnumVal:
		// Every enum value is one of its definition's interned cases (enumCase), so
		// identity is pointer equality with the case of the same name.
		ed, ev := vm.asEnumDef(def), vm.asEnumVal(v)
		for i, name := range ed.Cases {
			if name == ev.Case {
				return vm.asEnumVal(vm.enumCase(def, i)) == ev
			}
		}
		return false
	}
	return true
}

// buzzIsType returns whether v's runtime type matches typeName.
func (vm *VM) buzzIsType(v Value, typeName string) bool {
	switch typeName {
	case "any":
		// Every value inhabits `any`, so `x is any` and `catch (e: any)` hold
		// unconditionally, null included, since `any` is not an optional type.
		return true
	case "null":
		return v.tag() == tagNull
	case "bool":
		return v.tag() == tagBool
	case "int":
		return v.tag() == tagInt
	case "double":
		return v.tag() == tagFloat
	case "str":
		return v.tag() == tagStr
	case "list":
		return v.tag() == tagList
	case "map":
		return v.tag() == tagMap
	case "fun":
		return v.tag() == tagFun || v.tag() == tagDirect
	case "rng":
		return v.tag() == tagRange
	case "pat":
		return v.tag() == tagPat
	case "ud":
		// Absent for as long as `ud` existed, because nothing could construct one
		// outside FFI and so nothing ever tested for one. std\toUd can now, and
		// upstream's std.buzz asserts `std\toUd(23) is ud`.
		return v.tag() == tagUD
	}
	// `obj{a,b}` is an anonymous STRUCTURAL type, reduced to its field names by
	// isTypeShape. It holds when the value carries every one of them -- for a map (what
	// an anonymous `.{ ... }` literal builds) or a named object that happens to have
	// them. Field types are erased, so presence is the whole check.
	if fields, ok := strings.CutPrefix(typeName, "obj{"); ok {
		fields = strings.TrimSuffix(fields, "}")
		if fields == "" {
			return v.tag() == tagMap || v.tag() == tagObject
		}
		for _, name := range strings.Split(fields, ",") {
			switch v.tag() {
			case tagMap:
				if _, has := vm.asMap(v).get(name); !has {
					return false
				}
			case tagObject:
				if vm.asObject(v).Def.fieldIndex(name) < 0 {
					return false
				}
			default:
				return false
			}
		}
		return true
	}
	if v.tag() == tagObject {
		def := vm.asObject(v).Def
		// A name the compiler resolved to a protocol goes through inhabits. An
		// unresolved one may be a protocol an earlier entry chunk declared, known
		// by its bare name.
		return def.Name == typeName || slices.Contains(def.Conforms, typeName)
	}
	if v.tag() == tagEnumVal {
		return vm.asEnumVal(v).Enum == typeName
	}
	return false
}

// derefCell unwraps a captured variable's box, leaving any other value untouched.
// The debugger surfaces slots and upvalues that the compiler may have boxed, and a
// raw cell is an implementation detail no caller should ever see.
func derefCell(v Value) Value {
	if v.tag() == tagCell {
		return v.asCell().v
	}
	return v
}

// matchTest reports whether a match arm whose condition is cond is selected for
// subject. It mirrors the four special cases upstream's codegen emits before
// falling back to equality (Codegen.zig generateMatch):
//
//   - a RANGE condition against a number tests containment
//   - a PATTERN condition against a string, and a STRING condition against a
//     pattern, test a regex match (upstream calls pat.matchAgainst and compares the
//     result to null, in both directions)
//   - a TYPE condition against a non-type value tests `is`
//   - anything else compares with ==
//
// Upstream selects the comparison STATICALLY from the checker's types; gopherbuzz
// selects it here from the runtime tags. The two agree on every case the rules
// name, and dispatching dynamically is what lets an `any`-typed subject still take
// the `is` path (match.buzz's "match any").
func (vm *VM) matchTest(subject, cond Value) (bool, error) {
	switch {
	case cond.tag() == tagRange && (subject.tag() == tagInt || subject.tag() == tagFloat):
		// Half-open, matching rng.contains. Done here rather than through that method
		// because it rejects a non-int, and upstream matches a double against a range.
		ro := vm.asRange(cond)
		n := float64(subject.AsInt())
		if subject.tag() == tagFloat {
			n = subject.AsFloat()
		}
		lo, hi := float64(ro.Lo), float64(ro.Hi)
		if hi < lo {
			return n <= lo && n > hi, nil
		}
		return n >= lo && n < hi, nil

	case cond.tag() == tagPat && subject.tag() == tagStr:
		m, err := vm.asPat(cond).re.FindStringMatch(subject.AsString())
		return m != nil, err

	case cond.tag() == tagStr && subject.tag() == tagPat:
		m, err := vm.asPat(subject).re.FindStringMatch(cond.AsString())
		return m != nil, err

	case cond.tag() == tagType && subject.tag() != tagType:
		// TypeShape first: a type value carries the CANONICAL spelling ("[str]",
		// "{str: int}"), while buzzIsType compares against the reduced shape the
		// compiler normally hands it. Passing the canonical name straight through made
		// every compound arm silently dead -- `match (x) { <[str]> -> ... }` fell to
		// else even when `x is [str]` was true.
		base, _ := TypeShape(cond.TypeName())
		return vm.buzzIsType(subject, base), nil

	case subject.tag() == tagType && cond.tag() != tagType:
		// The mirror of the case above (upstream's matchTypeIsValue): when the SUBJECT
		// is a type, an ordinary condition asks whether that condition inhabits it, so
		// `match (<str>) { "hello" -> ... }` selects the string arm.
		base, _ := TypeShape(subject.TypeName())
		return vm.buzzIsType(cond, base), nil
	}
	return valuesEqual(subject, cond), nil
}

// buzzCast coerces v to the named type.
func (vm *VM) buzzCast(v Value, typeName string) (Value, error) {
	switch typeName {
	case "int":
		switch v.tag() {
		case tagInt:
			return v, nil
		case tagFloat:
			n, err := FloatToInt(v.AsFloat())
			if err != nil {
				return Null, err
			}
			return IntValue(n), nil
		case tagInt64, tagUint64, tagSmall, tagBoxInt64, tagBoxUint64:
			return sizedToInt(v)
		case tagBool:
			if v.AsBool() {
				return IntValue(1), nil
			}
			return IntValue(0), nil
		case tagStr:
			n, err := strconv.ParseInt(vm.asString(v).V, 10, 64)
			if err != nil {
				return Null, fmt.Errorf("buzz: cannot cast %q to int", vm.asString(v).V)
			}
			return IntValue(n), nil
		}
	case "double":
		switch v.tag() {
		case tagFloat:
			return v, nil
		case tagInt:
			return FloatValue(float64(v.AsInt())), nil
		case tagInt64, tagUint64, tagSmall, tagBoxInt64, tagBoxUint64:
			return sizedToDouble(v), nil
		case tagStr:
			f, err := strconv.ParseFloat(vm.asString(v).V, 64)
			if err != nil {
				return Null, fmt.Errorf("buzz: cannot cast %q to float", vm.asString(v).V)
			}
			return FloatValue(f), nil
		}
	case "str":
		return StringValue(v.String()), nil
	case "bool":
		return BoolValue(v.Bool()), nil
	}
	// Non-primitive target (an object/list/map/named type): gopherbuzz is
	// dynamically typed, so a cast to such a type is an identity assertion —
	// the value already is whatever it is. `as?` callers still get null only on
	// a failed *primitive* coercion above (e.g. a non-numeric string to int).
	return v, nil
}

// --- Exported debug and control methods ---

// SetContext replaces the VM's context, as a fiber resume does. FromContext
// keeps finding the VM on the new one. The call depth starts where the VM on
// ctx stands, or at zero when ctx carries none. A VM run from a host callable,
// and a resumed fiber, run on that VM's Go stack and share its maxFrames.
func (vm *VM) SetContext(ctx context.Context) {
	vm.depth = 0
	if parent := FromContext(ctx); parent != nil && parent != vm {
		vm.depth = parent.depth + len(parent.frames)
	}
	vm.ctx = context.WithValue(ctx, vmCtxKey{}, vm)
}

// SetStepHook installs cb to fire on events matching mask.
func (vm *VM) SetStepHook(mask StepMask, cb func(StepEvent, DebugFrame)) {
	vm.stepHook = cb
	vm.stepMask = mask
	vm.lastLine = 0
}

// ClearStepHook removes any installed step hook.
func (vm *VM) ClearStepHook() {
	vm.stepHook = nil
	vm.stepMask = 0
}

// SetFaultHook installs cb to fire when this VM faults (see FaultKind). It is nil
// in every normal run; the single `if vm.faultHook != nil` guard at each fault
// site costs nothing when unset. Set/cleared only between runs, never
// concurrently with Exec.
func (vm *VM) SetFaultHook(cb func(FaultKind)) { vm.faultHook = cb }

// DebugFrames returns the active call stack, innermost first.
func (vm *VM) DebugFrames() []DebugFrame {
	out := make([]DebugFrame, len(vm.frames))
	for i := range vm.frames {
		j := len(vm.frames) - 1 - i
		out[i] = frameToDebug(&vm.frames[j])
	}
	return out
}

// CallDepth returns the number of active frames.
func (vm *VM) CallDepth() int { return len(vm.frames) }

// DebugLocals returns named locals at stack level (0=innermost).
func (vm *VM) DebugLocals(level int) map[string]Value {
	frames := vm.frames
	idx := len(frames) - 1 - level
	if idx < 0 || idx >= len(frames) {
		return nil
	}
	f := &frames[idx]
	if f.chunk == nil || len(f.chunk.LocalNames) == 0 {
		return nil
	}
	out := make(map[string]Value, len(f.chunk.LocalNames))
	for slot, name := range f.chunk.LocalNames {
		if name == "" {
			continue
		}
		si := f.base + slot
		if si < 0 || si >= len(vm.stack) {
			continue
		}
		// A captured local holds a cell, not the value. Show the variable the user
		// wrote; handing back the box makes the debugger print an internal type (and,
		// with a tag-dispatched read, panic on it).
		out[name] = derefCell(vm.stack[si])
	}
	return out
}

// DebugUpvalues returns captured upvalues at stack level (0=innermost).
func (vm *VM) DebugUpvalues(level int) map[string]Value {
	frames := vm.frames
	idx := len(frames) - 1 - level
	if idx < 0 || idx >= len(frames) {
		return nil
	}
	f := &frames[idx]
	if f.fun == nil || len(f.chunk.UpvalNames) == 0 {
		return nil
	}
	out := make(map[string]Value, len(f.fun.Upvals))
	for i, name := range f.chunk.UpvalNames {
		if name == "" || i >= len(f.fun.Upvals) {
			continue
		}
		// Every upvalue is a cell (see cellObj); show its contents.
		out[name] = derefCell(f.fun.Upvals[i])
	}
	return out
}

// YieldSignal is returned by OpYield. Exported so callers can check for it.
// Use errors.As to detect: errors.As(err, new(*YieldSignal)).
type YieldSignal = yieldSignal

// YieldValue extracts the yielded value from a *YieldSignal.
func YieldValue(ys *YieldSignal) Value { return ys.value }

// --- Fiber accessor API ---
//
// FiberStatus mirrors the internal fibStatus values for external inspection.
type FiberStatus uint8

const (
	FiberSuspended FiberStatus = FiberStatus(fibSuspended)
	FiberRunning   FiberStatus = FiberStatus(fibRunning)
	FiberDone      FiberStatus = FiberStatus(fibDone)
)

// IsFiber reports whether v is a fiber value.
func IsFiber(v Value) bool { return v.tag() == tagFib }

// Fiber is a handle to a fiber value's mutable execution state. The fiber driver
// (resume/resolve) lives in the buzz package, outside this one, so it needs to
// read and advance a fiber's status, return value, and terminal error without
// reaching into the unexported fibObj. AsFiber hands out the handle; its methods
// operate on a known-valid fiber, so there are no tag guards or lying sentinels —
// a non-fiber Value never produces a handle.
type Fiber struct{ f *fibObj }

// AsFiber returns a handle to v's fiber state. ok is false if v is not a fiber.
func AsFiber(v Value) (Fiber, bool) {
	if v.tag() != tagFib {
		return Fiber{}, false
	}
	return Fiber{v.asFib()}, true
}

// VM returns the fiber's underlying execution VM.
func (h Fiber) VM() *VM { return h.f.vm }

// Status reports the fiber's current status.
func (h Fiber) Status() FiberStatus { return FiberStatus(h.f.status) }

// SetStatus updates the fiber's status. Only the goroutine that logically owns
// the fiber may call this — fibers never cross goroutines from script code.
func (h Fiber) SetStatus(s FiberStatus) { h.f.status = fibStatus(s) }

// Return reports the value the fiber function returned, cached when it completed.
func (h Fiber) Return() Value { return h.f.returnVal }

// SetReturn caches the fiber's return value for a later resolve.
func (h Fiber) SetReturn(v Value) { h.f.returnVal = v }

// Error reports the terminal error that ended the fiber, or nil if it completed
// cleanly or has not yet run to completion.
func (h Fiber) Error() error { return h.f.err }

// SetError caches the terminal error that ended the fiber so a later resume/resolve
// re-surfaced it instead of silently returning null.
func (h Fiber) SetError(err error) { h.f.err = err }
