package edit

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/types"
)

type LoadRefusalsSuite struct {
	suite.Suite
	root string
}

func TestLoadRefusals(t *testing.T) { suite.Run(t, new(LoadRefusalsSuite)) }

func (s *LoadRefusalsSuite) SetupTest() {
	s.root = s.T().TempDir()
	s.write("magusfile.buzz", "import \"magus\";\nimport \"./hack/policy/guard\" as agentpolicy;\n")
	s.write("hack/policy/guard.buzz", "export fun allow() > bool { return true; }\n")
}

func (s *LoadRefusalsSuite) write(rel, body string) {
	full := filepath.Join(s.root, filepath.FromSlash(rel))
	s.Require().NoError(os.MkdirAll(filepath.Dir(full), 0o755))
	s.Require().NoError(os.WriteFile(full, []byte(body), 0o644))
}

func (s *LoadRefusalsSuite) TestAMovedImportIsRefusedAtItsLine() {
	moves := []types.Move{{From: "hack/policy/guard.buzz", To: "hack/guard.buzz"}}

	got := LoadRefusals(s.root, moves, []string{"hack/policy/guard.buzz"}, map[string][]byte{"hack/policy/guard.buzz": nil})

	s.Equal([]types.Refusal{{
		Path: "magusfile.buzz", Line: 2, Column: 1, Rule: LoadRule,
		Reason: `import "./hack/policy/guard" reads hack/policy/guard.buzz, which this plan moves to hack/guard.buzz, and nothing else answers it, so the workspace would stop loading: add the splice\replace of this import in magusfile.buzz to the same plan`,
	}}, got)
}

func (s *LoadRefusalsSuite) TestAnUnparsableImporterIsRefusedAsUnknown() {
	s.write("magusfile.buzz", "import \"./hack/policy/guard\" as agentpolicy;\nfun broken( > void {\n")

	got := LoadRefusals(s.root, nil, []string{"hack/policy/guard.buzz"}, nil)

	s.Require().Len(got, 1)
	s.Equal("magusfile.buzz", got[0].Path)
	s.Contains(got[0].Reason, "is unknown")
}

func (s *LoadRefusalsSuite) TestNothingBrokenIsNil() {
	s.Nil(LoadRefusals(s.root, []types.Move{{From: "a.go", To: "b.go"}}, nil, nil))
}
