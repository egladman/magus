package trace

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The same test holds for every build. With a backend the counters read and
// only grow; without one the source says why and reads nothing.
func TestCounterSourceReadsOrSaysWhyItCannot(t *testing.T) {
	src := openCounters()
	defer src.close()
	set := src.set()
	if !set.Available {
		assert.Equal(t, "none", set.Name)
		assert.NotEmpty(t, set.Reason, "an absent backend says why")
		assert.Empty(t, src.fields())
		assert.False(t, src.read(nil))
		return
	}
	fields := src.fields()
	require.Contains(t, fields, "instructions")
	assert.Contains(t, []string{"thread", "process"}, set.Scope)
	first, second := make([]uint64, len(fields)), make([]uint64, len(fields))
	require.True(t, src.read(first))
	require.True(t, src.read(second))
	for i, name := range fields {
		assert.GreaterOrEqual(t, second[i], first[i], "%s is a running total", name)
	}
	assert.Greater(t, second[0], first[0], "reading the counters itself retires instructions")
}

func TestNoCountersSaysWhichTagGivesThisPlatformABackend(t *testing.T) {
	set := noCounters{reason: untaggedReason()}.set()
	assert.False(t, set.Available)
	assert.Equal(t, []Count{}, set.Overhead)
	assert.NotEmpty(t, set.Reason)
}
