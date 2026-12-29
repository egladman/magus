package script

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

func TestSiblingSessions(t *testing.T) {
	first := buzz.NewSession(t.Context())
	second := buzz.NewSession(t.Context())
	defer func() { require.NoError(t, first.Close()) }()
	defer func() { require.NoError(t, second.Close()) }()

	activateFirst := prepareSibling(first)
	activateSecond := prepareSibling(second)
	require.Empty(t, first.Diagnostics("namespace pair; fun left() > int { return 1; }"))
	require.Empty(t, second.Diagnostics("namespace pair; fun right() > int { return 2; }"))
	activateFirst()
	activateSecond()
	require.Empty(t, first.Diagnostics(`namespace pair; test "left" { final _n: int = left(); }`))
	require.Empty(t, second.Diagnostics(`namespace pair; test "right" { final _n: int = right(); }`))
}

func TestSiblingImport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pair_test.buzz")
	source := filepath.Join(dir, "pair.buzz")
	const code = "namespace pair;"
	require.NoError(t, os.WriteFile(source, []byte(code), 0o600))

	for _, name := range []string{"pair", "./pair", "buzz:pair", "other"} {
		t.Run(name, func(t *testing.T) {
			sibling, err := LoadTestSibling(path, fmt.Sprintf("%s\nimport %q;", code, name))
			require.NoError(t, err)
			var want Sibling
			if name == "other" {
				want = Sibling{Path: source, Code: code}
			}
			require.Equal(t, want, sibling)
		})
	}
}
