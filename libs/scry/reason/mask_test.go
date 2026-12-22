package reason_test

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/scry/reason"
)

type MaskSuite struct{ suite.Suite }

func TestMask(t *testing.T) {
	suite.Run(t, new(MaskSuite))
}

func (s *MaskSuite) check(args, want []string) {
	original := append([]string{}, args...)
	got, changed := reason.Mask(args)
	s.Equal(want, got)
	s.Equal(original, args)
	if changed {
		s.NotEqual(args, got)
	} else {
		s.Equal(args, got)
	}
}

func (s *MaskSuite) TestFlag() {
	s.check([]string{"tool", "--foo=éà"}, []string{"tool", "--foo=<masked 2 chars>"})
}

func (s *MaskSuite) TestNamed() {
	s.check([]string{"tool", "--API-Key", "abc"}, []string{"tool", "--API-Key", "<masked 3 chars>"})
}

func (s *MaskSuite) TestAssignment() {
	s.check([]string{"tool", "MY_TOKEN=test"}, []string{"tool", "MY_TOKEN=<masked 4 chars>"})
}

func (s *MaskSuite) TestURL() {
	s.check([]string{"tool", "https://a:b@example.test/a?q=xyz"}, []string{"tool", "https://<masked 3 chars>@example.test/a?<masked 5 chars>"})
}

func (s *MaskSuite) TestBearer() {
	s.check([]string{"tool", "Authorization: Bearer abc"}, []string{"tool", "<masked 25 chars>"})
}

func (s *MaskSuite) TestBasic() {
	s.check([]string{"tool", "Authorization: Basic abc"}, []string{"tool", "<masked 24 chars>"})
}

func (s *MaskSuite) TestSplit() {
	s.check([]string{"tool", "-H", "Authorization:", "Bearer", "abc"}, []string{"tool", "-H", "<masked 14 chars>", "<masked 6 chars>", "<masked 3 chars>"})
}

func (s *MaskSuite) TestHeader() {
	s.check([]string{"tool", "-H", "x:y"}, []string{"tool", "-H", "<masked 3 chars>"})
}

func (s *MaskSuite) TestPrefix() {
	s.check([]string{"tool", "ghp_demo"}, []string{"tool", "<masked 8 chars>"})
}

func (s *MaskSuite) TestEncoded() {
	s.check([]string{"tool", "0123456789abcdef1234"}, []string{"tool", "<masked 20 chars>"})
}

func (s *MaskSuite) TestMixed() {
	s.check([]string{"tool", "abcdefgh!@#$%^&12345"}, []string{"tool", "<masked 20 chars>"})
}

func (s *MaskSuite) TestSubcommand() {
	s.check([]string{"tool", "push", "origin", "main"}, []string{"tool", "push", "origin", "main"})
}

func (s *MaskSuite) TestPath() {
	s.check([]string{"tool", "/tmp/folder/long-name.txt"}, []string{"tool", "/tmp/folder/long-name.txt"})
}

func (s *MaskSuite) TestPublicURL() {
	s.check([]string{"tool", "https://example.test/a"}, []string{"tool", "https://example.test/a"})
}

func (s *MaskSuite) TestFlags() {
	s.check([]string{"tool", "--dry-run", "--verbose"}, []string{"tool", "--dry-run", "--verbose"})
}

func (s *MaskSuite) TestShort() {
	s.Equal("git push", reason.Short([]string{"/bin/git", "--verbose", "push", "origin"}))
	s.Equal("git", reason.Short([]string{"git", "--token", "abc"}))
	s.Empty(reason.Short(nil))
}
