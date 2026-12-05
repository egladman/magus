package source

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/testkit"
)

type FetchSuite struct {
	suite.Suite
	remote *testkit.Repo
	// pinned is the remote's first commit, which no branch tip names.
	pinned string
	// tip is the commit main and HEAD name.
	tip string
	// temp is where a scratch repository would be made.
	temp string
}

func TestFetchSuite(t *testing.T) { suite.Run(t, new(FetchSuite)) }

func (s *FetchSuite) SetupTest() {
	s.remote = testkit.NewRepository(s.T(), map[string]string{
		"README.md":  "one\n",
		"src/main.c": "int main(void) { return 0; }\n",
	})
	s.pinned = s.remote.Head()
	s.remote.Git("tag", "light", s.pinned)
	s.remote.Git("tag", "-a", "-m", "annotated", "annotated", s.pinned)
	s.tip = s.remote.Commit("second", map[string]string{"README.md": "two\n", "later.txt": "later\n"})
	s.temp = s.T().TempDir()
	s.T().Setenv("TMPDIR", s.temp)
}

func (s *FetchSuite) local() []string { return []string{"file"} }

func (s *FetchSuite) url() string { return "file://" + s.remote.Root() }

func (s *FetchSuite) out() string { return filepath.Join(s.T().TempDir(), "out") }

func (s *FetchSuite) requireNoScratchRepository() {
	entries, err := os.ReadDir(s.temp)
	s.Require().NoError(err)
	s.Empty(entries, "a scratch repository outlived the call")
}

func (s *FetchSuite) requireReadme(dir, want string) {
	readme, err := os.ReadFile(filepath.Join(dir, "README.md"))
	s.Require().NoError(err)
	s.Equal(want, string(readme))
}

func (s *FetchSuite) TestLeavesAFullCommitIDsFiles() {
	dir := s.out()

	commit, err := fetch(context.Background(), s.url(), s.pinned, dir, s.local())

	s.Require().NoError(err)
	s.Equal(s.pinned, commit.ID)
	s.Equal("init", commit.Subject)
	s.requireReadme(dir, "one\n")
	s.FileExists(filepath.Join(dir, "src", "main.c"))
	s.NoFileExists(filepath.Join(dir, "later.txt"))
	s.NoDirExists(filepath.Join(dir, ".git"))
	s.requireNoScratchRepository()
}

func (s *FetchSuite) TestFetchesTheCommitABranchNames() {
	dir := s.out()

	commit, err := fetch(context.Background(), s.url(), "refs/heads/main", dir, s.local())

	s.Require().NoError(err)
	s.Equal(s.tip, commit.ID)
	s.requireReadme(dir, "two\n")
	s.requireNoScratchRepository()
}

func (s *FetchSuite) TestFetchesTheCommitALightweightTagNames() {
	dir := s.out()

	commit, err := fetch(context.Background(), s.url(), "refs/tags/light", dir, s.local())

	s.Require().NoError(err)
	s.Equal(s.pinned, commit.ID)
	s.requireReadme(dir, "one\n")
}

func (s *FetchSuite) TestPeelsAnAnnotatedTagToItsCommit() {
	dir := s.out()

	commit, err := fetch(context.Background(), s.url(), "refs/tags/annotated", dir, s.local())

	s.Require().NoError(err)
	s.Equal(s.pinned, commit.ID, "the commit, not the tag object")
	s.requireReadme(dir, "one\n")
}

func (s *FetchSuite) TestFetchesTheRemotesHEAD() {
	dir := s.out()

	commit, err := fetch(context.Background(), s.url(), "HEAD", dir, s.local())

	s.Require().NoError(err)
	s.Equal(s.tip, commit.ID)
	s.requireReadme(dir, "two\n")
}

func (s *FetchSuite) TestFillsAnEmptyDirectoryThatExists() {
	dir := s.T().TempDir()

	_, err := fetch(context.Background(), s.url(), s.pinned, dir, s.local())

	s.Require().NoError(err)
	s.FileExists(filepath.Join(dir, "README.md"))
}

func (s *FetchSuite) TestRefusesACommitTheRemoteLacks() {
	dir := s.out()
	missing := strings.Repeat("1", 40)

	_, err := fetch(context.Background(), s.url(), missing, dir, s.local())

	s.Require().ErrorContains(err, "fetching "+missing)
	s.NoDirExists(dir)
	s.requireNoScratchRepository()
}

func (s *FetchSuite) TestRefusesARefTheRemoteLacks() {
	dir := s.out()

	_, err := fetch(context.Background(), s.url(), "refs/heads/gone", dir, s.local())

	s.Require().ErrorContains(err, "fetching refs/heads/gone")
	s.NoDirExists(dir)
	s.requireNoScratchRepository()
}

func (s *FetchSuite) TestRefusesAShortBranchName() {
	_, err := fetch(context.Background(), s.url(), "main", s.out(), s.local())

	s.Require().ErrorContains(err, "refs/heads/main or refs/tags/main")
	s.requireNoScratchRepository()
}

func (s *FetchSuite) TestRefusesAShortenedCommitID() {
	_, err := fetch(context.Background(), s.url(), s.pinned[:12], s.out(), s.local())

	s.Require().ErrorContains(err, "name a full lowercase commit id")
	s.requireNoScratchRepository()
}

func (s *FetchSuite) TestRefusesAnUppercaseCommitID() {
	_, err := fetch(context.Background(), s.url(), strings.ToUpper(s.pinned), s.out(), s.local())

	s.Require().ErrorContains(err, "name a full lowercase commit id")
	s.requireNoScratchRepository()
}

