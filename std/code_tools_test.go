//go:build !wasm

package std

import (
	"path/filepath"

	"github.com/egladman/magus/types"
)

func (s *EmitModuleSuite) TestAReplaceFromRenderRefusalIsThePlans() {
	ctx := s.inRoot()
	s.write("existing.go", "package old\n")
	replacement, err := SpliceTemplateValue(ctx, "range", "ident", "pkg")
	s.Require().NoError(err)
	patch, err := SpliceTemplatedReplace(ctx, "existing.go", "old", replacement)
	s.Require().NoError(err)

	plan, err := SplicePlan(ctx, []types.SpliceChange{patch})

	s.Require().NoError(err)
	s.Equal([]types.Refusal{{Path: "existing.go", Rule: string(types.EmitRefusedValue), Reason: `pkg: "range" is reserved, so :ident refuses it`}}, plan.Refused)
}

func (s *EmitModuleSuite) TestTemplatePatchInMixedBatch() {
	ctx := s.inRoot()
	s.write("existing.go", "package old\n")
	replacement, err := SpliceTemplateValue(ctx, "newname", "ident", "pkg")
	s.Require().NoError(err)
	patch, err := SpliceTemplatedReplace(ctx, "existing.go", "old", replacement)
	s.Require().NoError(err)
	create, err := SpliceCreate(ctx, "new.go", "package newname\n", types.CreateOptions{})
	s.Require().NoError(err)
	plan, err := SplicePlan(ctx, []types.SpliceChange{patch, create})
	s.Require().NoError(err)
	s.Require().Empty(plan.Refused)
	s.Equal([]types.SpliceChange{
		{Kind: types.ChangeReplace, Path: "existing.go", Old: "old", New: "newname", Count: types.ReplaceOnce, Syntax: types.MatchLiteral},
		create,
	}, plan.Changes)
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
