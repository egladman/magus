package vm

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingTracer keeps every event a VM reports, in order.
type recordingTracer struct {
	ops     []tracedOp
	natives []string
}

type tracedOp struct {
	chunk string
	ip    int
	op    OpCode
	depth int
}

func (r *recordingTracer) InterceptCall(ctx context.Context, _ string, args []Value, call Callable) (Value, error) {
	return call(ctx, args)
}

func (r *recordingTracer) Op(_ *VM, c *Chunk, ip, depth int) {
	r.ops = append(r.ops, tracedOp{chunk: c.Name, ip: ip, op: c.Code[ip].Op, depth: depth})
}

func (r *recordingTracer) NativeEnter(_ *VM, c *Chunk) {
	r.natives = append(r.natives, "enter "+c.Name)
}

func (r *recordingTracer) NativeExit(_ *VM, c *Chunk, exit NativeExit, ip int) {
	r.natives = append(r.natives, fmt.Sprintf("exit %s kind=%d ip=%d", c.Name, exit, ip))
}

// interpretedChunk pushes two scopes, which no JIT backend compiles, so every
// build runs it in the interpreter.
func interpretedChunk() *Chunk {
	c := &Chunk{Name: "scoped"}
	k := c.AddConst(IntValue(7))
	c.Code = []Instr{
		{Op: OpPushScope},
		{Op: OpLoadConst, A: k},
		{Op: OpPopScope},
		{Op: OpReturn},
	}
	return c
}

func TestTracerSeesEveryInterpretedInstruction(t *testing.T) {
	tracer := &recordingTracer{}
	got, err := NewVM(WithCallInterceptor(t.Context(), tracer)).Run(interpretedChunk(), NewEnv())
	require.NoError(t, err)
	assert.Equal(t, IntValue(7), got)
	assert.Equal(t, []tracedOp{
		{chunk: "scoped", ip: 0, op: OpPushScope, depth: 1},
		{chunk: "scoped", ip: 1, op: OpLoadConst, depth: 1},
		{chunk: "scoped", ip: 2, op: OpPopScope, depth: 1},
		{chunk: "scoped", ip: 3, op: OpReturn, depth: 1},
	}, tracer.ops)
	assert.Empty(t, tracer.natives, "an interpreted chunk makes no native entry")
}

func TestTracerIsTheInterceptorWhenItIsOne(t *testing.T) {
	assert.Nil(t, NewVM(t.Context()).tracer, "a VM on a plain ctx has no tracer")

	plain := &countingObserver{}
	assert.Nil(t, NewVM(WithCallInterceptor(t.Context(), plain)).tracer, "an interceptor that is no Tracer traces nothing")

	tracer := &recordingTracer{}
	root := NewVM(WithCallInterceptor(t.Context(), tracer))
	assert.Same(t, tracer, root.tracer)
	assert.Same(t, tracer, NewVM(root.ctx).tracer, "a callback VM built on a native's ctx inherits it")
}
