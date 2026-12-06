package types

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/codec/json"
)

// humanOnlyWorkspace answers the two reads IndexTargetPolicies makes: the projects and a lookup
// by path. The generated WorkspaceReader mock would close an import cycle here.
type humanOnlyWorkspace struct {
	WorkspaceReader
	projects []*Project
}

func (w humanOnlyWorkspace) All() []*Project { return w.projects }

func (w humanOnlyWorkspace) Get(path string) *Project {
	for _, p := range w.projects {
		if p.Path == path {
			return p
		}
	}
	return nil
}

// TestHumanOnlyIndexRoundTrips pins the shape the knowledge manifest stores: a target's
// ref flattened beside its reason, and an index that declares nothing encoded as an empty
// object, so a manifest records "none declared" in two bytes.
func TestHumanOnlyIndexRoundTrips(t *testing.T) {
	ix := TargetPolicyIndex{
		Projects: []string{".", "evals"},
		Targets: []TargetPolicy{{
			TargetRef: TargetRef{Project: ".", Target: "agent-bench-run"},
			HumanOnly: true,
			Reason:    "launches paid sessions",
			SkipCache: true,
			ReachedBy: []TargetRef{{Project: ".", Target: "bench-all"}},
		}},
	}
	b, err := json.Marshal(ix)
	require.NoError(t, err)
	assert.JSONEq(t, `{"projects": [".", "evals"], "targets": [{"project": ".", "target": "agent-bench-run",
		"human_only": true, "reason": "launches paid sessions", "skip_cache": true, "reached_by": [{"project": ".", "target": "bench-all"}]}]}`, string(b))

	var back TargetPolicyIndex
	require.NoError(t, json.Unmarshal(b, &back))
	assert.Equal(t, ix, back)

	none, err := json.Marshal(TargetPolicyIndex{})
	require.NoError(t, err)
	assert.JSONEq(t, `{}`, string(none))
}

// TestIndexHumanOnlyStopsAtTheFirstHumanOnlyTarget pins the walk the record and the guard
// share: a composer reaches a human_only target through any depth and across projects, but
// never through another human_only target, whose approval covers its own chain.
func TestIndexHumanOnlyStopsAtTheFirstHumanOnlyTarget(t *testing.T) {
	root := &Project{
		Path: ".",
		TargetPolicies: map[string]Target{
			"bench": {HumanOnly: true, HumanOnlyReason: "launches paid sessions", SkipCache: true},
			"gated": {HumanOnly: true, HumanOnlyReason: "asks a person"},
			"inner": {HumanOnly: true, HumanOnlyReason: "runs under gated"},
			"lint":  {SkipCache: true},
		},
		TargetChains: map[string][]ChainStep{
			"suite": {{Target: "bench"}, {Target: "lint"}},
			"outer": {{Target: "suite"}},
			"cross": {{Project: "evals", Target: "grade"}},
			"gated": {{Target: "inner"}},
			"via":   {{Target: "gated"}},
		},
	}
	evals := &Project{Path: "evals", TargetPolicies: map[string]Target{"grade": {HumanOnly: true, HumanOnlyReason: "spends tokens"}}}
	ws := humanOnlyWorkspace{projects: []*Project{root, evals}}

	ref := func(project, target string) TargetRef { return TargetRef{Project: project, Target: target} }
	assert.Equal(t, TargetPolicyIndex{
		Projects: []string{".", "evals"},
		Targets: []TargetPolicy{
			{TargetRef: ref(".", "bench"), HumanOnly: true, Reason: "launches paid sessions", SkipCache: true, ReachedBy: []TargetRef{ref(".", "outer"), ref(".", "suite")}},
			{TargetRef: ref(".", "gated"), HumanOnly: true, Reason: "asks a person", ReachedBy: []TargetRef{ref(".", "via")}},
			{TargetRef: ref(".", "inner"), HumanOnly: true, Reason: "runs under gated"},
			{TargetRef: ref("evals", "grade"), HumanOnly: true, Reason: "spends tokens", ReachedBy: []TargetRef{ref(".", "cross")}},
		},
		Declared: []DeclaredProject{{Path: "."}, {Path: "evals"}},
	}, IndexTargetPolicies(ws))
}

