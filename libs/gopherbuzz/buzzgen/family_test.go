package buzzgen

import (
	"go/ast"
	"testing"

	"github.com/stretchr/testify/suite"
)

type FamilySuite struct {
	suite.Suite
}

func TestFamily(t *testing.T) { suite.Run(t, new(FamilySuite)) }

// A fan-out row is a family's own two files, so each family has both.
func (s *FamilySuite) TestEveryFamilyHasItsFileAndItsSuite() {
	for _, name := range familyNames() {
		s.FileExists(name + ".go")
		s.FileExists(name + "_test.go")
	}
}

func (s *FamilySuite) TestTwoFamiliesClaimingOneKeyPanic() {
	rule := func(*fn, *ast.CallExpr) (callText, error) { return callText{}, nil }
	s.Panics(func() {
		indexFamilies([]family{
			{name: "a", calls: map[string]stdRule{"x.Y": rule}},
			{name: "b", calls: map[string]stdRule{"x.Y": rule}},
		})
	})
}

func (s *FamilySuite) TestOneNameListedTwicePanics() {
	s.Panics(func() { indexFamilies([]family{{name: "a"}, {name: "a"}}) })
}

func (s *FamilySuite) TestSupportHoldsWhatIsUsedAndWhatThatNeeds() {
	src := supportSource(map[string]bool{"strconv": true})
	s.Contains(src, "fun atoi(")
	s.Contains(src, "object Error", "strconv's support raises errors")
	s.NotContains(src, "fun decodeRune(")
}

func (s *FamilySuite) TestSupportIsTheSameTextEveryTime() {
	used := map[string]bool{"runes": true, "fmt": true, "collections": true}
	s.Equal(supportSource(used), supportSource(used))
}
