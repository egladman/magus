package jobs

import (
	"testing"

	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func applyMerge(t *testing.T, params map[string]any, base job.Job) job.Job {
	t.Helper()
	put, err := DecodePut(params)
	require.NoError(t, err)
	apply, err := PutMerge(put)
	require.NoError(t, err)
	apply(&base)
	return base
}

func applyPut(t *testing.T, put job.Put, base job.Job) job.Job {
	t.Helper()
	apply, err := PutMerge(put)
	require.NoError(t, err)
	apply(&base)
	return base
}

func TestMergeTouchesOnlyNamedFields(t *testing.T) {
	t.Parallel()

	base := job.Job{ID: "u1", Agent: &job.Agent{Instructions: "original postcondition", Model: job.Model{Tier: "bounded"}, Worker: job.Worker{Type: job.WorkerTypeResumed}}}
	got := applyMerge(t, map[string]any{"state": "running"}, base)
	assert.Equal(t, job.Job{ID: "u1", Agent: &job.Agent{Instructions: "original postcondition", Model: job.Model{Tier: "bounded"}, Worker: job.Worker{Type: job.WorkerTypeResumed}}, State: job.StateRunning}, got,
		"an absent key must not erase what an earlier put set")
	assert.Equal(t, base, applyPut(t, job.Put{}, base), "a put naming nothing changes nothing")
}

func TestMergeAnExplicitEmptyValueClears(t *testing.T) {
	t.Parallel()

	base := job.Job{ID: "u1", Agent: job.Instructed("original postcondition")}
	got := applyMerge(t, map[string]any{"agent": nil}, base)
	assert.Nil(t, got.Agent, "agent present with a null value clears it, unlike an absent key")
}

func TestMergeListAcceptsBothWireForms(t *testing.T) {
	t.Parallel()

	spaceForm := applyMerge(t, map[string]any{"paths": map[string]any{"write": "a/b c/d"}}, job.Job{})
	assert.Equal(t, []string{"a/b", "c/d"}, spaceForm.Paths.Write)

	arrayForm := applyMerge(t, map[string]any{"paths": map[string]any{"write": []any{"a/b", "c/d"}}}, job.Job{})
	assert.Equal(t, []string{"a/b", "c/d"}, arrayForm.Paths.Write)
}

type putPathsSuite struct {
	suite.Suite
}

func TestPutPathsSuite(t *testing.T) { suite.Run(t, new(putPathsSuite)) }

func (s *putPathsSuite) TestEachMemberIsSetAlone() {
	got := applyMerge(s.T(), map[string]any{"paths": map[string]any{"read": []any{"docs"}}},
		job.Job{Paths: job.Paths{Write: []string{"a.go"}, Deny: []string{"gen"}}})

	s.Equal(job.Paths{Write: []string{"a.go"}, Read: []string{"docs"}, Deny: []string{"gen"}}, got.Paths)
}

func (s *putPathsSuite) TestAJSONStringIsAnObject() {
	put, err := DecodePut(map[string]any{"paths": `{"write":["a.go"],"deny":["gen"]}`})

	s.Require().NoError(err)
	s.Equal(job.PathsPut{Write: &[]string{"a.go"}, Deny: &[]string{"gen"}}, put.Paths)
}

func (s *putPathsSuite) TestSoftPathsAreRefused() {
	_, err := DecodePut(map[string]any{"paths": map[string]any{"soft": []any{"a.go"}}})

	s.ErrorContains(err, "carry write, read, deny, not soft")
}

func (s *putPathsSuite) TestAFlatKeyIsRefused() {
	_, err := DecodePut(map[string]any{"write_paths": []any{"a.go"}})

	s.ErrorContains(err, "no field of a job row is named write_paths")
}

func (s *putPathsSuite) TestAListIsNotAnObject() {
	_, err := DecodePut(map[string]any{"paths": []any{"a.go"}})

	s.ErrorContains(err, "paths must be an object of write, read, deny")
}

// compat: see the legacy fields on Row.
func TestMergeRejectsAnUnknownState(t *testing.T) {
	t.Parallel()

	_, err := DecodePut(map[string]any{"state": "passed"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no_return")

	_, err = PutMerge(job.Put{State: new(job.State("passed"))})
	require.ErrorContains(t, err, "no_return", "a Go caller is held to the same vocabulary")
}

func TestMergeReportsEveryMistypedFieldTogether(t *testing.T) {
	t.Parallel()

	_, err := DecodePut(map[string]any{"agent": 3, "read_only": "yes", "state": "passed"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "agent")
	assert.Contains(t, err.Error(), "read_only")
	assert.Contains(t, err.Error(), "state must be one of", "a refusal PutMerge makes joins the decoding errors")
}

// A typo'd key read as a field that was taken into account, and the tool then reported
// the row as written.
func TestMergeRejectsAKeyNoRowCarries(t *testing.T) {
	t.Parallel()

	_, err := DecodePut(map[string]any{"op": "put", "id": "u1", "state": "running", "passsed": true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "passsed")
	assert.Contains(t, err.Error(), "paths,", "the message names what a put does carry")

	_, err = DecodePut(map[string]any{"op": "put", "id": "u1", "state": "running"})
	require.NoError(t, err, "op and id name the call rather than a field")
}

func TestMergeRejectsAListElementOfTheWrongType(t *testing.T) {
	t.Parallel()

	_, err := DecodePut(map[string]any{"depends_on": []any{"a", 2}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "depends_on")
}

func TestMergeReadsMaxAttemptsAsAWholeCount(t *testing.T) {
	t.Parallel()

	for _, v := range []any{3, int64(3), float64(3), " 3 "} {
		assert.Equal(t, 3, applyMerge(t, map[string]any{"max_attempts": v}, job.Job{}).MaxAttempts, "%#v", v)
	}
	assert.Zero(t, applyMerge(t, map[string]any{"max_attempts": 0}, job.Job{MaxAttempts: 2}).MaxAttempts,
		"zero clears the cap")
	for _, v := range []any{2.5, -1, "three", true} {
		_, err := DecodePut(map[string]any{"max_attempts": v})
		require.ErrorContains(t, err, "max_attempts", "%#v", v)
	}
	_, err := PutMerge(job.Put{MaxAttempts: new(-1)})
	require.ErrorContains(t, err, "max_attempts")
}

func TestMergeSetsOrClearsTheCheck(t *testing.T) {
	t.Parallel()

	base := job.Job{ID: "u1"}
	set := applyMerge(t, map[string]any{"check": "test ."}, base)
	require.False(t, set.Check.IsZero())
	assert.Equal(t, "test", checkIn(t, set.Check).Target)
	assert.Equal(t, CheckCommand(checkIn(t, set.Check)), set.Validation, "the row stores both halves")

	cleared := applyPut(t, job.Put{Check: &job.Check{}}, set)
	assert.True(t, cleared.Check.IsZero(), "a check that declares none clears it")
	assert.Empty(t, cleared.Validation)
	assert.True(t, applyMerge(t, map[string]any{"check": " "}, set).Check.IsZero(), "an empty check line clears it")

	_, err := DecodePut(map[string]any{"check": "test .", "validation": "magus run test ."})
	require.ErrorContains(t, err, "not both")
}

func TestMergeKeepsAnEntryAlone(t *testing.T) {
	t.Parallel()

	_, err := PutMerge(job.Put{Enter: new("cmd/magus/x/a.go"), Agent: job.Instructed("x"), ReadOnly: new(true)})
	require.ErrorContains(t, err, "so agent does not belong beside it")
	require.ErrorContains(t, err, "so read_only does not belong beside it")

	got := applyPut(t, job.Put{Enter: new("cmd/magus/x/a.go")}, job.Job{ID: "u1"})
	assert.Equal(t, []job.Entry{{Path: "cmd/magus/x/a.go"}}, got.Entries)
}

// A put sets a live row's brief format, or clears it back to magus.yaml's, and refuses a
// value that is neither format.
func TestPutSetsTheBriefFormat(t *testing.T) {
	t.Parallel()
	got := applyPut(t, job.Put{BriefFormat: new(job.BriefFormatBuzz)}, job.Job{ID: "u1"})
	assert.Equal(t, job.BriefFormatBuzz, got.BriefFormat)
	got = applyPut(t, job.Put{BriefFormat: new(job.BriefFormat(""))}, got)
	assert.Empty(t, got.BriefFormat)

	_, err := PutMerge(job.Put{BriefFormat: new(job.BriefFormat("json"))})
	require.ErrorContains(t, err, `brief_format "json"`)
}

func TestMergeReadsMaxClaimsAsAWholeCount(t *testing.T) {
	t.Parallel()

	for _, v := range []any{4, int64(4), float64(4), " 4 "} {
		assert.Equal(t, 4, applyMerge(t, map[string]any{"max_claims": v}, job.Job{}).MaxClaims, "%#v", v)
	}
	assert.Zero(t, applyMerge(t, map[string]any{"max_claims": 0}, job.Job{MaxClaims: 2}).MaxClaims)
	for _, v := range []any{2.5, -1, "three", true} {
		_, err := DecodePut(map[string]any{"max_claims": v})
		require.ErrorContains(t, err, "max_claims", "%#v", v)
	}
}

type putDeliverySuite struct {
	suite.Suite
}

func TestPutDelivery(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(putDeliverySuite))
}

func (s *putDeliverySuite) TestAPutSetsTheDeliveryAndParentHead() {
	got := applyPut(s.T(), job.Put{Delivery: new(job.DeliveryStacked), ParentHead: new("feat/p")}, job.Job{ID: "u1"})
	s.Equal(job.Job{ID: "u1", Delivery: job.DeliveryStacked, ParentHead: "feat/p"}, got)
}

func (s *putDeliverySuite) TestAnUnknownDeliveryIsRefused() {
	_, err := PutMerge(job.Put{Delivery: new("merge")})
	s.Require().ErrorContains(err, `delivery "merge" is not one of fold, separate, stacked`)
}

// putAgentSuite pins the agent key of a put: the whole section, strict.
type putAgentSuite struct {
	suite.Suite
}

func TestPutAgent(t *testing.T) { suite.Run(t, new(putAgentSuite)) }

func (s *putAgentSuite) TestASectionReplacesTheRowsWhole() {
	got := applyMerge(s.T(), map[string]any{"agent": map[string]any{
		"model": map[string]any{"tier": "design"}, "worker": map[string]any{"type": "resumed"},
	}}, job.Job{ID: "u1", Agent: job.Instructed("old")})
	s.Equal(&job.Agent{Model: job.Model{Tier: "design"}, Worker: job.Worker{Type: job.WorkerTypeResumed}}, got.Agent)
}

func (s *putAgentSuite) TestASectionAsAJSONStringIsRead() {
	got := applyMerge(s.T(), map[string]any{"agent": `{"instructions": "ship it", "worker": {"type": "resumed"}}`}, job.Job{ID: "u1"})
	s.Equal(job.Instructed("ship it"), got.Agent)
}

func (s *putAgentSuite) TestAnUnknownMemberIsRefused() {
	_, err := DecodePut(map[string]any{"agent": map[string]any{"criteria": "x", "worker": map[string]any{"type": "resumed"}}})
	s.ErrorContains(err, "jobs: agent must be an object")
}

func (s *putAgentSuite) TestASectionNamingNoWorkerIsRefused() {
	_, err := DecodePut(map[string]any{"agent": map[string]any{"instructions": "ship it"}})
	s.ErrorContains(err, "names no worker.type")
}

func (s *putAgentSuite) TestANewWorkerNeedsAReason() {
	_, err := DecodePut(map[string]any{"agent": map[string]any{"worker": map[string]any{"type": "new"}}})
	s.ErrorContains(err, "worker.reason")
}
