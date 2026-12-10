package vm

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEveryOpCodeHasItsOwnName(t *testing.T) {
	seen := map[string]OpCode{}
	for op := OpNop; op <= OpSizedConv; op++ {
		name := op.Name()
		assert.NotContains(t, name, "(", "opcode %d has no name", op)
		if prior, dup := seen[name]; dup {
			t.Errorf("opcodes %d and %d are both named %s", prior, op, name)
		}
		seen[name] = op
	}
	assert.Equal(t, "Nop", OpNop.Name())
	assert.Equal(t, "BinLL", OpBinLL.Name())
	assert.Equal(t, "op(255)", OpCode(255).Name(), "a value no constant declares")
}
