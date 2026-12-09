package vm

// OpCode is a single bytecode instruction code.
type OpCode byte

const (
	OpNop OpCode = iota

	// Stack
	OpPop
	OpLoadConst // A = constant index
	OpLoadNull  // push Null
	OpLoadTrue  // push True
	OpLoadFalse // push False

	// Global variable access (env-based: globals + legacy top-level)
	OpLoadName  // push env.get(consts[A].string)
	OpStoreName // env[consts[A].string] = pop (assigns existing binding)
	OpDefName   // env.define(consts[A].string) = pop

	// Scope management — used only for top-level code blocks.
	// Function bodies use slot-based locals (B2) instead.
	OpPushScope
	OpPopScope

	// Slot-based local variable access (B2).
	// A = slot index relative to frame.base.
	//
	// optimization: direct slice index replaces hash-map lookup through the
	// parent-chain env. Eliminates newEnv() per block/loop entirely.
	// measured: LoopSum allocs/op 2000004 → ~0; Fib allocs/op 13M → ~0.
	// trade-off: compiler must pre-resolve all locals to slot indices.
	// assumes: frame.base set correctly; stack pre-extended by localCount.
	OpGetLocal // push stack[frame.base + A]
	OpSetLocal // stack[frame.base + A] = pop

	// Upvalue access (B2): variables captured from outer function scopes.
	// A = index into current closure's Upvals slice.
	// optimization: O(1) array access vs env chain walk.
	OpGetUpvalue // push frame.fun.Upvals[A]  (always a cell; pushes its contents)
	OpSetUpvalue // frame.fun.Upvals[A] cell = pop

	// Captured-local access. A slot a nested closure captures holds a *cellObj for
	// the whole life of the frame (OpNewCell seeds it in the prologue), so the frame
	// and the closure read and write ONE location. The compiler knows which slots
	// those are before it emits anything (see compiler.capturedLocals), which is why these are
	// distinct opcodes rather than a tag test on the hot OpGetLocal path -- and why
	// FusePeephole never fuses them into the OpBinLC/OpBinLL fast paths, which would
	// read the slot as a plain value.
	OpNewCell      // stack[frame.base+A] = cell(stack[frame.base+A])
	OpGetLocalCell // push cell(stack[frame.base+A]).v
	OpSetLocalCell // cell(stack[frame.base+A]).v = pop

	// Receiver access: pushes the current frame's bound receiver (`this`).
	// optimization: `this` lives in frame.this (set by OpCall from fn.This), not in
	// a per-call heap Env, so a method body reads it with a single struct-field
	// load instead of walking an Env chain — and the call no longer allocates an
	// Env to hold it. See OpCall and frame.this in vm.go.
	OpLoadThis // push frame.this

	// Unary
	OpNeg
	OpNot

	// Binary arithmetic
	OpAdd
	OpSub
	OpMul
	OpDiv
	OpMod

	// Comparison
	OpEqual
	OpNotEqual
	OpLess
	OpLessEqual
	OpGreater
	OpGreaterEqual

	// Control flow
	OpJump          // ip = A (unconditional)
	OpJumpFalse     // pop; if false → ip = A
	OpJumpTrue      // pop; if true → ip = A
	OpJumpFalsePeek // peek (no pop); if false → ip = A
	OpJumpTruePeek  // peek (no pop); if true → ip = A
	OpJumpIfNull    // peek; if null pop+continue; else → ip = A

	// Member / index
	OpGetMember // pop obj → push obj.consts[A]
	OpSetMember // pop val; pop obj → obj.consts[A] = val
	OpGetIndex  // pop idx; pop obj → push obj[idx]
	OpSetIndex  // pop val; pop idx; pop obj → obj[idx] = val

	// Collection constructors
	OpNewList // pop A items → push list
	OpNewMap  // pop A*2 items (k, v pairs) → push map

	// Closures, calls and returns
	OpNewClosure // push closure from chunk.funs[A], capturing upvalues
	OpCall       // A = arg count; stack: callee arg0…argN → result
	OpReturn     // return pop
	OpReturnNull // return Null without popping a value

	// Method invocation: obj.name(args) without materializing a bound method.
	// A = method-name const index, B = arg count. Stack on entry:
	// receiver arg0…argN. Resolves name on the receiver and, for an object
	// method, enters it with frame.this = receiver directly — skipping the bound
	// *funObj copy that OpGetMember+OpCall would allocate. Falls back to the
	// general call path when the resolved member is an ordinary function/direct callable
	// value (e.g. a callable stored in a map field).
	// optimization: removes the last per-method-call allocation (see getMember's
	// bound-funObj copy). measured: bench/methodcall.txt.
	OpInvoke

	// Objects
	// A = type-name const index; B = override count. When A is an ObjDecl const
	// this builds the type rather than an instance: B is then the method count and
	// C the static-field count.
	OpNewObject

	// Iteration (foreach)
	OpIterInit // pop iterable → push iterState
	OpIterNext // peek iterState; if done pop+jump A; else push (key,) val

	// Range, type tests, type casts
	OpRange // pop Hi, pop Lo → push Lo..Hi range
	OpIs    // A = type-name const idx; pop value → push bool
	OpAs    // A = type-name const idx; pop value → push coerced value

	// OpMatchTest pops (subject, condition) → pushes whether the match arm is
	// selected. It is one opcode rather than compiled-out comparisons because the
	// rule depends on BOTH operand kinds (see matchTest).
	OpMatchTest

	// Error handling
	OpTryBegin // A = catch-handler IP; push catch context onto catchStack
	OpTryEnd   // pop catch context from catchStack
	OpThrow    // pop value; unwind to nearest catch or return error

	// Fibers
	// OpYield: pop the yield value; push Null (the expression result for the resumer).
	// In a fiber VM: suspend and return the yield value to the resumer via yieldSignal.
	// Outside a fiber VM: the yield is dismissed — Null is already pushed, execution continues.
	OpYield
	// OpFiber: A = arg count; stack before: fn arg0…argN; stack after: suspended fib.
	OpFiber

	// String interpolation: pop A values, stringify each, concatenate, push result.
	// Replaces A-1 intermediate OpAdd calls for string interpolation.
	OpBuildStr

	// Superinstruction (peephole fusion, see chunk.go FusePeephole).
	//
	// OpBinLC fuses GetLocal;LoadConst;<binop> into one dispatch.
	//   A = local slot (relative to frame.base)
	//   B = const-pool index (low 24 bits) | sub-opcode (high 8 bits)
	// The sub-opcode is the original binary op (OpAdd…OpGreaterEqual). The handler
	// reads the local and constant directly — no two pushes + two pops + two
	// dispatches — then runs the *same* polymorphic op, so it is sound even when the
	// operands aren't the static type the checker inferred. The two absorbed slots
	// stay as OpNop for jump-target index stability and are skipped at runtime.
	OpBinLC

	// OpBinLL fuses GetLocal;GetLocal;<binop> into one dispatch.
	//   A = left slot (relative to frame.base)
	//   B = right slot (low 16 bits) | sub-opcode (high 16 bits)
	// Same discipline as OpBinLC. Targets the two-local arithmetic pattern
	// (e.g. sum + i) that OpBinLC does not cover.
	OpBinLL

	// OpCmpLC fuses GetLocal;LoadConst;<cmp>;JumpFalse into one dispatch.
	//   A = local slot; B = const-pool index (low 24 bits) | cmp-opcode (high 8 bits)
	//   The jump target is stored in code[ip].A (the first absorbed OpNop);
	//   three OpNop slots follow the super for jump-target stability.
	// Covers the canonical while/for loop condition (i < N).
	OpCmpLC

	// OpCheckType asserts that the value on top of the stack has the runtime
	// primitive type named by operand A (one of CheckInt/CheckFloat/CheckStr/
	// CheckBool); it errors otherwise and leaves the value in place (peek, not pop).
	// The compiler inserts it where a gradually-typed `any` value is bound into a
	// typed slot, making typed values runtime-sound so later code (and future
	// type-specialized opcodes) may trust the static type without a per-use guard.
	OpCheckType

	// OpGetField reads an object field by its compile-time decl index instead of a
	// name lookup. A = field-index hint, B = field-name const index. It is an inline
	// cache: object field sets are stored in declaration order, so the hint hits for
	// the common case (one Keys[hint]==name compare, then Vals[hint]); on a miss
	// (non-canonical or non-object receiver) it falls back to the name-based path,
	// so it is sound for any receiver. The compiler emits it for `this.field` inside
	// a method body, where `this` is statically — and, by dispatch, dynamically —
	// the object type.
	OpGetField
	// OpSetField stores into an object field by decl index; same encoding and
	// inline-cache/fallback discipline as OpGetField. Stores stay checked.
	OpSetField

	// Bitwise operators (int operands only, no float promotion).
	//
	// These deliberately have NO case in Exec's switch: they land on its default
	// arm, which forwards them to the //go:noinline execCold helper. Exec is one
	// I-cache-bound function where a new case body costs the whole benchmark
	// suite 25-55% (README, "Performance design"), and bitwise operators are rare
	// enough in Buzz source to be worth a call per execution. Keep them numbered
	// after every opcode Exec does have a case for, so the switch's jump table
	// ends before them and they fall straight through to default.
	OpBAnd // &
	OpBOr  // |
	OpBXor // ^
	OpShl  // <<
	OpShr  // >>
	OpBNot // ~ (unary)

	// Typed integer opcodes, one per sized type in SizedKind order. The opcode
	// gives the width and signedness, so no operand is decoded to learn them.
	// A is the SizedOp. Like the bitwise family they reach execCold.
	OpInt8
	OpInt16
	OpInt32
	OpInt64
	OpUint8
	OpUint16
	OpUint32
	OpUint64

	// Raw local opcodes. A raw local keeps a sized integer as 64 wrapped bits
	// in the VM's raw window, beside its stack slot. No op on it checks a fit
	// or boxes. PromoteRawLocals emits them. They reach execCold, and the JIT
	// compiles them. The fused forms absorb three OpNops, as OpCmpLC does.
	OpRawConst // raw[A] = Consts[B]; one absorbed OpNop
	OpRawBox   // push raw[A] as SizedKind B: the only escape
	OpRawBinLL // raw[A] = raw[B&0xFFFF] op raw[C]; rawSpec in B>>16
	OpRawBinLC // raw[A] = raw[B&0xFFFF] op Consts[C]; rawSpec in B>>16
	OpRawCmpLL // unless raw[A] op raw[B], jump; rawSpec in C
	OpRawCmpLC // unless raw[A] op Consts[B], jump; rawSpec in C
	OpRawConv  // raw[A] = local B converted; convSpec in C; two OpNops

	// Sized type opcodes the compiler emits on the checker's marks. They
	// reach execCold, so Exec's switch is unchanged by them.
	OpSizedCheck // fail unless the top value is of SizedKind A
	OpSizedIs    // pop v, push v is SizedKind A; B=1 also takes null
	OpSizedConv  // convert the top value to SizedKind A by ConvMode B
)

