//go:build (amd64 || arm64) && !buzz_safe && !buzz_unsafe

package vm

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestJITListingCoversTheCodeThatRan(t *testing.T) {
	jitTest(t, func(t *testing.T) {
		c := addChunk()
		before, ok := JITListing(c)
		require.True(t, ok, "addChunk is eligible")
		assert.False(t, before.Cached, "nothing ran yet, so no cached compilation to equal")

		_, err := runChunk(t, c)
		require.NoError(t, err)
		code, ok := JITListing(c)
		require.True(t, ok)
		assert.True(t, code.Cached, "assembling again gives the bytes that ran")

		// The instructions tile the code: each starts where the last ended.
		at, ips := 0, map[int]bool{}
		for _, in := range code.Instrs {
			assert.Equal(t, at, in.PC, "instruction %q", in.Asm)
			assert.NotEmpty(t, in.Asm)
			at += len(in.Bytes)
			ips[in.IP] = true
		}
		assert.Equal(t, code.Size, at, "bytes listed against bytes assembled")
		for ip := range c.Code {
			assert.True(t, ips[ip], "bytecode instruction %d has machine code", ip)
		}
		assert.True(t, ips[-1], "the prologue belongs to no bytecode instruction")
	})
}

func TestJITListingDeclinesWhatNoBackendCompiles(t *testing.T) {
	jitTest(t, func(t *testing.T) {
		code, ok := JITListing(interpretedChunk())
		assert.False(t, ok)
		assert.Empty(t, code.Instrs)
	})
}

func TestTracerBracketsANativeRun(t *testing.T) {
	jitTest(t, func(t *testing.T) {
		tracer := &recordingTracer{}
		got, err := NewVM(WithCallInterceptor(t.Context(), tracer)).Run(addChunk(), NewEnv())
		require.NoError(t, err)
		assert.Equal(t, IntValue(42), got)
		assert.Equal(t, []string{"enter add", "exit add kind=0 ip=-1"}, tracer.natives, "one entry that returned")
		assert.Empty(t, tracer.ops, "native code dispatches no opcode")
	})
}
