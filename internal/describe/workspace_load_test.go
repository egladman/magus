package describe

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/types"
)

// TestWorkspaceLoadFilesFindsEveryFileTheWorkspaceMustRead is the classification behind
// the shared-checkout refusal: these are the files whose half-saved state stops EVERY
// worker in the checkout, so they are named from the tree rather than from a list.
func TestWorkspaceLoadFilesFindsEveryFileTheWorkspaceMustRead(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(body), 0o644))
	}
	write("magus.yaml", "version: 1\n")
	write("magusfile.buzz", "import \"spells/house\" as house;\nimport \"magus/spell/go\" as go;\n")
	write("spells/house.buzz", "export fun brew() {}\n")
	write("spells/unimported.buzz", "export fun cold() {}\n")
	write("docs/magusfile.buzz", "import \"spells/render\" as render;\n")
	write("docs/spells/render/spell.buzz", "export fun page() {}\n")
	write("internal/job/store.go", "package job\n")
	write("node_modules/pkg/magusfile.buzz", "export fun no() {}\n")

	got := WorkspaceLoadFiles(root)

	assert.Equal(t, []string{
		"docs/magusfile.buzz",
		"docs/spells/render/spell.buzz",
		"magus.yaml",
		"magusfile.buzz",
		"spells/house.buzz",
	}, got)
}

// TestWorkspaceLoadFilesReadsTheMagusfilesDirectoryForm covers the second magusfile
// layout, which a project using it would otherwise have unprotected.
func TestWorkspaceLoadFilesReadsTheMagusfilesDirectoryForm(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "magusfiles"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "magusfiles", "main.buzz"), []byte("import \"spells/a\" as a;\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "spells"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "spells", "a.buzz"), []byte("export fun a() {}\n"), 0o644))

	assert.Equal(t, []string{"magusfiles/main.buzz", "spells/a.buzz"}, WorkspaceLoadFiles(root))
}

type WorkspaceLoadSuite struct {
	suite.Suite
	root string
}

func TestWorkspaceLoad(t *testing.T) { suite.Run(t, new(WorkspaceLoadSuite)) }

func (s *WorkspaceLoadSuite) SetupTest() {
	s.root = s.T().TempDir()
	s.write("magusfile.buzz", "import \"magus\";\nimport \"./hack/policy/guard\" as agentpolicy;\n")
	s.write("hack/policy/guard.buzz", "import \"spells/house\" as house;\n")
	s.write("spells/house/spell.buzz", "export fun brew() > void {}\n")
}

func (s *WorkspaceLoadSuite) write(rel, body string) {
	full := filepath.Join(s.root, filepath.FromSlash(rel))
	s.Require().NoError(os.MkdirAll(filepath.Dir(full), 0o755))
	s.Require().NoError(os.WriteFile(full, []byte(body), 0o644))
}

func (s *WorkspaceLoadSuite) TestImportsAfterAMoveNamesTheBrokenImport() {
	moves := []types.Move{{From: "hack/policy/guard.buzz", To: "hack/guard.buzz"}}

	got := ImportsAfter(s.root, moves, nil, map[string][]byte{"hack/policy/guard.buzz": nil})

	s.Equal([]BrokenImport{{
		File: "magusfile.buzz", Line: 2, Column: 1, Import: "./hack/policy/guard",
		Source: "hack/policy/guard.buzz", MovedTo: "hack/guard.buzz",
	}}, got)
}

func (s *WorkspaceLoadSuite) TestImportsAfterFollowsAnImportIntoASpell() {
	got := ImportsAfter(s.root, nil, []string{"spells/house/spell.buzz"}, nil)

	s.Equal([]BrokenImport{{
		File: "hack/policy/guard.buzz", Line: 1, Column: 1, Import: "spells/house", Source: "spells/house/spell.buzz",
	}}, got)
}

func (s *WorkspaceLoadSuite) TestImportsAfterReadsTheEditedImport() {
	moves := []types.Move{{From: "hack/policy/guard.buzz", To: "hack/guard.buzz"}}
	edits := map[string][]byte{"magusfile.buzz": []byte("import \"./hack/guard\" as agentpolicy;\n")}

	s.Empty(ImportsAfter(s.root, moves, nil, edits))
}

func (s *WorkspaceLoadSuite) TestImportsAfterCannotTellForAnUnparsableImporter() {
	s.write("magusfile.buzz", "import \"./hack/policy/guard\" as agentpolicy;\nfun broken( > void {\n")

	got := ImportsAfter(s.root, nil, []string{"hack/policy/guard.buzz"}, nil)

	s.Require().Len(got, 1)
	s.Equal("magusfile.buzz", got[0].File)
	s.Contains(got[0].Reason, "does not parse")
}
