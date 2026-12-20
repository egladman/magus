package jobs

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/reagent/object"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// declaration renders one input record at the version this magus accepts, with members
// spliced in after it.
//
// The version is READ from the constant rather than typed as a digit. Every fixture below
// asserts something about a record the decoder got far enough to look INSIDE, so a stale
// digit does not fail them honestly: it fails them at the version check, which is a
// different refusal than the one each one names. TestDecodeDeclarationRefusesTheStoresOwnFields
// says so in its own body and then asserts it, and it is the reason this helper exists.
func declaration(members ...string) *strings.Reader {
	body := fmt.Sprintf(`{"api_version":%q`, job.APIVersion)
	for _, m := range members {
		body += "," + m
	}
	return strings.NewReader(body + "}")
}

// compat: see types.LegacySpellings. A client one release behind still registers, and
// one that names a field twice is refused rather than silently taking either spelling.
func TestDecodeDeclarationReadsAFieldUnderItsOldName(t *testing.T) {
	t.Parallel()

	row, _, err := decodeDeclaration(declaration(
		`"id":"adj/ledger"`, `"owned_paths":["internal/ledger"]`,
		`"forbidden_paths":["MAGUS.md"]`, `"focus":["internal/hint"]`))
	require.NoError(t, err)
	require.Equal(t, job.Declaration{
		Schema: job.Schema{Version: job.APIVersion},
		ID:     "adj/ledger",
		Paths: job.Paths{
			Write: []string{"internal/ledger"},
			Read:  []string{"internal/hint"},
			Deny:  []string{"MAGUS.md"},
		},
	}, row)
}

