package std

import (
	"context"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/spell"
)

type LanguagesSuite struct{ suite.Suite }

func TestLanguages(t *testing.T) { suite.Run(t, new(LanguagesSuite)) }

func (s *LanguagesSuite) TestAnUnmarkedContextHasNone() {
	langs, ok := LanguagesFromContext(context.Background())
	s.False(ok)
	s.Empty(langs)
}

func (s *LanguagesSuite) TestAWorkspaceWithoutSpellsHasAnEmptyIndex() {
	langs, ok := LanguagesFromContext(WithLanguages(context.Background(), nil))
	s.True(ok)
	s.Empty(langs)
}

func (s *LanguagesSuite) TestEachSpellContributesItsDeclaredLanguage() {
	syntax := &spell.Syntax{Comments: &spell.CommentSyntax{LineComments: []string{"//"}}}
	golang := spell.New("golang",
		spell.WithLanguage("go"),
		spell.WithLanguageExtensions([]string{".go"}),
		spell.WithSyntax(syntax))
	bare := spell.New("bare")

	langs, ok := LanguagesFromContext(WithLanguages(context.Background(), []*spell.Spell{bare, golang}))
	s.Require().True(ok)
	s.Equal([]spell.Language{{Name: "go", Extensions: []string{".go"}, Syntax: syntax}}, langs)
}
