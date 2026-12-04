package patch

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type PatchSuite struct {
	suite.Suite
}

func TestPatchSuite(t *testing.T) {
	suite.Run(t, new(PatchSuite))
}

func (s *PatchSuite) TestStubsReportNotBuilt() {
	_, err := Apply(nil, nil)
	s.ErrorIs(err, ErrNotBuilt)
	_, err = ParsePointer("/a")
	s.ErrorIs(err, ErrNotBuilt)
}

func (s *PatchSuite) TestOpKindValid() {
	s.True(OpAdd.Valid())
	s.False(OpNone.Valid())
	s.Equal([]string{"add", "remove", "replace", "move", "copy", "test"}, OpNone.Values())
}

func (s *PatchSuite) TestPointerString() {
	s.Equal("/a~1b/c~0", Pointer{"a/b", "c~"}.String())
}
