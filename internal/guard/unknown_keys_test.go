package guard

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/config"
)

// unknownKeysSuite reads the workspace's notes store, one guard rule's config load. Each
// test names its own unknown key, since a skipped key is warned once per process.
type unknownKeysSuite struct {
	suite.Suite
	root string
}

func TestUnknownKeysSuite(t *testing.T) {
	suite.Run(t, new(unknownKeysSuite))
}

func (s *unknownKeysSuite) SetupTest() {
	s.root = s.T().TempDir()
	s.T().Setenv(config.IgnoreUnknownKeysEnv, "")
}

func (s *unknownKeysSuite) write(doc string) {
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, config.Filename), []byte(doc), 0o644))
}

// declaresNotes runs workspaceDeclaresNotes with stderr captured.
func (s *unknownKeysSuite) declaresNotes() (bool, string) {
	r, w, err := os.Pipe()
	s.Require().NoError(err)
	saved := os.Stderr
	os.Stderr = w
	declared := workspaceDeclaresNotes(s.root)
	os.Stderr = saved
	s.Require().NoError(w.Close())
	out, err := io.ReadAll(r)
	s.Require().NoError(err)
	return declared, string(out)
}

func (s *unknownKeysSuite) TestAnUnknownKeyLeavesTheConfigUnreadByDefault() {
	s.write("knowledge:\n  notes:\n    shared: notes\nfrom_a_newer_magus_default: 1\n")
	declared, stderr := s.declaresNotes()
	s.False(declared)
	s.Empty(stderr)
}

func (s *unknownKeysSuite) TestTheEnvironmentSkipsTheKeyAndSaysSo() {
	s.T().Setenv(config.IgnoreUnknownKeysEnv, "1")
	s.write("knowledge:\n  notes:\n    shared: notes\nfrom_a_newer_magus_skipped: 1\n")
	declared, stderr := s.declaresNotes()
	s.True(declared, "the rule judges with the known keys")
	s.Contains(stderr, `magus: warning: `)
	s.Contains(stderr, `skipped unknown key "from_a_newer_magus_skipped"`)
}

func (s *unknownKeysSuite) TestABadValueStaysUnreadWithTheEnvironmentSet() {
	s.T().Setenv(config.IgnoreUnknownKeysEnv, "1")
	s.write("knowledge:\n  notes:\n    shared: notes\nconcurrency: nope\nfrom_a_newer_magus_bad_value: 1\n")
	declared, stderr := s.declaresNotes()
	s.False(declared)
	s.Empty(stderr)
}
