package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type MapkeysSuite struct{ lowering }

func TestMapkeys(t *testing.T) { suite.Run(t, new(MapkeysSuite)) }

func (s *MapkeysSuite) TestStructKeyRefuses() {
	s.refuses("type K struct{ A int }\n\nfunc F(m map[K]int) int { return len(m) }", gapMapKey, "map key")
}
