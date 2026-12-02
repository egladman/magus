package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
)

type skipUnknownKeysSuite struct {
	suite.Suite
}

func TestSkipUnknownKeysSuite(t *testing.T) {
	suite.Run(t, new(skipUnknownKeysSuite))
}

func (s *skipUnknownKeysSuite) load(doc string) (Config, error) {
	path := filepath.Join(s.T().TempDir(), Filename)
	s.Require().NoError(os.WriteFile(path, []byte(doc), 0o644))
	return Load(path)
}

func (s *skipUnknownKeysSuite) TestRefusesWithoutSkip() {
	cfg, err := s.load("concurrency: 2\nzzzzzzzz: 1\n")
	s.Require().Error(err)
	got, warnings, err := SkipUnknownKeys(cfg, err, false)
	s.Require().Error(err)
	s.Empty(warnings)
	s.Zero(got.Concurrency)
}

func (s *skipUnknownKeysSuite) TestSkipKeepsTheKnownKeysAndWarnsPerKey() {
	cfg, err := s.load("concurrency: 2\nzzzzzzzz: 1\nwatch:\n  qqqqqqqq: 2\n")
	s.Require().Error(err)
	got, warnings, err := SkipUnknownKeys(cfg, err, true)
	s.Require().NoError(err)
	s.Equal(2, got.Concurrency)
	s.Require().Len(warnings, 2)
	s.Contains(warnings[0], `line 2: skipped unknown key "zzzzzzzz"`)
	s.Contains(warnings[1], `skipped unknown key "watch.qqqqqqqq"`)
}

func (s *skipUnknownKeysSuite) TestNeverForgivesABadValue() {
	cfg, err := s.load("zzzzzzzz: 1\nconcurrency: nope\n")
	s.Require().Error(err)
	_, warnings, err := SkipUnknownKeys(cfg, err, true)
	s.Require().Error(err)
	s.Empty(warnings)
}

func (s *skipUnknownKeysSuite) TestNeverForgivesAUserKeyInARepository() {
	s.T().Setenv("XDG_CONFIG_HOME", s.T().TempDir())
	root := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(root, Filename), []byte("zzzzzzzz: 1\nuser:\n  local_only: true\n"), 0o644))
	cfg, err := LoadWorkspaceOnly(root)
	s.Require().Error(err)
	_, _, err = SkipUnknownKeys(cfg, err, true)
	s.Require().ErrorContains(err, "sets user.local_only")
}

func (s *skipUnknownKeysSuite) TestNoErrorPassesThrough() {
	cfg, err := s.load("concurrency: 3\n")
	s.Require().NoError(err)
	got, warnings, err := SkipUnknownKeys(cfg, err, false)
	s.Require().NoError(err)
	s.Empty(warnings)
	s.Equal(3, got.Concurrency)
}

func (s *skipUnknownKeysSuite) TestTheEnvironmentTurnsItOn() {
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	s.False(IgnoreUnknownKeysFromEnv(getenv))
	env[IgnoreUnknownKeysEnv] = "1"
	s.True(IgnoreUnknownKeysFromEnv(getenv))
	env[IgnoreUnknownKeysEnv] = "nope"
	s.False(IgnoreUnknownKeysFromEnv(getenv), "an unparsable value leaves the load strict")
}

func (s *skipUnknownKeysSuite) TestWarnsOncePerProcess() {
	var w bytes.Buffer
	warnings := []string{"/x/magus.yaml line 1: skipped unknown key \"once_per_process\""}
	WarnSkippedKeys(&w, warnings)
	WarnSkippedKeys(&w, warnings)
	s.Equal(fmt.Sprintf("magus: warning: %s\n", warnings[0]), w.String())
}
