package job

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/tier"
)

type RecordSuite struct {
	suite.Suite
}

func TestRecordSuite(t *testing.T) { suite.Run(t, new(RecordSuite)) }

// Optional fields missing from the sample lines still affect older writers.
// Check carries the host's JSON. The store owns only its enclosing field.
func storedShape(t reflect.Type, records map[reflect.Type]string) string {
	if t == reflect.TypeFor[json.RawMessage]() {
		return "json.RawMessage"
	}
	switch t.Kind() {
	case reflect.Pointer:
		return "*" + storedShape(t.Elem(), records)
	case reflect.Slice:
		return "[]" + storedShape(t.Elem(), records)
	case reflect.Map:
		return "map[" + storedShape(t.Key(), records) + "]" + storedShape(t.Elem(), records)
	case reflect.Struct:
		if _, seen := records[t]; !seen && t != reflect.TypeFor[Check]() {
			records[t] = ""
			records[t] = storedFields(t, records)
		}
		return t.String()
	default:
		return t.Kind().String()
	}
}

func storedFields(t reflect.Type, records map[reflect.Type]string) string {
	fields := []string{t.String()}
	for field := range t.Fields() {
		if !field.IsExported() {
			continue
		}
		tag := field.Tag.Get("json")
		switch {
		case field.Tag.Get("codec") == "unknown":
			tag = "+extensions"
		case tag == "-":
			continue
		case tag == "" && field.Anonymous:
			tag = "embedded"
		case tag == "":
			tag = field.Name
		}
		fields = append(fields, tag+":"+storedShape(field.Type, records))
	}
	return strings.Join(fields, "\n  ")
}

func (s *RecordSuite) TestStoredShapesArePinned() {
	records := make(map[reflect.Type]string)
	for _, row := range []any{jobRecord{}, attemptRecord{}, checkRunRecord{}, grantRecord{}, gradeRecord{}} {
		storedShape(reflect.TypeOf(row), records)
	}
	got := string(APIVersion) + "\n" + strings.Join(slices.Sorted(maps.Values(records)), "\n")
	s.Equal(storedSchema, got, "classify compatibility with older readers and writers and record the store version and migration decision")
}

