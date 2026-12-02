//go:build !wasm

package std

import (
	"path/filepath"

	"github.com/egladman/magus/types"
)

func (s *EmitModuleSuite) TestTemplatePatchInMixedBatch() {
	ctx := s.inRoot()
	s.write("existing.go", "package old\n")
	replacement, err := EmitInterpolation(ctx, "newname", "ident", "pkg")
	s.Require().NoError(err)
	patch, err := EmitPatch(ctx, "existing.go", "old", replacement)
	s.Require().NoError(err)
	s.Require().Nil(patch.Error)
	create, err := SpliceCreate(ctx, "new.go", "package newname\n")
	s.Require().NoError(err)
	plan, err := SplicePlan(ctx, []types.EditChange{patch.Value, create})
	s.Require().NoError(err)
	s.Require().Empty(plan.Refused)
	s.Equal("package old\n", s.read("existing.go"))
	s.Require().NoFileExists(filepath.Join(s.root, "new.go"))
	s.write("existing.go", "package other\n")
	applied, err := SpliceApply(ctx, plan)
	s.Require().NoError(err)
	s.Require().NotNil(applied.Error)
	s.Require().NoFileExists(filepath.Join(s.root, "new.go"))
	s.write("existing.go", "package old\n")
	applied, err = SpliceApply(ctx, plan)
	s.Require().NoError(err)
	s.Require().Nil(applied.Error)
	s.Equal("package newname\n", s.read("existing.go"))
	s.Equal("package newname\n", s.read("new.go"))
}
