package types

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/codec/json"
)

// needsApprovalWorkspace answers the two reads IndexTargetPolicies makes: the projects and a lookup
// by path. The generated WorkspaceReader mock would close an import cycle here.
type needsApprovalWorkspace struct {
	WorkspaceReader
	projects []*Project
}

func (w needsApprovalWorkspace) All() []*Project { return w.projects }

func (w needsApprovalWorkspace) Get(path string) *Project {
	for _, p := range w.projects {
		if p.Path == path {
			return p
		}
	}
	return nil
}

// TestNeedsApprovalIndexRoundTrips pins the shape the knowledge manifest stores: a target's
// ref flattened beside its reason, and an empty index as an empty object. A manifest
// records "none declared" in two bytes.
func TestNeedsApprovalIndexRoundTrips(t *testing.T) {
	ix := TargetPolicyIndex{
		Projects: []string{".", "evals"},
		Targets: []TargetPolicy{{
			TargetRef:     TargetRef{Project: ".", Target: "agent-bench-run"},
			NeedsApproval: true,
			Reason:        "launches paid sessions",
			SkipCache:     true,
			ReachedBy:     []TargetRef{{Project: ".", Target: "bench-all"}},
		}},
	}
	b, err := json.Marshal(ix)
	require.NoError(t, err)
	assert.JSONEq(t, `{"projects": [".", "evals"], "targets": [{"project": ".", "target": "agent-bench-run",
		"needs_approval": true, "reason": "launches paid sessions", "skip_cache": true, "reached_by": [{"project": ".", "target": "bench-all"}]}]}`, string(b))

	var back TargetPolicyIndex
	require.NoError(t, json.Unmarshal(b, &back))
	assert.Equal(t, ix, back)

	none, err := json.Marshal(TargetPolicyIndex{})
	require.NoError(t, err)
	assert.JSONEq(t, `{}`, string(none))
}

// TestIndexNeedsApprovalStopsAtTheFirstNeedsApprovalTarget pins the walk the record and the
// guard share. A composer reaches a needs_approval target at any depth and across projects.
// It never reaches one through another, whose approval covers its own chain.
func TestIndexNeedsApprovalStopsAtTheFirstNeedsApprovalTarget(t *testing.T) {
	root := &Project{
		Path: ".",
		TargetPolicies: map[string]Target{
			"bench": {NeedsApproval: true, NeedsApprovalReason: "launches paid sessions", SkipCache: true},
			"gated": {NeedsApproval: true, NeedsApprovalReason: "asks a person"},
			"inner": {NeedsApproval: true, NeedsApprovalReason: "runs under gated"},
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
	evals := &Project{Path: "evals", TargetPolicies: map[string]Target{"grade": {NeedsApproval: true, NeedsApprovalReason: "spends tokens"}}}
	ws := needsApprovalWorkspace{projects: []*Project{root, evals}}

	ref := func(project, target string) TargetRef { return TargetRef{Project: project, Target: target} }
	assert.Equal(t, TargetPolicyIndex{
		Projects: []string{".", "evals"},
		Targets: []TargetPolicy{
			{TargetRef: ref(".", "bench"), NeedsApproval: true, Reason: "launches paid sessions", SkipCache: true, ReachedBy: []TargetRef{ref(".", "outer"), ref(".", "suite")}},
			{TargetRef: ref(".", "gated"), NeedsApproval: true, Reason: "asks a person", ReachedBy: []TargetRef{ref(".", "via")}},
			{TargetRef: ref(".", "inner"), NeedsApproval: true, Reason: "runs under gated"},
			{TargetRef: ref("evals", "grade"), NeedsApproval: true, Reason: "spends tokens", ReachedBy: []TargetRef{ref(".", "cross")}},
		},
		Declared: []DeclaredProject{{Path: "."}, {Path: "evals"}},
	}, IndexTargetPolicies(ws))
}

// TestIndexNeedsApprovalOfAWorkspaceDeclaringNone pins the cheap case: no chain is walked.
// The projects are listed so a reader can tell a declaration of none from no record.
func TestIndexNeedsApprovalOfAWorkspaceDeclaringNone(t *testing.T) {
	ws := needsApprovalWorkspace{projects: []*Project{{Path: ".", TargetChains: map[string][]ChainStep{"ci": {{Target: "test"}}}}}}
	assert.Equal(t, TargetPolicyIndex{Projects: []string{"."}, Declared: []DeclaredProject{{Path: "."}}}, IndexTargetPolicies(ws))
}

// TestIndexDeclaresEachProjectsFootprint pins what a push check reads instead of opening
// the workspace: rooted sources, the magusfile's own order, and each target's own globs.
func TestIndexDeclaresEachProjectsFootprint(t *testing.T) {
	ws := needsApprovalWorkspace{projects: []*Project{{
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
	s.ix = IndexTargetPolicies(needsApprovalWorkspace{projects: []*Project{{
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