func (s *FetchSuite) TestRefusesARefThatReadsAsARefspec() {
	_, err := fetch(context.Background(), s.url(), "refs/heads/main:refs/heads/main", s.out(), s.local())

	s.Require().Error(err)
	s.requireNoScratchRepository()
}

// An empty PATH means git cannot start, so the refusal came before any process.
func (s *FetchSuite) TestRefusesAFileURLBeforeAnyProcessRuns() {
	s.T().Setenv("PATH", "")
	dir := s.out()

	_, err := Fetch(context.Background(), s.url(), s.pinned, dir)

	s.Require().ErrorContains(err, "only https is fetched")
	s.NoDirExists(dir)
	s.requireNoScratchRepository()
}

func (s *FetchSuite) TestRefusesAnSSHURL() {
	s.T().Setenv("PATH", "")

	_, err := Fetch(context.Background(), "ssh://git@example.invalid/repo.git", s.pinned, s.out())

	s.Require().ErrorContains(err, "only https is fetched")
}

func (s *FetchSuite) TestRefusesAPlainHTTPURL() {
	s.T().Setenv("PATH", "")

	_, err := Fetch(context.Background(), "http://example.invalid/repo.git", s.pinned, s.out())

	s.Require().ErrorContains(err, "only https is fetched")
}

func (s *FetchSuite) TestRefusesAnExtRemoteHelperURL() {
	s.T().Setenv("PATH", "")

	_, err := Fetch(context.Background(), "ext::sh -c true", s.pinned, s.out())

	s.Require().Error(err)
	s.requireNoScratchRepository()
}

func (s *FetchSuite) TestRefusesAURLCarryingCredentials() {
	s.T().Setenv("PATH", "")

	_, err := Fetch(context.Background(), "https://user:secret@example.invalid/repo.git", s.pinned, s.out())

	s.Require().ErrorContains(err, "carries no credentials")
}

func (s *FetchSuite) TestRefusesAURLThatWouldEndItsConfigValue() {
	s.T().Setenv("PATH", "")

	_, err := Fetch(context.Background(), "https://example.invalid/repo.git\"\n[core]\n\tsshCommand = true", s.pinned, s.out())

	s.Require().ErrorContains(err, "are not allowed")
}

// The box's own config rewrites the https URL to a local path. Only the scratch
// repository's transport rule stands between that and a fetch over file.
func (s *FetchSuite) TestRefusesAFileTransportTheBoxRewrites() {
	global := filepath.Join(s.T().TempDir(), "gitconfig")
	rewrite := strings.ReplaceAll("[url \"REMOTE\"]\n\tinsteadOf = https://example.invalid/repo.git\n", "REMOTE", s.url())
	s.Require().NoError(os.WriteFile(global, []byte(rewrite), 0o644))
	s.T().Setenv("GIT_CONFIG_GLOBAL", global)
	dir := s.out()

	_, err := Fetch(context.Background(), "https://example.invalid/repo.git", s.pinned, dir)

	s.Require().ErrorContains(err, "transport 'file' not allowed")
	s.NoDirExists(dir)
	s.requireNoScratchRepository()
}

func (s *FetchSuite) TestRefusesADestinationThatHoldsAFile() {
	dir := s.T().TempDir()
	kept := filepath.Join(dir, "kept.txt")
	s.Require().NoError(os.WriteFile(kept, []byte("mine\n"), 0o644))

	_, err := fetch(context.Background(), s.url(), s.pinned, dir, s.local())

	s.Require().ErrorContains(err, "it is not empty")
	body, readErr := os.ReadFile(kept)
	s.Require().NoError(readErr)
	s.Equal("mine\n", string(body))
	s.NoFileExists(filepath.Join(dir, "README.md"))
	s.requireNoScratchRepository()
}

func (s *FetchSuite) TestRefusesAnEmptyDestination() {
	_, err := fetch(context.Background(), s.url(), s.pinned, "", s.local())

	s.Require().ErrorContains(err, "a destination directory is required")
}

// The caller stands in a repository of its own, as a magusfile target does.
func (s *FetchSuite) TestChangesNoRefOrConfigOutsideTheScratchRepository() {
	caller := testkit.NewRepository(s.T(), map[string]string{"magusfile.buzz": "\n"})
	s.T().Chdir(caller.Root())
	callerBefore := testkit.ShareRepository(s.T(), caller.Root())
	remoteBefore := testkit.ShareRepository(s.T(), s.remote.Root())

	_, err := fetch(context.Background(), s.url(), "refs/heads/main", s.out(), s.local())

	s.Require().NoError(err)
	callerBefore.AssertUnchanged(s.T())
	remoteBefore.AssertUnchanged(s.T())
	s.requireNoScratchRepository()
}

func (s *FetchSuite) TestScratchConfigAllowsOnlyHTTPSByDefault() {
	config := scratchConfig("https://example.invalid/repo.git", false, []string{"https"})

	s.Contains(config, "[protocol]\n\tallow = never\n[protocol \"https\"]\n\tallow = always\n")
	s.NotContains(config, "[protocol \"file\"]")
	s.Contains(config, "[credential]\n\thelper =\n")
	s.Contains(config, "tagOpt = --no-tags")
}

func (s *FetchSuite) TestOnlyAFullLowercaseHexIDIsACommitID() {
	s.True(IsCommitID(s.pinned))
	s.True(IsCommitID(strings.Repeat("a", 64)))
	s.False(IsCommitID(strings.ToUpper(s.pinned)))
	s.False(IsCommitID(s.pinned[:39]))
	s.False(IsCommitID("HEAD"))
	s.False(IsCommitID("refs/heads/main"))
}
