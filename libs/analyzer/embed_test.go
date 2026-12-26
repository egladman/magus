package analyzer

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type EmbedSuite struct {
	suite.Suite
	byPath map[string]Module
}

func TestEmbedSuite(t *testing.T) {
	suite.Run(t, new(EmbedSuite))
}

func (s *EmbedSuite) SetupSuite() {
	modules, err := Modules()
	s.Require().NoError(err)
	s.byPath = map[string]Module{}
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
			want = append(want, Prefix+strings.TrimSuffix(name, ".buzz"))
		}
	}
	s.Require().NotEmpty(want)
	got := make([]string, 0, len(s.byPath))
	for p := range s.byPath {
		got = append(got, p)
	}
	s.ElementsMatch(want, got)
	s.NotContains(s.byPath, Prefix+"analyzer_test")
}

func (s *EmbedSuite) TestRewritesSiblingImports() {
	adapter := s.byPath[Prefix+"adapter"].Source
	s.Contains(adapter, "\nimport \"magus/analyzer/analyzer\" as analyzer;\n")
	s.Contains(adapter, "\nimport \"magus/analyzer/finding\" as finding;\n")
	s.NotContains(adapter, "\nimport \"analyzer\"")
	s.NotContains(adapter, "\nimport \"finding\"")
}

func (s *EmbedSuite) TestKeepsOtherImports() {
	support := s.byPath[Prefix+"support"].Source
	s.Contains(support, "\nimport \"fs\";\n")
	s.Contains(support, "\nimport \"result\";\n")
	s.Contains(support, "\nimport \"magus/lint\";\n")
}

func (s *EmbedSuite) TestDocIsTheHeaderSentence() {
	s.Equal("runner runs a workspace's plan.", s.byPath[Prefix+"runner"].Doc)
}
