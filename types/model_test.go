package types

import (
	"testing"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An outcome recorded before attempts were numbered reads as a first attempt, so the history
// it sits in needs no rewrite, and a retryable ending writes no retry member.
func TestJobOutcomeOmitsAnUnnumberedAttemptAndARetryableEnding(t *testing.T) {
	t.Parallel()

	members := func(o JobOutcome) map[string]any {
		raw, err := json.Marshal(o)
		require.NoError(t, err)
		var m map[string]any
		require.NoError(t, json.Unmarshal(raw, &m))
		return m
	}
	first := members(JobOutcome{Job: "a", Evidence: JobEvidenceCheck, State: job.StatePass})
	assert.NotContains(t, first, "attempt")
	assert.NotContains(t, first, "retry")

	again := members(JobOutcome{Job: "a", Evidence: JobEvidenceCheck, State: job.StateFail, Attempt: 2, Retry: job.RetryAfterWidening})
	assert.Equal(t, float64(2), again["attempt"])
	assert.Equal(t, "widening", again["retry"])
}

func TestJobEvidenceVocabularyCloses(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"check", "symbol", "paths", "script", "findings"}, JobEvidence("").Values())
}