func TestDecodeDeclarationRefusesAFieldSpelledBothWays(t *testing.T) {
	t.Parallel()

	_, _, err := decodeDeclaration(declaration(`"id":"adj/ledger"`, `"owned_paths":["a"]`, `"paths":{"write":["b"]}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "owned_paths")
}

// A field the grader never reads looks to its author exactly like one that was taken into
// account, which is how a report carrying `confidence: high` read as thorough.
func TestDecodeRejectsFieldsNobodyAskedFor(t *testing.T) {
	t.Parallel()

	_, err := DecodeResult(strings.NewReader(
		`{"api_version":"safetyscissors.job-result/v1alpha2","changed_paths":["a.go"],"validation":{"command":"c","output_ref":"r"},` +
			`"unresolved":{"risks":[]},"confidence":"high"}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "confidence")
}

// The version is read before anything else, so a sender one release ahead is told what
// this magus accepts rather than watching a field it was told to send be called unknown.
func TestDecodeNamesTheVersionsItAccepts(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"flat risks from v1alpha1":  `{"api_version":"safetyscissors.job-result/v1alpha1","unresolved_risks":["not checked"]}`,
		"a version from the future": `{"api_version":"safetyscissors.job-result/v1alpha3","changed_paths":[],"validation":{"command":"c","output_ref":"r"},"unresolved":{"risks":[]},"next_field":1}`,
		"no version at all":         `{"changed_paths":[],"validation":{"command":"c","output_ref":"r"},"unresolved":{"risks":[]}}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := DecodeResult(strings.NewReader(raw))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "safetyscissors.job-result/v1alpha2")
			assert.NotContains(t, err.Error(), "next_field", "the version is the reason, not the field")
		})
	}
}

// A record at the version this magus reads is read.
func TestDecodeReadsItsOwnVersion(t *testing.T) {
	t.Parallel()

	rep, err := DecodeResult(strings.NewReader(
		`{"api_version":"safetyscissors.job-result/v1alpha2","changed_paths":[],"validation":{"command":"c","output_ref":"r"},"unresolved":{"risks":[]}}`))
	require.NoError(t, err)
	assert.Equal(t, object.Version(job.ResultAPIVersion), rep.Version)

	row, _, err := decodeDeclaration(strings.NewReader(`{"api_version":"safetyscissors.job/v1alpha1","id":"adj/store"}`))
	require.NoError(t, err)
	assert.Equal(t, job.Declaration{Schema: job.Schema{Version: job.APIVersion}, ID: "adj/store"}, row)
}

// A record demanding a feature this magus lacks is refused by name; one naming a feature
// it has is read.
func TestDecodeRefusesAnUnmetRequirement(t *testing.T) {
	t.Parallel()

	_, _, err := decodeDeclaration(declaration(`"requires":["never-implemented"]`, `"id":"adj/store"`))
	assert.Equal(t, fmt.Sprintf(`jobs: the job requires "never-implemented", which this magus (%s) lacks, update magus`,
		job.APIVersion), err.Error())

	row, _, err := decodeDeclaration(declaration(`"requires":["claim-declarations"]`, `"id":"adj/store"`))
	require.NoError(t, err)
	assert.Equal(t, []string{"claim-declarations"}, row.Requires)
}

func TestDecodeReportReadsAWellFormedOne(t *testing.T) {
	t.Parallel()

	rep, err := DecodeResult(strings.NewReader(
		`{"api_version":"safetyscissors.job-result/v1alpha2","job":"adj/store","changed_paths":["internal/ledger/store.go"],` +
			`"validation":{"command":"magus run test internal/ledger","output_ref":"out1a2b"},` +
			`"unresolved":{"risks":["the archive is never read back"]}}`))
	require.NoError(t, err)
	assert.Equal(t, "adj/store", rep.Job)
	assert.Equal(t, "out1a2b", rep.Validation.OutputRef)
	assert.Equal(t, []string{"the archive is never read back"}, rep.Unresolved.Risks)
}

// A row a client sends carries what it DECLARES. The store's own fields are not on the
// input type at all, which is what makes sending one an error instead of a lie recorded.
func TestDecodeDeclarationRefusesTheStoresOwnFields(t *testing.T) {
	t.Parallel()

	for _, field := range []struct{ name, member string }{
		{"created", `"created":1`},
		{"registered_by", `"registered_by":{"session":"someone"}`},
		{"releases", `"releases":[]`},
	} {
		_, _, err := decodeDeclaration(declaration(`"id":"adj/store"`, field.member))
		require.Error(t, err, field.name)
		// The refusal has to NAME the field. An error alone is satisfied by the version
		// check too, so a fixture whose schema_version fell behind would leave this
		// passing while testing nothing it claims to.
		assert.Contains(t, err.Error(), field.name, field.name)
		assert.NotContains(t, err.Error(), "accepts version", field.name)
	}
}

func TestDecodeDeclarationValidatesWhatItRead(t *testing.T) {
	t.Parallel()

	_, _, err := decodeDeclaration(declaration(`"id":"adj store"`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a lease id")

	_, _, err = decodeDeclaration(declaration(`"id":"adj/store"`, `"state":"done"`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no_return")

	row, _, err := decodeDeclaration(declaration(
		`"id":"adj/store"`, `"paths":{"write":["internal/ledger"]}`, `"state":"declared"`))
	require.NoError(t, err)
	assert.Equal(t, job.StateDeclared, row.State)
}

// `magus job apply -f` reads a manifest the three ways one arrives: one record, an array,
// or one per line. Each record is decoded strictly, and a bad one is named by position.
func TestDecodeDeclarationsReadsEveryShapeAndNamesABadRecord(t *testing.T) {
	t.Parallel()

	a := declaration(`"id":"a"`)
	one, err := io.ReadAll(a)
	require.NoError(t, err)
	two := fmt.Sprintf(`{"api_version":%q,"id":"b"}`, job.APIVersion)
	for name, raw := range map[string]string{
		"an array": fmt.Sprintf("[%s,%s]", string(one), two),
		"one per line": fmt.Sprintf(`%s

%s
`, string(one), two),
	} {
		rows, _, err := DecodeDeclarations(strings.NewReader(raw))
		require.NoError(t, err, name)
		assert.Equal(t, []string{"a", "b"}, []string{rows[0].ID, rows[1].ID}, name)
	}
	rows, _, err := DecodeDeclarations(strings.NewReader(string(one)))
	require.NoError(t, err)
	assert.Len(t, rows, 1)

	bad := fmt.Sprintf(`{"api_version":%q,"id":"c","confidence":"high"}`, job.APIVersion)
	_, _, err = DecodeDeclarations(strings.NewReader(fmt.Sprintf("%s\n%s\n%s", string(one), two, bad)))
	require.ErrorContains(t, err, "record 3:")
	assert.Contains(t, err.Error(), "confidence")
	_, _, err = DecodeDeclarations(strings.NewReader(fmt.Sprintf("%s\n%s", string(one), string(one))))
	require.ErrorContains(t, err, "a is record 1 too")
}

// A member added to job.Job alone becomes one apply silently drops. The list pins that,
// so the field's author decides whether the store computes it or a declaration carries it.
func TestStoreStampedIsWhatJobHasAndDeclarationLacks(t *testing.T) {
	t.Parallel()

	assert.ElementsMatch(t, []string{
		"unknown", "releases", "unattributed", "entries", "release_requests", "write_proof", "validated", "reported_base",
		"base_verdict", "registered_by", "authority", "registered", "checkout_root", "forked_in", "worktree", "end_reason", "created",
		"updated", "deadline", "attempt", "postcondition_attempts", "last_run", "integration",
		"waiter_evidence", "model_tier", "rework_rounds", "widenings", "claims", "generation",
		"rejection", "paused", "paused_by", "pause_reason", "paused_until", "holder_stopped", "landed",
		"head", "head_unread",
	}, storeStamped)
}

// The edit loop hands `magus describe job -o json` back to apply. The store's members ride
// along and are ignored; fork's decoder still refuses them (see
// TestDecodeDeclarationRefusesTheStoresOwnFields), and a misspelled member is an error here.
func TestDecodeDeclarationsIgnoresWhatTheStoreStamped(t *testing.T) {
	t.Parallel()

	stored := fmt.Sprintf(`{"api_version":%q,"id":"a","paths":{"write":["internal/job"]},"state":"declared",`+
		`"created":1,"updated":2,"deadline":3,"registered":4,"registered_by":{"session":"s"},`+
		`"write_proof":{},"reported_base":"abc","base_verdict":"match","checkout_root":"/w",`+
		`"unknown":["spec.x"],"releases":[],"model_tier":{"name":"routine","rank":0,"skills":"full","source":"default"}}`, job.APIVersion)
	rows, _, err := DecodeDeclarations(strings.NewReader(stored))
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, []string{"internal/job"}, rows[0].Paths.Write)
	assert.Empty(t, rows[0].State, "the status a described row prints is the store's, and apply never writes one")

	typo := strings.Replace(stored, `"paths"`, `"pathz"`, 1)
	_, _, err = DecodeDeclarations(strings.NewReader(typo))
	require.ErrorContains(t, err, "pathz")

	_, _, err = decodeDeclaration(strings.NewReader(stored))
	require.ErrorContains(t, err, "unknown", "fork's decoder stays strict")
}

// `describe job -o json` nests the row under `job` beside what magus derived for it, and
// apply reads that record back as the row alone.
func TestDecodeDeclarationsUnwrapsADescribedRecord(t *testing.T) {
	t.Parallel()

	plain, _, err := DecodeDeclarations(strings.NewReader(fmt.Sprintf(
		`{"api_version":%q,"id":"a","paths":{"write":["internal/job"]}}`, job.APIVersion)))
	require.NoError(t, err)

	described := `{"job":{"id":"a","paths":{"write":["internal/job"]},"state":"declared","created":1},` +
		`"projects":["."],"graph_cold":true,"postconditions":{"id":"a"}}`
	rows, _, err := DecodeDeclarations(strings.NewReader(described))
	require.NoError(t, err)
	assert.Equal(t, plain, rows)

	typo := strings.Replace(described, `"projects"`, `"projectz"`, 1)
	_, _, err = DecodeDeclarations(strings.NewReader(typo))
	require.EqualError(t, err, fmt.Sprintf("record 1: %v", recordInvalid("projectz",
		errors.New("\"projectz\" beside `job` is not a member `describe job -o json` prints")).Error()))
}

// A stored row prints its check twice, as the record and as the rendered line, and a
// declaration naming both is refused; the line is the store's rendering, so it goes.
func TestDecodeDeclarationsDropsTheRenderedLineBesideACheck(t *testing.T) {
	t.Parallel()

	stored := fmt.Sprintf(`{"api_version":%q,"id":"a","paths":{"write":["internal/job/store.go"]},`+
		`"check":{"target":"go-test","project":"."},"validation":"magus run go-test ."}`, job.APIVersion)
	rows, _, err := DecodeDeclarations(strings.NewReader(stored))
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.False(t, rows[0].Check.IsZero())
	assert.Equal(t, "go-test", checkIn(t, rows[0].Check).Target)

	line := fmt.Sprintf(`{"api_version":%q,"id":"a","paths":{"write":["internal/job/store.go"]},"validation":"magus run go-test ."}`, job.APIVersion)
	rows, _, err = DecodeDeclarations(strings.NewReader(line))
	require.NoError(t, err)
	require.NotNil(t, rows[0].Check, "a line alone is the declaration's own check")
	assert.Equal(t, types.LeaseCheck{Target: "go-test", Project: "."}, checkIn(t, rows[0].Check))

	_, _, err = decodeDeclaration(strings.NewReader(stored))
	require.ErrorContains(t, err, "not both", "fork's decoder stays strict")
}

// An empty stdin is the shape of a pipeline that produced nothing, and reading it as an
// empty record would record a row that erases the one it names.
func TestDecodeRefusesAnEmptyInput(t *testing.T) {
	t.Parallel()

	_, _, err := decodeDeclaration(strings.NewReader("  \n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty")
}

// Input that is no record at all is the record's defect; input that cannot be read is not.
func TestReadInputTypesTheRecordsDefect(t *testing.T) {
	t.Parallel()

	for name, in := range map[string]string{"blank": "  \n", "oversized": strings.Repeat("x", maxInputBytes+1)} {
		_, err := readInput(strings.NewReader(in), "job")
		var invalid *invalidInput
		require.ErrorAs(t, err, &invalid, name)
	}

	_, err := readInput(iotest.ErrReader(errors.New("pipe closed")), "job")
	require.ErrorContains(t, err, "jobs: read the job: pipe closed")
	var invalid *invalidInput
	assert.NotErrorAs(t, err, &invalid)

	_, err = DecodeResult(strings.NewReader(""))
	require.EqualError(t, err, "jobs: the result is empty")
}

// A declaration REPLACES: an omitted field is cleared, which is what a person typing the
// row means, and the store's own fields survive it.
func TestDeclarationApplyDeclaresRatherThanMerges(t *testing.T) {
	t.Parallel()

	stored := job.Job{
		ID: "adj/store", Agent: &job.Agent{Instructions: "old", Model: job.Model{Tier: "design"}, Worker: job.Worker{Type: job.WorkerTypeResumed}},
		Paths:      job.Paths{Write: []string{"internal/ledger"}},
		Registered: 42,
	}
	job.Declaration{ID: "adj/store", Agent: job.Instructed("new")}.Apply(&stored)

	// The declaration's own fields are replaced (the omitted Model and WritePaths cleared), and
	// what the store computed is not the declaration's to drop.
	assert.Equal(t, job.Job{ID: "adj/store", Agent: job.Instructed("new"), Registered: 42}, stored)
}

// The embedded schema is generated, so a field on one side and not the other means the
// generator has not been run: this is the drift gate a `magus run generate` away from
// green, not a second copy to hand-edit.
func TestDeclarationSchemaMatchesTheStruct(t *testing.T) {
	t.Parallel()

	var schema struct {
		Properties map[string]codecjson.RawMessage `json:"properties"`
	}
	require.NoError(t, codecjson.Unmarshal([]byte(DeclarationSchema), &schema))

	assert.ElementsMatch(t, jsonFields(job.Declaration{}), keys(schema.Properties))
}

// A postcondition naming only its kind and subject is the common one, so the schema must not
// require the expect the decoder fills in, and it states the default a reader would get.
func TestPostconditionExpectIsOptionalInSchemaAndDecoder(t *testing.T) {
	t.Parallel()

	var schema struct {
		Properties struct {
			Postconditions struct {
				Items struct {
					Required   []string `json:"required"`
					Properties struct {
						Expect struct {
							Description string `json:"description"`
						} `json:"expect"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"postconditions"`
		} `json:"properties"`
	}
	require.NoError(t, codecjson.Unmarshal([]byte(DeclarationSchema), &schema))
	postcondition := schema.Properties.Postconditions.Items
	assert.NotContains(t, postcondition.Required, "expect")
	assert.Contains(t, postcondition.Properties.Expect.Description, "passed for check")
	assert.Contains(t, postcondition.Properties.Expect.Description, "changed for paths and symbol")

	decl, _, err := decodeDeclaration(declaration(`"id":"adj/store"`, `"postconditions":[`+
		`{"id":"unit","kind":"check","check":{"target":"test"}},`+
		`{"id":"done","kind":"paths","paths":["internal/job"]}]`))
	require.NoError(t, err)
	var row job.Job
	decl.Apply(&row)
	require.Len(t, row.Postconditions, 2)
	assert.Equal(t, job.ExpectPassed, row.Postconditions[0].Expect)
	assert.Equal(t, job.ExpectChanged, row.Postconditions[1].Expect)
}

func TestDecodeDeclarationCarriesBreaksAndRefusesABlankEntry(t *testing.T) {
	t.Parallel()

	decl, _, err := decodeDeclaration(declaration(`"id":"adj/store"`, `"breaks":["--old-flag","api.Open"]`))
	require.NoError(t, err)
	var row job.Job
	decl.Apply(&row)
	assert.Equal(t, []string{"--old-flag", "api.Open"}, row.Breaks)

	_, _, err = decodeDeclaration(declaration(`"id":"adj/store"`, `"breaks":["--old-flag",""]`))
	assert.ErrorContains(t, err, "breaks[1] is blank")
}

// The two write doors accept the same CURRENT fields or a row declared on one is not the
// row the other would have recorded.
// DecodePut decodes magus\workspace().putJob, and job.Declaration the CLI's.
// job.Declaration alone still carries the pre-rename
// spellings (owned_paths/forbidden_paths/focus/tier; see types.LegacySpellings):
// that compat is its own and was never mirrored into DecodePut, so it is excluded from
// this comparison rather than asserted as shared vocabulary.
func TestDeclarationAndMergeAcceptTheSameFields(t *testing.T) {
	t.Parallel()

	legacy := map[string]bool{"owned_paths": true, "forbidden_paths": true, "focus": true, "tier": true}
	// Skipped: the envelope, the key, legacy spellings and what only a
	// fork or apply makes.
	skipped := func(field string) bool {
		return field == "api_version" || field == "requires" || field == "id" || field == "checkout" ||
			field == "integrates" || field == "claim" || field == "deferred" || field == "left_unmerged" || legacy[field]
	}
	_, err := DecodePut(map[string]any{"checkout": "/tmp/co"})
	require.ErrorContains(t, err, "which only a fork makes")
	_, err = DecodePut(map[string]any{"integrates": []any{"done-a"}})
	require.ErrorContains(t, err, "which only a fork takes")
	_, err = DecodePut(map[string]any{"claim": []any{}})
	require.ErrorContains(t, err, "which only `magus job apply -f <record>` proves")
	for _, field := range jsonFields(job.Declaration{}) {
		if skipped(field) {
			continue
		}
		var value any = "declared"
		switch field {
		case "depends_on", "breaks":
			value = []any{"internal/job"}
		case "paths":
			value = map[string]any{"write": []any{"internal/job"}, "read": []any{"internal"}, "deny": []any{"internal/job/gen"}}
		case "agent":
			value = map[string]any{"instructions": "x", "worker": map[string]any{"type": "resumed"}}
		case "read_only":
			value = true
		case "max_attempts", "max_claims":
			value = float64(3)
		case "weight":
			value = 0.75
		case "timeout":
			value = "30m"
		case "brief_format":
			value = "buzz"
		case "delivery":
			value = job.DeliveryStacked
		case "check":
			value = "test internal/job"
		case "validation":
			value = "magus run test internal/job"
		case "postconditions":
			value = []any{map[string]any{
				"id":    "unit",
				"check": map[string]any{"target": "test", "project": "internal/job"},
			}}
		case "deviations":
			value = []any{map[string]any{
				"code": string(types.WritePathTooBroad), "subject": "internal/**", "reason": "the root regenerates it",
			}}
		}
		_, err = DecodePut(map[string]any{field: value})
		require.NoError(t, err, "magus\\workspace().putJob rejects %q, which `magus job fork` accepts", field)
	}
	var current []string
	for _, field := range jsonFields(job.Declaration{}) {
		if !skipped(field) {
			current = append(current, field)
		}
	}
	// The fork door reads validation as a legacy spelling (types.LegacySpellings), and a put
	// names it beside check, so both doors take it.
	assert.ElementsMatch(t, append(current, "validation"), mergeFields, "the two doors name one current vocabulary")
	// validation is the rendered spelling of check, which JobPut carries typed.
	assert.ElementsMatch(t, append(jsonFields(job.Put{}), "validation"), mergeFields,
		"a JobPut field is named by the key its map spells it with")
}

func TestDecodeStdinDeclarationRefusesARecordNamingNoVersion(t *testing.T) {
	t.Parallel()

	_, _, err := DecodeStdinDeclaration(strings.NewReader(`{"id":"a","read_only":true}`))
	require.ErrorIs(t, err, types.JobRecordInvalid)
	assert.Contains(t, err.Error(), "carries no api_version")
	assert.Contains(t, err.Error(), `add "api_version": "`+string(job.APIVersion)+`" to the record`, "the refusal names the field to add")

	row, _, err := DecodeStdinDeclaration(declaration(`"id":"a"`, `"read_only":true`))
	require.NoError(t, err)
	assert.Equal(t, "a", row.ID)

	_, _, err = DecodeStdinDeclaration(strings.NewReader(`{"api_version":"","id":"a","read_only":true}`))
	require.ErrorIs(t, err, types.JobRecordInvalid, "a version named 0 is no version")

	_, _, err = DecodeStdinDeclaration(strings.NewReader(`[]`))
	require.Error(t, err, "a record that is not an object is refused")
}

func TestDecodeStdinDeclarationRefusesTheRecordThatWipedARow(t *testing.T) {
	t.Parallel()

	_, _, err := DecodeStdinDeclaration(strings.NewReader(
		`{"id":"hook-fails-closed","claim":[{"path":"cmd/magus/shell.go","because":"refs:withStaleConfig"}]}`))
	require.ErrorIs(t, err, types.JobRecordInvalid)
	assert.Contains(t, err.Error(), "api_version")
}

func TestDecodeStdinDeclarationRefusesAClaimOrASettlementThatNamesItsVersion(t *testing.T) {
	t.Parallel()

	_, _, err := DecodeStdinDeclaration(declaration(`"id":"a"`, `"claim":[{"path":"x.go","because":"refs:f"}]`))
	require.ErrorIs(t, err, types.JobRecordInvalid)
	assert.Contains(t, err.Error(), "a claim, not a declaration")
	assert.Contains(t, err.Error(), "job apply --stdin")

	_, _, err = DecodeStdinDeclaration(declaration(`"id":"a"`, `"left_unmerged":"scrapped"`))
	require.ErrorIs(t, err, types.JobRecordInvalid)
	assert.Contains(t, err.Error(), "a settlement, not a declaration")

	row, _, err := DecodeStdinDeclaration(declaration(`"id":"a"`, `"enter":"x.go"`))
	require.NoError(t, err, "an entry is the one non-declaration fork takes")
	assert.Equal(t, "x.go", row.Enter)
}
