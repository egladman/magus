package vm

// NativeExit says how a native run of JIT code handed control back.
type NativeExit int

const (
	NativeDone  NativeExit = iota // the chunk returned
	NativeDeopt                   // the interpreter resumes at the reported ip
	NativePoll                    // a back-edge cancellation poll; the run re-enters
)

// Tracer observes what a VM executes. Op fires before each instruction the
// interpreter dispatches. Native code fires no Op: NativeEnter and NativeExit
// bracket each entry into a compiled chunk instead.
//
// A VM whose CallInterceptor is also a Tracer reports to it. Fiber and
// callback VMs inherit it that way. It guards its own state.
type Tracer interface {
	CallInterceptor
	// Op reports the instruction at chunk.Code[ip]. depth is the VM's frame count.
	Op(vm *VM, chunk *Chunk, ip, depth int)
	NativeEnter(vm *VM, chunk *Chunk)
	// NativeExit reports the exit; ip is the resume instruction, or -1 when done.
	NativeExit(vm *VM, chunk *Chunk, exit NativeExit, ip int)
}

// JITInstr is one assembled instruction of a compiled chunk.
type JITInstr struct {
	PC int // byte offset into the chunk's machine code
	// IP is the bytecode instruction this implements. It is -1 for the
	// prologue and for the cold paths emitted after the last instruction.
	IP    int
	Bytes []byte
	Asm   string // Go assembler syntax, as the code generator wrote it
}

// JITCode is the machine code a backend emits for one chunk.
type JITCode struct {
	Instrs []JITInstr
	Size   int // bytes of machine code
	// Cached reports that these bytes equal the compilation the VM enters.
	Cached bool
}

