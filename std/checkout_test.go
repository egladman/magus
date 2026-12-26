//go:build !wasm

package std

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs/checkout"
)

type CheckoutSuite struct{ suite.Suite }

func TestCheckout(t *testing.T) { suite.Run(t, new(CheckoutSuite)) }

func (s *CheckoutSuite) TestRegisteredAtMagusCheckout() {
	m, ok := Get("checkout")
	s.Require().True(ok)
	s.Equal("magus/checkout", m.ImportPath())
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
