package interp

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
)

func TestCheckFileSibling(t *testing.T) {
	const prod = "namespace pair;\nfun local() > int { return 42; }"
	const test = "namespace pair;\ntest \"private\" { final _n: int = local(); }"
	for _, tc := range []struct {
		name, source, suite, failure, message string
	}{
		{"private", prod, test, "", ""},
		{"anonymous", prod, "test \"alone\" { local(); }", "pair_test.buzz", "local"},
		{"different", "namespace other;\nfun local() > int { return 0; }", test, "pair_test.buzz", "local"},
		{"explicit", prod, "namespace pair;\nimport \"./pair\";\ntest \"explicit\" { local(); }", "pair_test.buzz", "local"},
		{"duplicate", prod, "namespace pair;\nfun local() > int { return 1; }", "pair_test.buzz", "duplicate"},
		{"production error", "namespace pair;\nfun local() > int { return missing; }", test, "pair.buzz", "missing"},
		{"test error", prod, "namespace pair;\ntest \"bad\" { missing(); }", "pair_test.buzz", "missing"},
		{"production syntax", "namespace pair;\nfun local( {", test, "pair.buzz", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "pair_test.buzz")
			require.NoError(t, os.WriteFile(filepath.Join(dir, "pair.buzz"), []byte(tc.source), 0o600))
			require.NoError(t, os.WriteFile(path, []byte(tc.suite), 0o600))
			diags, err := checkRunner().CheckFile(t.Context(), path, false)
			require.NoError(t, err)
			if tc.failure == "" {
				require.Empty(t, diags)
				return
			}
			require.NotEmpty(t, diags)
			d := diags[0]
			require.NotEqual(t, buzz.SeverityWarning, d.Severity)
			require.Contains(t, d.String(), filepath.Join(dir, tc.failure) + ":")
			require.Contains(t, d.Msg, tc.message)
			if tc.message == "missing" || tc.message == "duplicate" {
				require.Contains(t, d.String(), ":2:")
			}
		})
	}
}
