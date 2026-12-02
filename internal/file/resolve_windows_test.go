//go:build windows

package file

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveWindows(t *testing.T) {
	ok := func(t *testing.T, input, anchor, want string) {
		got, err := resolveAmbiguous(input, anchor)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}

	t.Run("backslash relative", func(t *testing.T) { ok(t, `..\api`, "extensions/drape", "extensions/api") })
	t.Run("mixed sep", func(t *testing.T) { ok(t, `..\..\web/studio`, "a/b", "web/studio") })
}