// ConvMode is how OpSizedConv converts, its B operand.
type ConvMode int32

const (
	// ConvChecked is `x as T`: the same number, or an error.
	ConvChecked ConvMode = iota
	// ConvWrap is `T(x)`: Go's conversion of an integer, truncated to T's
	// width with its sign reinterpreted. It never fails.
	ConvWrap
	// ConvOptional is `x as? T`: x when it is a T, else null.
	ConvOptional
)

// convSpec packs OpRawConv's target kind, source kind and mode:
// dst | src<<8 | mode<<16. A source kind of 0 says local B is a tagged slot.
type convSpec int32

func newConvSpec(dst, src SizedKind, mode ConvMode) convSpec {
	return convSpec(dst) | convSpec(src)<<8 | convSpec(mode)<<16
}

func (s convSpec) kind() SizedKind { return SizedKind(s & 0xFF) }

func (s convSpec) source() SizedKind { return SizedKind(s >> 8 & 0xFF) }

func (s convSpec) mode() ConvMode { return ConvMode(s >> 16 & 0xFF) }

// rawSpec packs a raw opcode's SizedOp under its SizedKind: op | kind<<8.
type rawSpec int32

func newRawSpec(k SizedKind, op SizedOp) rawSpec { return rawSpec(op) | rawSpec(k)<<8 }

