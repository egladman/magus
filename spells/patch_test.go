package spells

import (
	"testing"

	codecjson "github.com/egladman/magus/libs/codec/json"
	jsonpatch "github.com/evanphx/json-patch/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func TestExplainCharms(t *testing.T) {
	base := []string{"tool", "golangci-lint", "run", "./..."}
	charms := map[string]Charm{
		"rw":    {Ops: []PatchOp{{Op: "add", Path: "/3", Value: "--fix"}}},
		"debug": {Ops: []PatchOp{{Op: "add", Path: "/-", Value: "-v"}}},
	}

	t.Run("one step per active charm, cumulative, sorted", func(t *testing.T) {
		steps, err := ExplainCharms(base, charms, []string{"debug", "rw"})
		require.NoError(t, err)
		// Sorted name order: debug before rw.
		assert.Equal(t, []CharmTraceStep{
			{Charm: "debug", Command: []string{"tool", "golangci-lint", "run", "./...", "-v"}},
			{Charm: "rw", Command: []string{"tool", "golangci-lint", "run", "--fix", "./...", "-v"}},
		}, steps)
	})

	t.Run("undeclared or inactive charm contributes no step", func(t *testing.T) {
		steps, err := ExplainCharms(base, charms, []string{"rw", "nope"})
		require.NoError(t, err)
		require.Len(t, steps, 1)
		assert.Equal(t, "rw", steps[0].Charm)
	})

	t.Run("no active charms yields no steps", func(t *testing.T) {
		steps, err := ExplainCharms(base, charms, nil)
		require.NoError(t, err)
		assert.Empty(t, steps)
	})

	t.Run("a charm that does not apply is an error naming it", func(t *testing.T) {
		bad := map[string]Charm{"oob": {Ops: []PatchOp{{Op: "add", Path: "/99", Value: "x"}}}}
		_, err := ExplainCharms(base, bad, []string{"oob"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "oob")
	})
}

func TestApplyPatch(t *testing.T) {
	// applies asserts a patch produces the expected argv.
	applies := func(t *testing.T, argv []string, ops []PatchOp, want []string) {
		t.Helper()
		got, err := ApplyPatch(argv, ops)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	// fails asserts a patch is rejected.
	fails := func(t *testing.T, argv []string, ops []PatchOp) {
		t.Helper()
		_, err := ApplyPatch(argv, ops)
		assert.Error(t, err)
	}

	t.Run("no ops", func(t *testing.T) {
		applies(t, []string{"a", "b"}, nil, []string{"a", "b"})
	})
	t.Run("append end", func(t *testing.T) {
		applies(t, []string{"run", "./..."}, []PatchOp{{Op: "add", Path: "/-", Value: "-v"}}, []string{"run", "./...", "-v"})
	})
	t.Run("prepend", func(t *testing.T) {
		applies(t, []string{"build"}, []PatchOp{{Op: "add", Path: "/0", Value: "-x"}}, []string{"-x", "build"})
	})
	t.Run("insert middle", func(t *testing.T) {
		applies(t, []string{"run", "./..."}, []PatchOp{{Op: "add", Path: "/1", Value: "--fix"}}, []string{"run", "--fix", "./..."})
	})
	t.Run("replace element", func(t *testing.T) {
		applies(t, []string{"-l", "."}, []PatchOp{{Op: "replace", Path: "/0", Value: "-w"}}, []string{"-w", "."})
	})
	t.Run("remove element", func(t *testing.T) {
		applies(t, []string{"mod", "tidy", "--diff"}, []PatchOp{{Op: "remove", Path: "/2"}}, []string{"mod", "tidy"})
	})
	t.Run("two removes (rust fmt)", func(t *testing.T) {
		applies(t, []string{"fmt", "--", "--check"}, []PatchOp{{Op: "remove", Path: "/2"}, {Op: "remove", Path: "/1"}}, []string{"fmt"})
	})
	t.Run("compose: insert then append", func(t *testing.T) {
		applies(t, []string{"run", "./..."}, []PatchOp{{Op: "add", Path: "/1", Value: "--fix"}, {Op: "add", Path: "/-", Value: "-v"}}, []string{"run", "--fix", "./...", "-v"})
	})
	t.Run("move", func(t *testing.T) {
		applies(t, []string{"a", "b", "c"}, []PatchOp{{Op: "move", Path: "/0", From: "/2"}}, []string{"c", "a", "b"})
	})
	t.Run("copy", func(t *testing.T) {
		applies(t, []string{"a", "b"}, []PatchOp{{Op: "copy", Path: "/-", From: "/0"}}, []string{"a", "b", "a"})
	})
	t.Run("test pass", func(t *testing.T) {
		applies(t, []string{"go", "test"}, []PatchOp{{Op: "test", Path: "/0", Value: "go"}}, []string{"go", "test"})
	})
	t.Run("test fail", func(t *testing.T) {
		fails(t, []string{"go", "test"}, []PatchOp{{Op: "test", Path: "/0", Value: "rustc"}})
	})
	t.Run("index out of range", func(t *testing.T) {
		fails(t, []string{"a"}, []PatchOp{{Op: "remove", Path: "/3"}})
	})
	t.Run("replace past end", func(t *testing.T) {
		fails(t, []string{"a"}, []PatchOp{{Op: "replace", Path: "/1", Value: "x"}})
	})
	t.Run("add past end", func(t *testing.T) {
		fails(t, []string{"a"}, []PatchOp{{Op: "add", Path: "/5", Value: "x"}})
	})
	t.Run("dash on remove invalid", func(t *testing.T) {
		fails(t, []string{"a"}, []PatchOp{{Op: "remove", Path: "/-"}})
	})
	t.Run("leading zero invalid", func(t *testing.T) {
		fails(t, []string{"a", "b"}, []PatchOp{{Op: "remove", Path: "/01"}})
	})

	// Input must never be mutated.
	base := []string{"a", "b"}
	_, err := ApplyPatch(base, []PatchOp{{Op: "add", Path: "/-", Value: "c"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, base, "base mutated")
}

func TestApplyPatchConformance(t *testing.T) {
	agrees := func(t *testing.T, argv []string, ops []PatchOp) {
		t.Helper()
		got, err := ApplyPatch(argv, ops)
		require.NoError(t, err)
		ref, err := applyWithEvanphx(argv, ops)
		require.NoError(t, err)
		assert.Equal(t, ref, got)
	}

	agrees(t, []string{"run", "./..."}, []PatchOp{{Op: "add", Path: "/-", Value: "-v"}})
	agrees(t, []string{"run", "./..."}, []PatchOp{{Op: "add", Path: "/1", Value: "--fix"}})
	agrees(t, []string{"-l", "."}, []PatchOp{{Op: "replace", Path: "/0", Value: "-w"}})
	agrees(t, []string{"mod", "tidy", "--diff"}, []PatchOp{{Op: "remove", Path: "/2"}})
	agrees(t, []string{"fmt", "--", "--check"}, []PatchOp{{Op: "remove", Path: "/2"}, {Op: "remove", Path: "/1"}})
	agrees(t, []string{"a", "b", "c"}, []PatchOp{{Op: "move", Path: "/0", From: "/2"}})
	agrees(t, []string{"a", "b"}, []PatchOp{{Op: "copy", Path: "/-", From: "/0"}})
	agrees(t, []string{"run", "./..."}, []PatchOp{{Op: "add", Path: "/1", Value: "--fix"}, {Op: "add", Path: "/-", Value: "-v"}})
}

func applyWithEvanphx(argv []string, ops []PatchOp) ([]string, error) {
	doc, err := codecjson.Marshal(argv)
	if err != nil {
		return nil, err
	}
	patchJSON, err := codecjson.Marshal(ops)
	if err != nil {
		return nil, err
	}
	patch, err := jsonpatch.DecodePatch(patchJSON)
	if err != nil {
		return nil, err
	}
	out, err := patch.Apply(doc)
	if err != nil {
		return nil, err
	}
	var res []string
	if err := codecjson.Unmarshal(out, &res); err != nil {
		return nil, err
	}
	return res, nil
}

func TestCharmConflicts(t *testing.T) {
	base := []string{"lint", "."}
	charms := map[string]Charm{
		// two charms fight over /0; "rw" sorts after "fmt", so rw wins and fmt is lost.
		"fmt": {Ops: []PatchOp{{Op: "replace", Path: "/0", Value: "format"}}},
		"rw":  {Ops: []PatchOp{{Op: "replace", Path: "/0", Value: "fix"}}},
		// disjoint appends: both survive regardless of order.
		"debug": {Ops: []PatchOp{{Op: "add", Path: "/-", Value: "-v"}}},
		"trace": {Ops: []PatchOp{{Op: "add", Path: "/-", Value: "-x"}}},
		// inert: declares no ops.
		"noop": {},
	}

	t.Run("destructive overlap is a conflict", func(t *testing.T) {
		got, err := CharmConflicts(base, charms, []string{"rw", "fmt"})
		require.NoError(t, err)
		// The losing charm is reported, and the winner is named.
		assert.Equal(t, []CharmConflict{{Name: "fmt", OverriddenBy: "rw"}}, got)
	})

	t.Run("disjoint appends do not conflict", func(t *testing.T) {
		got, err := CharmConflicts(base, charms, []string{"debug", "trace"})
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("disjoint positions do not conflict", func(t *testing.T) {
		got, err := CharmConflicts(base, charms, []string{"rw", "debug"})
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("a single charm cannot conflict", func(t *testing.T) {
		got, err := CharmConflicts(base, charms, []string{"rw"})
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("an inert charm is not a conflict", func(t *testing.T) {
		got, err := CharmConflicts(base, charms, []string{"noop", "rw"})
		require.NoError(t, err)
		assert.Empty(t, got)
	})
}

type joinFlagsSuite struct{ suite.Suite }

func TestJoinFlags(t *testing.T) { suite.Run(t, new(joinFlagsSuite)) }

var tagsJoin = map[string]string{"-tags": ","}

func (s *joinFlagsSuite) TestOneOccurrenceIsLeftAsIs() {
	for _, argv := range [][]string{
		{"test", "./..."},
		{"test", "-tags", "e2e", "./..."},
		{"test", "-tags=e2e", "./..."},
	} {
		s.Equal(argv, JoinFlags(argv, tagsJoin, nil))
	}
}

func (s *joinFlagsSuite) TestOccurrencesFoldIntoTheFirst() {
	got := JoinFlags([]string{"test", "-tags", "e2e", "-v", "-tags", "integration", "./..."}, tagsJoin, nil)
	s.Equal([]string{"test", "-tags", "e2e,integration", "-v", "./..."}, got)
}

func (s *joinFlagsSuite) TestTheFirstSpellingWins() {
	s.Equal([]string{"test", "-tags=a,b"}, JoinFlags([]string{"test", "-tags=a", "-tags", "b"}, tagsJoin, nil))
	s.Equal([]string{"test", "-tags", "a,b"}, JoinFlags([]string{"test", "-tags", "a", "-tags=b"}, tagsJoin, nil))
}

func (s *joinFlagsSuite) TestARepeatedValueIsDropped() {
	got := JoinFlags([]string{"-tags", "e2e", "-tags", "x", "-tags", "e2e"}, tagsJoin, nil)
	s.Equal([]string{"-tags", "e2e,x"}, got)
}

func (s *joinFlagsSuite) TestAGroupedFlagParenthesizesEachValue() {
	m := map[string]string{"-m": " and "}
	s.Equal([]string{"-m", "(not integration) and (a or b)"}, JoinFlags([]string{"-m", "not integration", "-m", "a or b"}, m, []string{"-m"}))
	s.Equal([]string{"-m", "a or b"}, JoinFlags([]string{"-m", "a or b"}, m, []string{"-m"}))
}

func (s *joinFlagsSuite) TestABareFlagAtTheEndIsLeftForTheTool() {
	argv := []string{"test", "-tags", "a", "-tags"}
	s.Equal(argv, JoinFlags(argv, tagsJoin, nil))
}

func (s *joinFlagsSuite) TestScanningStopsAtAPassThrough() {
	for _, sep := range []string{"--", "-args", "--args"} {
		argv := []string{"test", "-tags", "a", sep, "-tags", "b"}
		s.Equal(argv, JoinFlags(argv, tagsJoin, nil), "%s hands the rest to another program", sep)
		got := JoinFlags([]string{"test", "-tags", "a", "-tags", "b", sep, "-tags", "c"}, tagsJoin, nil)
		s.Equal([]string{"test", "-tags", "a,b", sep, "-tags", "c"}, got, "%s and what follows stay in place", sep)
	}
	argv := []string{"test", "-tags", "a", "-tags", "--", "x"}
	s.Equal(argv, JoinFlags(argv, tagsJoin, nil), "a bare flag before -- takes no value from past it")
}

func (s *joinFlagsSuite) TestADoubleDashSpellingJoins() {
	s.Equal([]string{"test", "--tags=a,b"}, JoinFlags([]string{"test", "--tags=a", "-tags", "b"}, tagsJoin, nil))
	s.Equal([]string{"test", "-tags=a,b"}, JoinFlags([]string{"test", "-tags=a", "--tags=b"}, tagsJoin, nil))
	s.Equal([]string{"test", "--tags", "a,b"}, JoinFlags([]string{"test", "--tags", "a", "--tags", "b"}, tagsJoin, nil))
	m := map[string]string{"-m": " and "}
	argv := []string{"-m", "a", "--m", "b"}
	s.Equal(argv, JoinFlags(argv, m, []string{"-m"}), "a one-letter flag has no double-dash form")
}

func (s *joinFlagsSuite) TestArgvIsNotMutated() {
	argv := []string{"-tags", "a", "-tags", "b"}
	JoinFlags(argv, tagsJoin, nil)
	s.Equal([]string{"-tags", "a", "-tags", "b"}, argv)
}
