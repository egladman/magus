package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type CollectionsSuite struct{ lowering }

func TestCollections(t *testing.T) { suite.Run(t, new(CollectionsSuite)) }

func (s *CollectionsSuite) TestCompareOfCallsRefuses() {
	s.refuses("import \"cmp\"\n\nfunc F(a, b []int) int { return cmp.Compare(len(a), len(b)) }", stdGap("cmp"), "each is read twice")
}
