package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/internal/jobs"
)

// TestParseCheckDriftArgsReadsWhatTheJobSubmits pins that the worker reads back exactly the hook
// the submitter wrote, and that a run with no flags, the one an older drift section starts, is a
// commit's.
func TestParseCheckDriftArgsReadsWhatTheJobSubmits(t *testing.T) {
	want := jobs.DriftHook{Hook: jobs.DriftHookPrePush, Remote: "origin", Pushes: []jobs.DriftPush{
		{Remote: strings.Repeat("b", 40), Local: strings.Repeat("a", 40)},
	}}
	got, err := parseCheckDriftArgs(want.Argv()[2:])
	require.NoError(t, err)
	assert.Equal(t, want, got)

	plain, err := parseCheckDriftArgs(nil)
	require.NoError(t, err)
	assert.Equal(t, jobs.DriftHook{Hook: jobs.DriftHookPostCommit}, plain)
}
