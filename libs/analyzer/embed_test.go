package analyzer_test //nolint:testpairing // it imports interp/bindings, which imports std, which imports analyzer

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/interp"
	_ "github.com/egladman/magus/internal/interp/bindings"
	"github.com/egladman/magus/libs/analyzer"
	"github.com/egladman/magus/libs/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

type EmbedSuite struct {
	suite.Suite
	byPath map[string]analyzer.Module
}

func TestEmbedSuite(t *testing.T) {
	suite.Run(t, new(EmbedSuite))
}

func (s *EmbedSuite) SetupSuite() {
	modules, err := analyzer.Modules()
	s.Require().NoError(err)
	s.byPath = map[string]analyzer.Module{}
	for _, m := range modules {
		s.byPath[m.Path] = m
	}
}

func (s *EmbedSuite) TestServesEveryNonTestFile() {
	entries, err := os.ReadDir(".")
	s.Require().NoError(err)
	var want []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, ".buzz") && !strings.HasSuffix(name, "_test.buzz") {
			want = append(want, analyzer.Prefix+strings.TrimSuffix(name, ".buzz"))
		}
	}
	s.Require().NotEmpty(want)
	got := make([]string, 0, len(s.byPath))
	for p := range s.byPath {
		got = append(got, p)
	}
	s.ElementsMatch(want, got)
	s.NotContains(s.byPath, analyzer.Prefix+"analyzer_test")
}

func (s *EmbedSuite) TestRewritesSiblingImports() {
	adapter := s.byPath[analyzer.Prefix+"adapter"].Source
	s.Contains(adapter, "\nimport \"magus/analyzer/analyzer\" as analyzer;\n")
	s.Contains(adapter, "\nimport \"magus/analyzer/finding\" as finding;\n")
	s.NotContains(adapter, "\nimport \"analyzer\"")
	s.NotContains(adapter, "\nimport \"finding\"")
}

func (s *EmbedSuite) TestKeepsOtherImports() {
	support := s.byPath[analyzer.Prefix+"support"].Source
	s.Contains(support, "\nimport \"fs\";\n")
	s.Contains(support, "\nimport \"result\";\n")
	s.Contains(support, "\nimport \"magus/lint\";\n")
}

func (s *EmbedSuite) TestDocIsTheHeaderSentence() {
	s.Equal("runner runs a workspace's plan.", s.byPath[analyzer.Prefix+"runner"].Doc)
}

func (s *EmbedSuite) TestASessionImportsTheServedModules() {
	ctx := s.T().Context()
	sess, err := interp.NewBuzzReplSession(ctx, s.T().TempDir(), false)
	s.Require().NoError(err)
	t := s.T()
	t.Cleanup(func() { assert.NoError(t, sess.Close()) })
	s.Require().NoError(sess.DoString(ctx, "import \"magus/analyzer/runner\" as runner;\nimport \"magus/analyzer/support\" as support;\nfinal line = support\\lineAt(\"a\\nb\", off: 2);\n"))
	line, ok := sess.GetGlobal("line").AsNumber()
	s.Require().True(ok)
	s.InDelta(2, line, 0)
}
