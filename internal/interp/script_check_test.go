package interp

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// checkRunner installs no host: the fixtures import only plain modules.
func checkRunner() *ScriptRunner {
	return &ScriptRunner{
		Phase: func(string) func() { return func() {} },
		Host: ScriptHost{
			RegisterModules:        func(context.Context, *buzz.Session, io.Writer) {},
			RegisterSpellDecls:     func(*buzz.Session) {},
			RegisterMagusNamespace: func(context.Context, *buzz.Session) {},
			DeclareMagusTypes:      func(*buzz.Session) error { return nil },
			RegisterSpellImports:   func(*buzz.Session) {},
			ResolveSpellDirectory:  func(context.Context, string) (vm.Value, bool) { return vm.Null, false },
		},
	}
}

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
			require.Contains(t, d.String(), filepath.Join(dir, tc.failure)+":")
			require.Contains(t, d.Msg, tc.message)
			if tc.message == "missing" || tc.message == "duplicate" {
				require.Contains(t, d.String(), ":2:")
			}
		})
	}
}

// writeProjectFixture builds a root with a magusfile, hack/lib.buzz, and
// docs/x.buzz importing hack/lib by its project-relative path.
func writeProjectFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{
		"magusfile.buzz": "",
		"hack/lib.buzz":  "export fun answer() > int { return 42; }\n",
		"docs/x.buzz":    "import \"hack/lib\";\n",
	} {
		full := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(body), 0o644))
	}
	return root
}

func TestCheckFileNamesTheReasonOfAnUnterminatedInterpolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "brace.buzz")
	require.NoError(t, os.WriteFile(path, []byte("import \"std\";\nfun main(args: [str]) > void !> any {\n    std\\print(\"a { b\");\n}\n"), 0o600))
	diags, err := checkRunner().CheckFile(t.Context(), path, false)
	require.NoError(t, err)
	require.Len(t, diags, 1)
	assert.Contains(t, diags[0].Msg, "unterminated interpolation")
}

func TestCheckFileResolvesProjectRelativeImportFromRoot(t *testing.T) {
	root := writeProjectFixture(t)
	t.Chdir(root)

	diags, err := checkRunner().CheckFile(t.Context(), "docs/x.buzz", false)
	require.NoError(t, err)
	assert.Empty(t, diags)
}

func TestCheckFileResolvesProjectRelativeImportFromSubdirectory(t *testing.T) {
	root := writeProjectFixture(t)
	t.Chdir(filepath.Join(root, "docs"))

	diags, err := checkRunner().CheckFile(t.Context(), "x.buzz", false)
	require.NoError(t, err)
	assert.Empty(t, diags)
}

// A checker error carries the code in Code; a resolution failure renders it into Msg.
// Either names the handle, so the note can list the spells that resolve.
// The strict path `magus buzz --check` takes names Result with no import.
func TestCheckFileNamesResultWithNoImport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bare.buzz")
	src := "fun main(args: [str]) > int {\n    final r: Result::<int> = result\\ok::<int>(2);\n    return r.value!;\n}\n"
	require.NoError(t, os.WriteFile(path, []byte(src), 0o644))

	diags, err := checkRunner().CheckFile(t.Context(), path, false)
	require.NoError(t, err)
	assert.Empty(t, diags)
}

func TestUnresolvedSpellHandleReadsEitherPosition(t *testing.T) {
	handle, ok := unresolvedSpellHandle(buzz.Diagnostic{Code: unresolvedImportCode, Msg: `cannot resolve import "magus/spell/gooo"`})
	require.True(t, ok)
	assert.Equal(t, "gooo", handle)

	handle, ok = unresolvedSpellHandle(buzz.Diagnostic{Msg: unresolvedImportCode + `: cannot resolve import "magus/spell/gooo"`})
	require.True(t, ok)
	assert.Equal(t, "gooo", handle)

	_, ok = unresolvedSpellHandle(buzz.Diagnostic{Code: unresolvedImportCode, Msg: `cannot resolve import "lib"`})
	assert.False(t, ok, "only a spell import names a handle")
}

func TestCheckFileResolvesImportFromWorkspaceRootPastANestedMagusfile(t *testing.T) {
	root := writeProjectFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(root, "magus.yaml"), nil, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "docs", "magusfile.buzz"), nil, 0o644))
	t.Chdir(filepath.Join(root, "docs"))

	diags, err := checkRunner().CheckFile(t.Context(), "x.buzz", false)
	require.NoError(t, err)
	assert.Empty(t, diags)
}
