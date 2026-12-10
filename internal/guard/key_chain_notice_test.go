package guard

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

type KeychainNoticeSuite struct{ suite.Suite }

func TestKeychainNoticeSuite(t *testing.T) { suite.Run(t, new(KeychainNoticeSuite)) }

func (s *KeychainNoticeSuite) notice(command string) string {
	return keychainNotice(command, DialectBash, "8f2c6a1e", "figures/flow")
}

func (s *KeychainNoticeSuite) TestGhNamesGh() {
	s.Equal("session 8f2c6a1e, job figures/flow: `gh pr checks 183` may read your login keychain; the dialog will name gh",
		s.notice("gh pr checks 183"))
}

// A flag's value, such as a password after -w, never reaches the line.
func (s *KeychainNoticeSuite) TestSecurityNamesSecurity() {
	s.Equal("session 8f2c6a1e, job figures/flow: `security find-generic-password` may read your keychain; the dialog will name security",
		s.notice("security find-generic-password -s magus -w"))
}

func (s *KeychainNoticeSuite) TestOpNamesOp() {
	s.Equal("session 8f2c6a1e, job figures/flow: `op read op://Private/magus/token` may read your 1Password vault; the dialog will name op",
		s.notice("op read op://Private/magus/token"))
}

func (s *KeychainNoticeSuite) TestGitRemoteVerbNamesTheHelper() {
	s.Equal("session 8f2c6a1e, job figures/flow: `git push origin main` may read your login keychain; "+
		"the dialog will name your git credential helper (git-credential-osxkeychain by default)",
		s.notice("git -C ../repo push origin main"))
}

func (s *KeychainNoticeSuite) TestAnAssignmentBeforeTheChildStaysOut() {
	s.Equal("session 8f2c6a1e, job figures/flow: `gh pr list` may read your login keychain; the dialog will name gh",
		s.notice("GH_TOKEN=ghp_secret gh pr list --json number"))
}

func (s *KeychainNoticeSuite) TestNoLeaseNamesNone() {
	s.Equal("session none, job none: `gh auth status` may read your login keychain; the dialog will name gh",
		keychainNotice("gh auth status", DialectBash, "", ""))
}

func (s *KeychainNoticeSuite) TestTwoChildrenShareOneLine() {
	s.Equal("session 8f2c6a1e, job figures/flow: `git fetch origin` and `gh pr view 12` may read your login keychain; "+
		"the dialogs will name your git credential helper (git-credential-osxkeychain by default) and gh",
		s.notice("git fetch origin && gh pr view 12"))
}

func (s *KeychainNoticeSuite) TestAMagusCommandEmitsNothing() {
	s.Empty(s.notice("./magus run go::go-test . -- ./internal/guard/..."))
	s.Empty(s.notice("git status && git log -1"))
}

// The notice rides the judgment's person-only field and leaves the agent's fields alone.
func (s *KeychainNoticeSuite) TestTheNoticeGoesToTheNoticeChannelOnly() {
	ctx, _ := fleetFixture(s.T(), figuresLease())
	input := bashCall(s.T(), "8f2c6a1e", "", "gh pr checks 183")
	v := Judge(ctx, Dependencies{}, Request{Input: input, Host: "claude-code", Lease: "figures/flow"})

	v.APIVersion, v.Lease, v.LeaseFrom = "", "", ""
	s.Equal(verdict.Judgment{
		Decision: verdict.Defer,
		Notice:   "session 8f2c6a1e, job figures/flow: `gh pr checks 183` may read your login keychain; the dialog will name gh",
	}, v)
}
