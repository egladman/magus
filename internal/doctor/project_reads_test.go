package doctor

import (
	"github.com/egladman/magus/internal/describe"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/check"
)

func (s *doctorSuite) TestImplicitProjectReads() {
	nodes := describe.Extract(`import "magus";
import "project/lib";
export fun lint(ctx: magus\Context, args: [str]) > void {
    ctx.needs(lib.build);
    ctx.readsFiles([lib.file("schema.json"), "**/*.go", "library/*.go", "lib/sub/**/*.go", "lib/sub/config"]);
}
`)
	s.Require().Len(nodes, 1)
	node := nodes[0]
	s.Require().Len(node.CrossDependencies, 1)
	s.Require().Len(node.ReadsFiles, 5)

	root := &types.Project{
		Path:            ".",
		TargetInputs:    map[string][]types.InputRef{node.Name: node.ReadsFiles},
		TargetCrossDeps: map[string][]types.CrossTargetRef{node.Name: node.CrossDependencies},
	}
	lib := &types.Project{
		Path:          "lib",
		TargetOutputs: map[string][]types.OutputRef{"build": {{Glob: "schema.json"}}},
	}
	projects := []*types.Project{root, lib, {Path: "lib/sub"}}
	got := checkImplicitProjectReads(projects)
	s.Require().Equal(check.Advice, got.Status)
	s.Require().Len(got.Details, 1)
	s.Contains(got.Details[0], ".:lint")
	s.Contains(got.Details[0], "lib/sub/**/*.go")
	s.Contains(got.Details[0], `project "lib/sub"`)
	s.Contains(got.Details[0], "lib/sub/config")
	s.Contains(got.Message, ".file(")
	r := &runner{}
	s.Equal(check.OK, r.checkOutputIsAnotherProjectsSource(projects).Status)
	root.TargetInputs["other"] = []types.InputRef{{Project: ".", Glob: "lib/schema.json"}}
	s.Equal(check.Advice, r.checkOutputIsAnotherProjectsSource(projects).Status)
	delete(root.TargetInputs, "other")
	root.TargetCrossDeps[node.Name][0].Target = "other"
	s.Equal(check.Advice, r.checkOutputIsAnotherProjectsSource(projects).Status)
}

func (s *doctorSuite) TestImplicitProjectReadsResolvedOwners() {
	app := &types.Project{
		Path: "app",
		TargetInputs: map[string][]types.InputRef{
			"build": {
				{Project: "app", Glob: "../shared/config"},
				{Project: "app", Glob: "../README.md"},
				{Project: ".", Glob: "README.md"},
				{Project: "shared", Glob: "config"},
				{Project: "app", Glob: "**/*.go"},
			},
		},
		TargetUpdates: map[string][]types.UpdateRef{
			"format": {{Project: "app", Glob: "plugin/*.go"}},
		},
	}
	got := checkImplicitProjectReads([]*types.Project{app, {Path: "."}, {Path: "shared"}, {Path: "app/plugin"}})
	s.Require().Len(got.Details, 3)
	s.Contains(got.Details[0], "../README.md")
	s.Contains(got.Details[1], "../shared/config")
	s.Contains(got.Details[2], "app:format")
}
