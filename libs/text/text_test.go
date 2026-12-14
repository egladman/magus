package text

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestContainsSubsequence(t *testing.T) {
	require.True(t, ContainsSubsequence("project", "prjct"))
	require.True(t, ContainsSubsequence("été", "éé"))
	require.False(t, ContainsSubsequence("à©", "é"))
}

func TestUTF16Len(t *testing.T) {
	require.Equal(t, 4, UTF16Len("aé🚀"))
}