func (s rawSpec) kind() SizedKind { return SizedKind(s >> 8 & 0xFF) }

func (s rawSpec) op() SizedOp { return SizedOp(s & 0xFF) }

// SizedOp is a typed integer opcode's operation, its A operand. A unary op
// reads one operand; a shift's count may be an int or any sized integer.
type SizedOp int32

const (
	SizedAdd SizedOp = iota
	SizedSub
	SizedMul
	SizedDiv
	SizedMod
	SizedNeg
	SizedAnd
	SizedOr
	SizedXor
	SizedShl
	SizedShr
	SizedNot
	SizedEqual
	SizedNotEqual
	SizedLess
	SizedLessEqual
	SizedGreater
	SizedGreaterEqual
)

// OpCheckType operand A: the primitive type to assert. Exported so the compiler
// (package buzz) can emit the right code without reaching into value tags.
const (
	CheckInt   = 1
	CheckFloat = 2
	CheckStr   = 3
	CheckBool  = 4
	// CheckNonNull asserts the peeked value is not null; emitted for force-unwrap
	// (operand!). It reuses OpCheckType so no new dispatch case enters Exec's
	// switch (which would displace hot handlers from L1 — see README).
	CheckNonNull = 5
)

// InstrMutBit is set in the B operand of OpNewList/OpNewMap/OpNewObject to mark
// the constructed list/map/object as mutable (the `mut [...]` / `mut {…}` /
// `mut Foo{…}` forms). Collections are immutable by default, so the bit is clear
// for a plain literal. It rides high in B so OpNewObject keeps its field count
// in the low bits.
const InstrMutBit int32 = 1 << 30
