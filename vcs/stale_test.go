package vcs

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/types"
)

// apiRoles classifies the fixture's paths as a workspace declaring project api would,
// with api/src.proto a generator's input and api/gen.go its output.
func apiRoles(_ context.Context, paths []string) ([]types.FileEntry, error) {
	var out []types.FileEntry
	for _, p := range paths {
		switch p {
		case "api/src.proto":
			out = append(out, types.FileEntry{Path: p, Role: "source", SourceOf: []string{"api"}})
		case "api/gen.go":
			out = append(out, types.FileEntry{Path: p, Role: "output", OutputOf: []string{"api"}})
		default:
			out = append(out, types.FileEntry{Path: p, Role: "unclaimed"})
		}
	}
	return out, nil
}

func everyProjectGenerates(string) bool { return true }

// commitNew records one new file on top of the checkout and returns the commit's id.
// jj then starts a new change, so the next commit stacks on this one.
func commitNew(t *testing.T, b parityBackend, dir, name, msg string) string {
	t.Helper()
	writeRepositoryFile(t, dir, name, msg+"\n")
	addPath(t, b, dir, name)
	commitAll(t, b, dir, msg)
	c, err := b.drv.FindCommit(t.Context(), dir, "")
	require.NoErrorf(t, err, "%s FindCommit", b.name)
	if b.name == "jj" {
		vcsTestRun(t, dir, "jj", "new")
	}
	return c.ID
}

// A range that changes an input and no output owes its project. The fold rewrites the
// commit that changed the input, and nothing is recorded to say so.
func TestParityStaleOutputsAnInputWithoutItsOutput(t *testing.T) {
	eachBackend(t, func(t *testing.T, b parityBackend) {
		dir := t.TempDir()
		b.init(t, dir, map[string]string{"README": "r\n"})
		base := initialCommitID(t, b, dir)
		changed := commitNew(t, b, dir, "api/src.proto", "change the input")
		head := commitNew(t, b, dir, "notes.txt", "an unrelated commit on top")

		owed, err := StaleOutputs(t.Context(), b.drv, dir, base, head, apiRoles, everyProjectGenerates)
		require.NoErrorf(t, err, "%s StaleOutputs", b.name)
		assert.Equalf(t, StaleOutput{Base: base, Head: head, Projects: []string{"api"}, Last: changed}, owed,
			"%s: the fold rewrites the commit that changed the input", b.name)
	})
}

// An output that moves in the range settles its project, whichever commit moved it.
func TestParityStaleOutputsNothingOnceTheOutputMoves(t *testing.T) {
	eachBackend(t, func(t *testing.T, b parityBackend) {
		dir := t.TempDir()
		b.init(t, dir, map[string]string{"README": "r\n"})
		base := initialCommitID(t, b, dir)
		commitNew(t, b, dir, "api/src.proto", "change the input")
		head := commitNew(t, b, dir, "api/gen.go", "regenerate")

		owed, err := StaleOutputs(t.Context(), b.drv, dir, base, head, apiRoles, everyProjectGenerates)
		require.NoErrorf(t, err, "%s StaleOutputs", b.name)
		assert.Equalf(t, StaleOutput{Base: base, Head: head}, owed, "%s", b.name)
	})
}

// A project with no generator owes nothing, since no regeneration could settle it.
func TestParityStaleOutputsOnlyGenerators(t *testing.T) {
	eachBackend(t, func(t *testing.T, b parityBackend) {
		dir := t.TempDir()
		b.init(t, dir, map[string]string{"README": "r\n"})
		base := initialCommitID(t, b, dir)
		head := commitNew(t, b, dir, "api/src.proto", "change the input")

		owed, err := StaleOutputs(t.Context(), b.drv, dir, base, head, apiRoles, func(string) bool { return false })
		require.NoErrorf(t, err, "%s StaleOutputs", b.name)
		assert.Emptyf(t, owed.Projects, "%s", b.name)
	})
}

// A range the backend cannot read is unknown, never a range that owes nothing.
func TestParityStaleOutputsRefusesAnUnreadableRange(t *testing.T) {
	eachBackend(t, func(t *testing.T, b parityBackend) {
		dir := t.TempDir()
		b.init(t, dir, map[string]string{"README": "r\n"})
		base := initialCommitID(t, b, dir)

		_, err := StaleOutputs(t.Context(), b.drv, dir, base, "no-such-revision", apiRoles, everyProjectGenerates)
		assert.Errorf(t, err, "%s", b.name)
	})
}

// A base the repository lacks names the setting that declares the right one.
func TestParityStaleOutputsNamesTheBaseSetting(t *testing.T) {
	eachBackend(t, func(t *testing.T, b parityBackend) {
		dir := t.TempDir()
		b.init(t, dir, map[string]string{"README": "r\n"})
		head := initialCommitID(t, b, dir)

		_, err := StaleOutputs(t.Context(), b.drv, dir, "no-such-base", head, apiRoles, everyProjectGenerates)
		require.Errorf(t, err, "%s", b.name)
		assert.Containsf(t, err.Error(), "set vcs.base_ref in magus.yaml or MAGUS_VCS_BASE_REF", "%s", b.name)
	})
}
