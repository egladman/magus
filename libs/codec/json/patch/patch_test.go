package patch

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type Suite struct {
	suite.Suite
}

func TestSuite(t *testing.T) {
	suite.Run(t, new(Suite))
}

func (s *Suite) TestStubsReportNotBuilt() {
	_, err := Apply(nil, nil)
	s.ErrorIs(err, ErrNotBuilt)
	_, err = ParsePointer("/a")
	s.ErrorIs(err, ErrNotBuilt)
}

func (s *Suite) TestOpKindValid() {
	s.True(OpAdd.Valid())
	s.False(OpNone.Valid())
	s.Equal([]string{"add", "remove", "replace", "move", "copy", "test"}, OpNone.Values())
}

func (s *Suite) TestPointerString() {
	s.Equal("/a~1b/c~0", Pointer{"a/b", "c~"}.String())
}
