//go:build arm

package vm

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTargetCTypeLayout(t *testing.T) {
	check := func(name string, wantSize, wantAlign int) {
		size, align, ok := CTypeLayout(name)
		require.Truef(t, ok, "CTypeLayout(%q) ok=false", name)
		assert.Equalf(t, wantSize, size, "CTypeLayout(%q) size", name)
		assert.Equalf(t, wantAlign, align, "CTypeLayout(%q) align", name)
	}

	check("double", 8, 8)
	check("f64", 8, 8)
	check("int64_t", 8, 8)
	check("long long", 8, 8)
	check("i64", 8, 8)
	check("u64", 8, 8)
	check("c_longlong", 8, 8)
	check("char*", 4, 4)
	check("usize", 4, 4)
	check("isize", 4, 4)
	check("c_long", 4, 4)
	check("c_ulong", 4, 4)
	check("long", 4, 4)
	check("size_t", 4, 4)
}

func TestTargetStructLayout(t *testing.T) {
	size, align, offsets, err := StructLayout([]string{"int", "double"})
	require.NoError(t, err)
	assert.Equal(t, 16, size)
	assert.Equal(t, 8, align)
	assert.Equal(t, []int{0, 8}, offsets)

	size, align, offsets, err = StructLayout([]string{"int", "char*"})
	require.NoError(t, err)
	assert.Equal(t, 8, size)
	assert.Equal(t, 4, align)
	assert.Equal(t, []int{0, 4}, offsets)
}