func BenchmarkStoredJobRead(b *testing.B) {
	line := []byte(`{"api_version":"safetyscissors.job/v1alpha1","kind":"Job","metadata":{"name":"review"},"spec":{"postconditions":[{"id":"tests","kind":"check"},{"id":"format","kind":"check"}]},"status":{"created":0,"updated":0,"registered_by":{"credential":{}}}}`)
	b.Run(json.Version(), func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var r jobRecord
			if err := json.Unmarshal(line, &r); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// readRecord is the row a line of jobs.jsonl stores, and false for a line that is not a
// row, such as the header.
func readRecord(text []byte) (Job, bool, error) {
	var r jobRecord
	if err := json.Unmarshal(text, &r); err != nil {
		return Job{}, false, err
	}
	if r.Kind != jobType().Kind {
		return Job{}, false, nil
	}
	row, err := r.job(newWireEnum[CredentialKind]())
	return row, err == nil, err
}

func (s *RecordSuite) record(source string) jobRecord {
	r := recordJob(Job{ID: "a", State: StateDeclared,
		ModelTier: &tier.Assignment{Name: "bounded", Source: tier.SourceJob}}, nil)
	r.Status.ModelTier.Source = source
	return r
}

func (s *RecordSuite) TestAnUnlistedStoredValueIsRefused() {
	_, err := s.record("row").job(newWireEnum[CredentialKind]())

	s.Require().Error(err)
	s.ErrorContains(err, `job a: "row" is not a stored Source`)
}

func (s *RecordSuite) TestAListedValueReadsAsItself() {
	got, err := s.record(string(tier.SourceMatrix)).job(newWireEnum[CredentialKind]())

	s.Require().NoError(err)
	s.Equal(tier.SourceMatrix, got.ModelTier.Source)
}

// The CamelCase an older build stored is no value of the set, so it is refused, never
// read as the value it once spelled.
func (s *RecordSuite) TestAnOlderBuildsCamelCaseValueIsRefused() {
	_, err := s.record("Matrix").job(newWireEnum[CredentialKind]())

	s.ErrorContains(err, `job a: "Matrix" is not a stored Source`)
}

func (s *RecordSuite) TestAnEmptyValueReadsEmpty() {
	got, err := s.record("").job(newWireEnum[CredentialKind]())

	s.Require().NoError(err)
	s.Empty(got.ModelTier.Source)
}

func (s *RecordSuite) TestACredentialKindTheStoreAdmitsRoundTrips() {
	kinds := newWireEnum[CredentialKind]("socket-peer")
	row := Job{ID: "a", State: StateDeclared, RegisteredBy: Origin{User: "eli", Credential: Credential{Kind: "socket-peer", ID: "c1"}}}

	got, err := recordJob(row, nil).job(kinds)

	s.Require().NoError(err)
	s.Equal(CredentialKind("socket-peer"), got.RegisteredBy.Credential.Kind)
}

func (s *RecordSuite) TestACredentialKindTheStoreDoesNotAdmitIsRefused() {
	row := Job{ID: "a", State: StateDeclared, RegisteredBy: Origin{Credential: Credential{Kind: "socket-peer"}}}

	_, err := recordJob(row, nil).job(newWireEnum[CredentialKind]())

	s.ErrorContains(err, `"socket-peer" is not a stored CredentialKind`)
}

func (s *RecordSuite) TestAMemberANewerWriterStoredGoesBackOut() {
	line := []byte(`{"api_version":"safetyscissors.job/v1alpha1","kind":"Job","metadata":{"name":"a"},"spec":{"later":1},"status":{"created":0,"updated":0,"future":{"v":2}},"extra":true}`)

	row, ok, err := readRecord(line)
	s.Require().NoError(err)
	s.Require().True(ok)
	s.Equal([]string{"extra", "spec.later", "status.future"}, row.Unknown)

	var r jobRecord
	s.Require().NoError(json.Unmarshal(line, &r))
	out, err := MarshalRecord(row, r.Unknown)
	s.Require().NoError(err)
	s.Contains(string(out), `"extra":true`)
	out, err = json.Marshal(r)
	s.Require().NoError(err)
	s.JSONEq(string(line), string(out))
}

func (s *RecordSuite) TestAPostconditionsBasesRoundTrip() {
	row := Job{ID: "a", State: StateDeclared, Postconditions: []Postcondition{{ID: "tests", Kind: PostconditionKindCheck, Expect: ExpectPassed,
		Check: checkJSON("test", "."), Accept: []Basis{BasisWitnessed, BasisAttested}}}}

	r := recordJob(row, nil)
	got, err := r.job(newWireEnum[CredentialKind]())

	s.Require().NoError(err)
	s.Equal([]string{"witnessed", "attested"}, r.Spec.Postconditions[0].Accept)
	s.Equal([]Basis{BasisWitnessed, BasisAttested}, got.Postconditions[0].Accept)
}

func (s *RecordSuite) TestAStoredDerivedPostconditionReadsBackDerived() {
	row := Job{ID: "a", State: StateDeclared, Postconditions: []Postcondition{
		{ID: "lint", Kind: PostconditionKindCheck, Check: checkJSON("lint", "."), Accept: []Basis{BasisWitnessed}, Derived: true},
		{ID: "tests", Kind: PostconditionKindCheck, Check: checkJSON("test", "."), Accept: []Basis{BasisWitnessed}}}}
	out, err := MarshalRecord(row, nil)
	s.Require().NoError(err)

	got, ok, err := readRecord(out)

	s.Require().NoError(err)
	s.Require().True(ok)
	s.Contains(string(out), `"derived":true`)
	s.True(got.Postconditions[0].Derived)
	s.False(got.Postconditions[1].Derived)
}

func (s *RecordSuite) TestAStoredBasisNoBuildSpellsIsRefused() {
	r := recordJob(Job{ID: "a", State: StateDeclared, Postconditions: []Postcondition{{ID: "tests", Kind: PostconditionKindCheck, Check: checkJSON("test", ".")}}}, nil)
	r.Spec.Postconditions[0].Accept = []string{"trusted"}

	_, err := r.job(newWireEnum[CredentialKind]())

	s.ErrorContains(err, `job a: "trusted" is not a stored Basis`)
}

func (s *RecordSuite) nestedRefusal(err error) *UnknownMemberError {
	refused, ok := errors.AsType[*UnknownMemberError](err)
	s.Require().True(ok, err)
	return refused
}

func (s *RecordSuite) TestAMemberANewerWriterStoredInAPostconditionIsRefused() {
	line := []byte(`{"api_version":"safetyscissors.job/v1alpha1","kind":"Job","metadata":{"name":"a"},` +
		`"spec":{"postconditions":[{"id":"tests","kind":"check","later":1}]},"status":{"created":0,"updated":0}}`)

	_, _, err := readRecord(line)

	refused := s.nestedRefusal(err)
	s.Equal("postconditionRecord", refused.Record)
	s.Equal([]string{"later"}, refused.Members)
}

func (s *RecordSuite) TestAMemberANewerWriterStoredTwoLevelsDownIsRefused() {
	line := []byte(`{"api_version":"safetyscissors.job/v1alpha1","kind":"Job","metadata":{"name":"a"},` +
		`"spec":{},"status":{"created":0,"updated":0,"registered_by":{"user":"eli","credential":{"id":"c1","later":true}}}}`)

	_, _, err := readRecord(line)

	s.Equal("credentialRecord", s.nestedRefusal(err).Record)
}

func (s *RecordSuite) TestNamesOnOneRejectedObjectAreReportedTogether() {
	line := []byte(`{"spec":{"postconditions":[{"z_future":1,"a_future":2}]}}`)
	var row jobRecord
	err := json.Unmarshal(line, &row)
	refused := s.nestedRefusal(err)
	s.Equal("postconditionRecord", refused.Record)
	s.Equal([]string{"a_future", "z_future"}, refused.Members)
}

func (s *RecordSuite) TestAllUnknownPathsInOneEntry() {
	const line = `{"extension":{"ok":1},"status":{"registered_by":{"credential":{"extra":1}}},"spec":{"postconditions":[{"typo":1},{"typo":2}]}}`
	var row jobRecord
	err := json.Unmarshal([]byte(line), &row)
	want := []string{"spec.postconditions[0].typo", "spec.postconditions[1].typo", "status.registered_by.credential.extra"}
	s.Equal(want, s.nestedRefusal(err).Paths)
	for _, path := range want {
		s.ErrorContains(err, path)
	}
}

func (s *RecordSuite) TestAMemberANewerWriterStoredOnAnAttemptIsRefused() {
	line := []byte(`{"api_version":"safetyscissors.job/v1alpha1","kind":"Attempt","spec":{"job":"a","n":1},"status":{"started":1,"later":1}}`)

	var r attemptRecord
	err := json.Unmarshal(line, &r)

	s.Equal("attemptStatusRecord", s.nestedRefusal(err).Record)
}

func (s *RecordSuite) TestEveryNestedRecordRoundTrips() {
	row := Job{ID: "a", State: StateDeclared, Agent: &Agent{Instructions: "go", Worker: Worker{Type: WorkerTypeNew}},
		Postconditions: []Postcondition{{ID: "tests", Kind: PostconditionKindCheck, Expect: ExpectPassed, Check: checkJSON("test", "."), Accept: []Basis{BasisWitnessed}}},
		RegisteredBy:   Origin{User: "eli"}, Worktree: &Worktree{Root: "/w", Source: "/s", Base: "abc"},
		Rejection: &Rejection{Submission: 2, Unmet: []VerificationStatus{{ID: "tests"}}, At: 1}}
	out, err := MarshalRecord(row, nil)
	s.Require().NoError(err)

	got, ok, err := readRecord(out)

	s.Require().NoError(err)
	s.Require().True(ok)
	s.Equal(row.Agent, got.Agent)
	s.Equal(row.Postconditions, got.Postconditions)
	s.Equal(row.Worktree, got.Worktree)
	s.Equal(row.Rejection, got.Rejection)
}

// A camelCase key an older build stored is no member of a nested record, so it is
// refused rather than read as a zero.
func (s *RecordSuite) TestAnOlderBuildsCamelCaseNestedKeyIsRefused() {
	line := []byte(`{"api_version":"safetyscissors.job/v1alpha1","kind":"Job","metadata":{"name":"a"},` +
		`"spec":{},"status":{"created":0,"updated":0,"registered_by":{"user":"eli","entryPoint":"cli"}}}`)

	_, _, err := readRecord(line)

	refused := s.nestedRefusal(err)
	s.Equal("originRecord", refused.Record)
	s.Equal([]string{"entryPoint"}, refused.Members)
}

// The byte-for-byte line jobs.jsonl stores: snake_case keys, Go enum values, and the check
// as the bytes the caller's CheckSpec kept.
func (s *RecordSuite) TestARowsLineIsPinned() {
	row := Job{ID: "a", State: StateRunning, Generation: 2, Created: 10, Updated: 20, Check: checkJSON("test", "."),
		DependsOn: []string{"b"}, BriefFormat: BriefFormatBuzz, ReadOnly: true, MaxAttempts: 3,
		Postconditions: []Postcondition{{ID: "lint", Kind: PostconditionKindCheck, Expect: ExpectPassed, Check: checkJSON("lint", "p"), Accept: []Basis{BasisWitnessed}}},
		RegisteredBy:   Origin{User: "eli", EntryPoint: EntryPointCLI, Credential: Credential{Kind: "socket-peer", ID: "c1"}},
		WriteProof:     WriteProofDisjoint, BaseVerdict: BaseRevisionMatch, ReportedBase: "abc",
		ModelTier: &tier.Assignment{Name: "bounded", Rank: 2, Skills: tier.SkillVariantShort, Source: tier.SourceUserMatrix}}

	out, err := MarshalRecord(row, nil)

	s.Require().NoError(err)
	s.Equal(`{"api_version":"safetyscissors.job/v1alpha1","kind":"Job","metadata":{"name":"a","generation":2},`+
		`"spec":{"depends_on":["b"],"brief_format":"buzz","max_attempts":3,"check":{"target":"test","project":"."},`+
		`"postconditions":[{"id":"lint","kind":"check","expect":"passed","check":{"target":"lint","project":"p"},"accept":["witnessed"]}],"read_only":true},`+
		`"status":{"conditions":[{"type":"Running","status":"True","observed_generation":2,"last_transition_time":"1970-01-01T00:00:20Z","reason":"Running","message":""}],`+
		`"model_tier":{"name":"bounded","rank":2,"skills":"short","source":"user-matrix"},"write_proof":"disjoint","reported_base":"abc","base_verdict":"revision-match",`+
		`"registered_by":{"user":"eli","entry_point":"cli","credential":{"class":"socket-peer","id":"c1"}},"created":10,"updated":20}}`, string(out))
}

// The job store's schema is closed, so a renamed key would stop every older checkout
// reading the store. A harness is stored as "host".
func (s *RecordSuite) TestAStoredOriginKeepsItsHostKey() {
	row := Job{ID: "a", State: StateRunning, RegisteredBy: Origin{Harness: "claude-code"}}

	out, err := MarshalRecord(row, nil)

	s.Require().NoError(err)
	s.Contains(string(out), `"registered_by":{"host":"claude-code"}`)
	s.NotContains(string(out), `"harness"`)
	back, _, err := readRecord(out)
	s.Require().NoError(err)
	s.Equal("claude-code", back.RegisteredBy.Harness)
}

func (s *RecordSuite) TestAnAttemptsLineIsPinned() {
	a := Attempt{Job: "a", N: 2, Status: AttemptStatus{Started: 1, Ended: 2, End: AttemptEndHandback, State: StateNoReturn,
		DenialsKnown: true, Retry: RetryVerdict{Retryable: true, Change: RetryAfterWidening}}}

	out, err := MarshalAttempt(a, false)

	s.Require().NoError(err)
	s.Equal(`{"api_version":"safetyscissors.job/v1alpha1","kind":"Attempt","spec":{"job":"a","n":2},`+
		`"status":{"started":1,"ended":2,"end":"handback","job_state":"no_return","denials_known":true,"retry":{"retryable":true,"change":"widening"}}}`, string(out))
}

// The v1alpha1 writer retains unknown members only at +extensions.
// A new member elsewhere can break a reader or be lost on rewrite.
const storedSchema = `safetyscissors.job/v1alpha1
job.Deferred
  item:string
  job,omitempty:string
  reason,omitempty:string
job.Deviation
  code:string
  subject:string
  reason:string
job.Model
  id,omitempty:string
  tier,omitempty:string
job.Paths
  write,omitempty:[]string
  read,omitempty:[]string
  deny,omitempty:[]string
  soft,omitempty:[]string
  remove,omitempty:[]string
job.ReleaseRequest
  id:string
  file:string
  wanted,omitempty:[]string
  by,omitempty:string
  message:string
  at:int64
job.UnattributedWrite
  path:string
  digest:string
  at:int64
job.agentRecord
  model,omitzero:job.Model
  instructions,omitempty:string
  worker:job.workerRecord
job.attemptRecord
  embedded:object.Header
  spec:job.attemptSpec
  status:job.attemptStatusRecord
job.attemptSpec
  job:string
  n:int
job.attemptStatusRecord
  rejections,omitempty:[]job.rejectionRecord
  started,omitzero:int64
  ended,omitzero:int64
  end,omitempty:string
  result,omitzero:*job.resultRecord
  job_state,omitempty:string
  observed_generation,omitzero:int
  end_reason,omitempty:string
  model_tier,omitzero:string
  checkpoint,omitempty:string
  reported_base,omitempty:string
  rework_rounds,omitzero:int
  widenings,omitzero:int
  unmet,omitempty:[]job.verificationRecord
  violations,omitempty:[]string
  failing_refs,omitempty:[]string
  denials,omitempty:[]job.denialRecord
  denials_known,omitzero:bool
  retry,omitzero:job.retryRecord
  dropped,omitzero:bool
job.checkRunRecord
  embedded:object.Header
  ref,omitempty:string
  job:string
  postcondition:string
  basis:string
  check:job.Check
  argv,omitempty:[]string
  dir,omitempty:string
  tree:string
  exit:int
  output,omitempty:string
  started:int64
  ended:int64
  moved,omitzero:bool
  signer,omitempty:string
  by,omitempty:string
job.claimEvidenceRecord
  kind:string
  subject,omitempty:string
job.claimRecord
  path:string
  evidence:job.claimEvidenceRecord
  proof:string
  at:int64
  by:job.originRecord
job.credentialRecord
  class,omitempty:string
  id,omitempty:string
  name,omitempty:string
job.denialRecord
  rule:string
  reason,omitempty:string
  action,omitempty:string
  verdict_ref,omitempty:string
  ts:int64
job.entryRecord
  path:string
  by:job.originRecord
  at:int64
  consumed,omitzero:int64
job.evidenceRecord
  gate_id:string
  output_ref:string
  owed,omitempty:string
  unrun,omitempty:string
job.gradeRecord
  embedded:object.Header
  job:string
  graded:int64
  verified:bool
  postconditions:[]job.postconditionGradeRecord
job.grantRecord
  job:string
  rule:string
  by:job.originRecord
  at:int64
  until,omitzero:int64
  attempt,omitzero:int
  revoked,omitzero:bool
job.integrationRecord
  checkout:string
  at:int64
  verified:bool
  gates,omitempty:[]job.verificationRecord
  observed_generation,omitzero:int
job.jobRecord
  embedded:object.Header
  metadata:object.Meta
  spec:job.jobSpec
  status:job.jobStatus
  +extensions:map[string]json.RawMessage
job.jobSpec
  parent,omitempty:string
  agent,omitzero:*job.agentRecord
  checkpoint,omitempty:string
  paths,omitzero:job.Paths
  depends_on,omitempty:[]string
  integrates,omitempty:[]string
  breaks,omitempty:[]string
  brief_format,omitempty:string
  delivery,omitempty:string
  parent_head,omitempty:string
  follows,omitempty:string
  max_attempts,omitzero:int
  max_claims,omitzero:int
  deferred,omitempty:[]job.Deferred
  left_unmerged,omitempty:string
  weight,omitzero:float64
  check,omitzero:job.Check
  validation,omitempty:string
  postconditions,omitempty:[]job.postconditionRecord
  read_only,omitzero:bool
  deviations,omitempty:[]job.Deviation
  +extensions:map[string]json.RawMessage
job.jobStatus
  conditions,omitempty:[]object.Condition
  model_tier,omitzero:*job.modelTierRecord
  rework_rounds,omitzero:int
  widenings,omitzero:int
  claims,omitempty:[]job.claimRecord
  landed,omitzero:bool
  head,omitempty:string
  head_unread,omitempty:string
  paused,omitzero:int64
  paused_by,omitzero:job.originRecord
  pause_reason,omitempty:string
  paused_until,omitzero:int64
  rejection,omitzero:*job.rejectionRecord
  releases,omitempty:[]job.releaseRecord
  unattributed,omitempty:[]job.UnattributedWrite
  entries,omitempty:[]job.entryRecord
  release_requests,omitempty:[]job.ReleaseRequest
  write_proof,omitempty:string
  validated,omitzero:int64
  reported_base,omitempty:string
  base_verdict,omitempty:string
  registered_by,omitzero:job.originRecord
  authority,omitempty:string
  registered,omitzero:int64
  holder_stopped,omitzero:int64
  checkout_root,omitempty:string
  forked_in,omitempty:string
  worktree,omitzero:*job.worktreeRecord
  end_reason,omitempty:string
  created:int64
  updated:int64
  deadline,omitzero:int64
  attempt,omitzero:*job.runAttemptRecord
  postcondition_attempts,omitempty:[]job.postconditionAttemptRecord
  last_run,omitzero:*job.runRecord
  integration,omitzero:*job.integrationRecord
  waiter_evidence,omitzero:*job.integrationRecord
  +extensions:map[string]json.RawMessage
job.modelTierRecord
  name:string
  rank:int
  skills:string
  source:string
  reason,omitempty:string
  site,omitempty:string
  model,omitempty:string
  shared,omitempty:[]string
job.originRecord
  user,omitempty:string
  uid,omitempty:string
  entry_point,omitempty:string
  host,omitempty:string
  session,omitempty:string
  agent,omitzero:string
  credential,omitzero:job.credentialRecord
job.postconditionAttemptRecord
  postcondition_id:string
  attempt:job.runAttemptRecord
job.postconditionGradeRecord
  postcondition:string
  ref,omitempty:string
  basis,omitempty:string
  passed:bool
  verified:bool
  violations,omitempty:[]string
job.postconditionRecord
  id:string
  description,omitempty:string
  depends_on,omitempty:[]string
  kind:string
  expect,omitempty:string
  check,omitzero:job.Check
  paths,omitempty:[]string
  symbols,omitempty:[]string
  signature,omitempty:string
  accept,omitempty:[]string
  derived,omitzero:bool
job.rejectionRecord
  submission,omitzero:int
  unmet,omitempty:[]job.verificationRecord
  violations,omitempty:[]string
  at:int64
  observed_generation,omitzero:int
job.releaseRecord
  path:string
  digest:string
  released_at:int64
  revoked,omitzero:bool
  taken_by,omitempty:string
  dead_because,omitempty:string
  narrowed,omitzero:bool
job.resultRecord
  job,omitempty:string
  changed_paths:[]string
  findings,omitempty:[]string
  validation,omitzero:job.resultValidationRecord
  verification_evidence,omitempty:[]job.evidenceRecord
  descendants,omitempty:[]string
  unresolved_risks:[]string
  follow_ups,omitempty:[]string
  observed_generation,omitzero:int
job.resultValidationRecord
  command:string
  output_ref:string
  owed,omitempty:string
  unrun,omitempty:string
job.retryRecord
  retryable:bool
  change,omitempty:string
  reason,omitempty:string
  code,omitempty:string
job.runAttemptRecord
  found:bool
  ref,omitempty:string
  timestamp_ms,omitzero:int64
  project,omitempty:string
  target,omitempty:string
  spell,omitempty:string
  failed,omitzero:bool
  attempt_id,omitempty:string
  duration_ms,omitzero:int64
  revision,omitempty:string
  dirty,omitzero:bool
  lease,omitempty:string
  extra_args,omitempty:[]string
  check,omitzero:job.Check
  checkpoint,omitempty:string
  observed_generation,omitzero:int
job.runRecord
  invocation,omitempty:string
  ended,omitzero:int64
  duration_ms,omitzero:int64
  ok:bool
  error,omitempty:string
  items_removed,omitzero:int64
  bytes_reclaimed,omitzero:int64
job.verificationRecord
  id:string
  verified:bool
  output_ref,omitempty:string
  scope,omitempty:string
  owed,omitempty:string
  violations,omitempty:[]string
job.workerRecord
  type:string
  reason,omitempty:string
job.worktreeRecord
  root:string
  source:string
  base:string
  created:int64
  binary,omitempty:string
  binary_digest,omitempty:string
  removed,omitzero:int64
  kept,omitempty:string
  made,omitzero:bool
object.Condition
  type:string
  status:string
  observed_generation,omitzero:int64
  last_transition_time:time.Time
  reason:string
  message:string
object.Header
  api_version:string
  kind:string
object.Meta
  name,omitempty:string
  generation,omitzero:int64
  annotations,omitempty:map[string]string
time.Time`
