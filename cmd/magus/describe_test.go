package main

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus"
	"github.com/egladman/magus/internal/commands"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/libs/codec/json"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/libs/testkit/register"
)

func TestDescribeNounsMatchCommandTree(t *testing.T) {
	for _, root := range commands.Root.Spec.Children {
		if root.Name != "describe" {
			continue
		}
		seen := make(map[string]bool)
		for _, child := range root.Children {
			seen[child.Name] = true
			_, ok := describeAlias[child.Name]
			assert.True(t, ok, "command noun %q has no alias", child.Name)
		}
		for noun := range describeAlias {
			assert.True(t, seen[noun], "alias %q has no command", noun)
		}
		return
	}
	t.Fatal("describe command missing")
}

// TestDescribeTargets_SpellsSorted pins that the spells a target lists come out in name
// order however the registry was filled: they used to follow the built-ins' map order, so
// `describe targets -o json` flipped between runs.
func TestDescribeTargets_SpellsSorted(t *testing.T) {
	// No two built-in spells share a target, so the fixture registers two that do, the
	// later name first.
	later := register.Spell(t, "zz-shared-target", spell.WithTargets("shared"))
	earlier := register.Spell(t, "aa-shared-target", spell.WithTargets("shared"))
	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	reg := magus.NewWorkspaceRegistry()
	reg.RegisterProject(".", magus.WithSpell(later), magus.WithSpell(earlier))
	m, err := magus.Open(t.Context(), w.Root(), magus.WithWorkspaceRegistry(reg), magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Close() })

	targets, err := m.ListTargets(t.Context())
	require.NoError(t, err)
	shared := 0
	for _, e := range targets {
		assert.Truef(t, slices.IsSorted(e.Spells), "target %q lists its spells out of order: %v", e.Name, e.Spells)
		if len(e.Spells) > 1 {
			shared++
		}
	}
	assert.NotZero(t, shared, "the fixture must bind spells that share a target, or the check proves nothing")
}

// TestDescribeWorkspacesOutput_MultiDeclared verifies that `describe workspaces`
// enumerates every declared server workspace, not just the active one.
func TestDescribeWorkspacesOutput_MultiDeclared(t *testing.T) {
	mkWorkspace := func() string {
		w := testkit.NewWorkspace(t)
		// An empty magusfile.buzz marks the directory as a workspace root.
		w.Magusfile("")
		return w.Root()
	}
	wsA, wsB := mkWorkspace(), mkWorkspace()

	saved := globalCfg
	t.Cleanup(func() { globalCfg = saved })
	globalCfg = config.Config{}
	globalCfg.Server.Workspaces = []string{wsA, wsB}

	out, err := describeWorkspacesOutput(context.Background(), "")
	require.NoError(t, err)
	require.Len(t, out, 2)
	assert.NotEqual(t, out[1].Root, out[0].Root, "expected two distinct workspace roots")
}

type describeJobRecordSuite struct {
	suite.Suite
}

func TestDescribeJobRecord(t *testing.T) { suite.Run(t, new(describeJobRecordSuite)) }

// A record that was never forked prints as a live job reads, its long write list cut. The
// job store stays as it was.
func (s *describeJobRecordSuite) TestALongRecordPrintsLikeAJob() {
	t := s.T()
	t.Cleanup(snapshotGlobals())
	global = globalFlags{}
	w := testkit.NewWorkspace(t)
	w.Write("magus.yaml", "")
	paths := make([]string, 480)
	for i := range paths {
		paths[i] = fmt.Sprintf("pkg/f%03d.go", i)
	}
	instructions := "First paragraph of the brief.\n\nSecond, with \"quotes\", kept whole."
	record, err := json.Marshal(map[string]any{
		"api_version": "safetyscissors.job/v1alpha1", "id": "rec/long",
		"agent": map[string]any{"instructions": instructions},
		"paths": map[string]any{"write": paths},
		"check": map[string]any{"target": "test", "project": "."},
	})
	s.Require().NoError(err)

	var out string
	withStdin(t, string(record), func() {
		out = captureStdout(t, func() { s.Require().NoError(describeJob(t.Context(), w.Root(), []string{"--stdin"})) })
	})
	s.Contains(out, "job: rec/long\n")
	s.Contains(out, fmt.Sprintf("\ninstructions\n%s\n", instructions))
	s.Contains(out, "\n1 problem:\n  1. [MGS3037] ", "what a fork would refuse prints after the record")
	s.Contains(out, "  pkg/f004.go\n  475 more not shown\n  next: ")
	s.NotContains(out, "pkg/f005.go")
	s.Contains(out, "\npostconditions\n")

	store, err := openJobs(t.Context(), w.Root(), jobOpen{})
	s.Require().NoError(err)
	rows, err := store.List(t.Context(), jobtypes.IncludingEnded())
	s.Require().NoError(err)
	s.Empty(rows, "describing a record writes no job")
}

// TestDescribeAlias pins that singular and plural resolve to the same canonical
// noun (kubectl-style interchangeability).
func TestDescribeAlias(t *testing.T) {
	pairs := [][2]string{
		{"module", "modules"},
		{"project", "projects"},
		{"spell", "spells"},
		{"target", "targets"},
		{"workspace", "workspaces"},
		{"mcp-tool", "mcp-tools"},
	}
	for _, p := range pairs {
		assert.Equal(t, describeAlias[p[0]], describeAlias[p[1]], "%q and %q resolve differently", p[0], p[1])
		assert.Equal(t, p[0], describeAlias[p[0]], "canonical of %q should be itself", p[0])
	}
}
