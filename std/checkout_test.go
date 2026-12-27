//go:build !wasm

package std

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs/checkout"
	"github.com/egladman/magus/vouch"
)

type CheckoutSuite struct{ suite.Suite }

func TestCheckout(t *testing.T) { suite.Run(t, new(CheckoutSuite)) }

func (s *CheckoutSuite) TestRegisteredAtMagusCheckout() {
	m, ok := Get("checkout")
	s.Require().True(ok)
	s.Equal("magus/checkout", m.ImportPath())
}

func (s *CheckoutSuite) TestFindBinaryIsNullWhereNoneIsRecorded() {
	s.T().Setenv("XDG_STATE_HOME", s.T().TempDir())
	e, err := CheckoutFindBinary(s.T().Context(), "sha256:"+strings.Repeat("a", 64))
	s.Require().NoError(err)
	s.Nil(e)
}

func (s *CheckoutSuite) TestFindBinaryReadsTheRecordedEntry() {
	state := s.T().TempDir()
	s.T().Setenv("XDG_STATE_HOME", state)
	bin := filepath.Join(s.T().TempDir(), "magus")
	s.Require().NoError(os.WriteFile(bin, []byte("bytes"), 0o755))
	sum := sha256.Sum256([]byte("bytes"))
	want := vouch.Entry{Inputs: "sha256:" + strings.Repeat("a", 64), Binary: "sha256:" + hex.EncodeToString(sum[:]), Path: bin, Source: "workspace", Recorded: 1}
	index, err := vouch.Open(state)
	s.Require().NoError(err)
	_, err = index.Record(s.T().Context(), want)
	s.Require().NoError(err)
	got, err := CheckoutFindBinary(s.T().Context(), want.Inputs)
	s.Require().NoError(err)
	s.Require().NotNil(got)
	s.Equal(want.Binary, got.Binary)
	s.Equal(bin, got.Path)
}

func (s *CheckoutSuite) TestRecordBinaryRefusesARelease() {
	_, err := CheckoutRecordBinary(s.T().Context(), "release:v0.5.0:linux/amd64", "sha256:"+strings.Repeat("b", 64))
	s.ErrorContains(err, "only `magus self update` records")
}

func (s *CheckoutSuite) TestRecordBinaryIsNotBuilt() {
	_, err := CheckoutRecordBinary(s.T().Context(), "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64))
	s.ErrorContains(err, "is not built")
}

func (s *CheckoutSuite) TestListNeedsAWorkspace() {
	_, err := CheckoutList(s.T().Context(), checkout.ListOptions{})
	s.Error(err)
}

func (s *CheckoutSuite) TestListRespectsHostPermissions() {
	allowed := filesystem.ResolveRulePath(s.T().TempDir())
	ctx := sandbox.WithPolicy(s.T().Context(), &sandbox.Policy{FS: filesystem.Ruleset{Rules: []filesystem.Rule{
		{Path: allowed, Read: true, Write: true},
	}}})
	_, err := CheckoutList(ctx, checkout.ListOptions{})
	s.ErrorIs(err, types.PathReadDenied)
}
