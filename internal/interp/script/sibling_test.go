package script

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/libs/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

func TestSiblingImport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pair_test.buzz")
	source := filepath.Join(dir, "pair.buzz")
	const code = "namespace pair;"
	require.NoError(t, os.WriteFile(source, []byte(code), 0o600))

	for _, name := range []string{"pair", "./pair", "buzz:pair", "other"} {
		t.Run(name, func(t *testing.T) {
			sibling, err := TestSibling(path, fmt.Sprintf("%s\nimport %q;", code, name))
			require.NoError(t, err)
			var want Sibling
			if name == "other" {
				want = Sibling{Path: source, Code: code}
			}
			require.Equal(t, want, sibling)
		})
	}
}
