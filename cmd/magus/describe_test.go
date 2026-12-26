package main

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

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
	"github.com/egladman/magus/vcs/checkout"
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
	s.Contains(out, fmt.Sprintf("\ntask\n%s\n", instructions))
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

type checkoutViewSuite struct {
	suite.Suite
	now  time.Time
	used checkout.Checkout
	kept checkout.Checkout
}

func TestCheckoutViews(t *testing.T) { suite.Run(t, new(checkoutViewSuite)) }

func (s *checkoutViewSuite) SetupTest() {
	s.now = time.Unix(1766650000, 0)
	s.used = checkout.Checkout{
		Path: "/repos/app-wt-login", Kind: checkout.KindMagus, Branch: "agent/login", Head: "4be2a91c0ffee",
		MadeBy: "fix/login", UsedBy: []string{"fix/login"}, Phase: checkout.PhaseUsed, Policy: checkout.PolicyRemove,
		Protections: []checkout.Protection{
			{Key: "dirty", Reason: "2 uncommitted files"},
			{Key: "used", Reason: "fix/login is working in it"},
		},
		Touched: s.now.Add(-3 * time.Hour).Unix(), KiB: 2048,
	}
	s.kept = checkout.Checkout{
		Path: "/repos/app-spike", Kind: checkout.KindOther, Branch: "spike", Head: "abc",
		UsedBy: []string{}, Phase: checkout.PhaseUnused, Policy: checkout.PolicyKeep,
		Protections: []checkout.Protection{}, KiB: -1,
	}
}

func (s *checkoutViewSuite) TestTheTableLeavesTheUsedProtectionToItsColumn() {
	var out bytes.Buffer
	s.Require().NoError(printCheckoutTable(&out, []checkout.Checkout{s.used, s.kept}, false, "/repos/app", s.now))
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	s.Require().Len(lines, 3)
	s.Equal([]string{"PHASE", "KIND", "POLICY", "AGE", "USED", "BY", "CHECKOUT", "NOTE"}, strings.Fields(lines[0]))
	s.Equal("used    magus  remove  3h   fix/login  ../app-wt-login  2 uncommitted files", lines[1])
	s.Equal("unused  other  keep    -    -          ../app-spike     magus did not make it", lines[2])
}

func (s *checkoutViewSuite) TestTheWideTableMeasures() {
	var out bytes.Buffer
	s.Require().NoError(printCheckoutTable(&out, []checkout.Checkout{s.used}, true, "", s.now))
	s.Contains(out.String(), "2 MiB")
	s.Contains(out.String(), "agent/login")
	s.Contains(out.String(), "4be2a91 ")
	s.Contains(out.String(), "/repos/app-wt-login")
}

func (s *checkoutViewSuite) TestOneRecordNamesEveryProtection() {
	var out bytes.Buffer
	printCheckout(&out, s.used, "/repos/app", s.now)
	want := `checkout:     ../app-wt-login
phase:        used by fix/login
kind:         magus, made by fix/login
policy:       remove
branch:       agent/login at 4be2a91
touched:      TOUCHED (3h ago)
size:         2 MiB
protections:  dirty        2 uncommitted files
              used         fix/login is working in it
who uses it:  magus describe job fix/login
`
	s.Equal(strings.Replace(want, "TOUCHED", time.Unix(s.used.Touched, 0).Format("2006-01-02 15:04"), 1), out.String())
	out.Reset()
	printCheckout(&out, s.kept, "", s.now)
	s.Contains(out.String(), "policy:       keep: magus did not make it\n")
	s.Contains(out.String(), "protections:  none\n")
	s.NotContains(out.String(), "touched:")
}