// TestIndexHumanOnlyOfAWorkspaceDeclaringNone pins the cheap case: the projects are listed
// so a reader can tell a declaration of none from no record, and no chain is walked.
func TestIndexHumanOnlyOfAWorkspaceDeclaringNone(t *testing.T) {
	ws := humanOnlyWorkspace{projects: []*Project{{Path: ".", TargetChains: map[string][]ChainStep{"ci": {{Target: "test"}}}}}}
	assert.Equal(t, TargetPolicyIndex{Projects: []string{"."}, Declared: []DeclaredProject{{Path: "."}}}, IndexTargetPolicies(ws))
}

// TestIndexDeclaresEachProjectsFootprint pins what a push check reads instead of opening
// the workspace: rooted sources, the magusfile's own order, and each target's own globs.
func TestIndexDeclaresEachProjectsFootprint(t *testing.T) {
	ws := humanOnlyWorkspace{projects: []*Project{{
		Path:             "libs/a",
		Sources:          []Glob{{Pattern: "**/*.go"}},
		MagusfileTargets: []string{"test", "generate"},
		TargetInputs:     map[string][]InputRef{"test": {{Glob: "**/*.go"}}},
		TargetOutputs:    map[string][]OutputRef{"generate": {{Glob: "gen/*.go"}}},
	}}}

	p, ok := IndexTargetPolicies(ws).Project("libs/a")
	assert.True(t, ok)
	assert.Equal(t, DeclaredProject{
		Path:      "libs/a",
		Sources:   []Glob{{Pattern: "libs/a/**/*.go"}},
		Magusfile: []string{"test", "generate"},
		Targets: []DeclaredTarget{
			{Name: "generate", Outputs: []Glob{{Pattern: "libs/a/gen/*.go"}}},
			{Name: "test", Inputs: []Glob{{Pattern: "libs/a/**/*.go"}}},
		},
	}, p)
	_, ok = p.Target("lint")
	assert.False(t, ok, "lint declares nothing")
}

// productIndexSuite pins how a product declaration reaches the guard's index.
type productIndexSuite struct {
	suite.Suite
	ix TargetPolicyIndex
}

func TestProductIndexSuite(t *testing.T) {
	suite.Run(t, new(productIndexSuite))
}

func (s *productIndexSuite) SetupTest() {
	s.ix = IndexTargetPolicies(humanOnlyWorkspace{projects: []*Project{{
		Path: ".",
		TargetPolicies: map[string]Target{
			"go-build": {Relinks: "./magus", Product: "bin/magus", ProductTarget: "go-build-product"},
		},
	}}})
}

func (s *productIndexSuite) TestTheProductTargetFindsItsRelinkingPolicy() {
	pol, ok := s.ix.ProductBuild(TargetRef{Project: ".", Target: "go-build-product"})
	s.Require().True(ok)
	s.Equal(TargetPolicy{
		TargetRef: TargetRef{Project: ".", Target: "go-build"},
		Relinks:   "./magus", Product: "bin/magus", ProductTarget: "go-build-product",
	}, pol)
}

func (s *productIndexSuite) TestTheRelinkingTargetIsNotItsOwnProductBuild() {
	_, ok := s.ix.ProductBuild(TargetRef{Project: ".", Target: "go-build"})
	s.False(ok)
}

func (s *productIndexSuite) TestAnotherProjectsTargetIsNoProductBuild() {
	_, ok := s.ix.ProductBuild(TargetRef{Project: "web", Target: "go-build-product"})
	s.False(ok)
}

func (s *productIndexSuite) TestProductsListsEveryProductPath() {
	s.Equal([]string{"bin/magus"}, s.ix.Products())
}
