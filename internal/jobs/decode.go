package jobs

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/egladman/magus/internal/hint"
	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
)

// DeclarationSchema is the JSON Schema for [job.Declaration], embedded so a person or a
// harness can see the shape `magus job fork --stdin` accepts without reading Go. Generated
// from the struct itself, so a field cannot reach the wire undescribed.
//
//go:embed gen/job.schema.json
var DeclarationSchema string

// maxInputBytes bounds one decoded record. A row and a report are both a few hundred
// bytes of paths and sentences; the cap is what keeps a caller that piped the wrong file
// into stdin from being read into memory before it is rejected.
const maxInputBytes = 1 << 20

// DecodeResult reads a holder's result, and decodeDeclaration one declared job, from r.
//
// STRICT AND VERSIONED, in that order of reporting: a sender a release ahead is told which
// versions this magus knows instead of learning that one of its fields is unknown, and
// then an unknown member is an error, because a field the verifier never reads looks to its
// author exactly like one that was taken into account. Any version up to this magus's own
// is accepted: an older sender's record is a subset of the current shape.
//
// Every failure here is one class to a caller: the input could not be understood, as
// opposed to understood and rejected. `magus job wait` exits 2 for this and 1 for a
// rejection.
func DecodeResult(r io.Reader) (job.Result, error) {
	raw, err := readInput(r, "result")
	if err != nil {
		return job.Result{}, err
	}
	if err := checkVersion(raw, "result", types.JobResultSchema); err != nil {
		return job.Result{}, err
	}
	var rep job.Result
	if err := codecjson.UnmarshalStrict(raw, &rep); err != nil {
		return job.Result{}, fmt.Errorf("jobs: the input is not a %s result: %w", job.ResultAPIVersion, err)
	}
	return rep, nil
}

// decodeDeclaration reads one declared job in [DecodeResult]'s two passes.
// A record that is not a job fails as JobRecordInvalid problems. A newer
// api_version, or a missing feature, fails naming the update.
func decodeDeclaration(r io.Reader) (job.Declaration, []DefaultedAccept, error) {
	raw, err := readInput(r, "job")
	switch {
	case err != nil:
		return job.Declaration{}, nil, asRecordInvalid(err)
	case !codecjson.Valid(raw):
		return job.Declaration{}, nil, recordInvalid("", errors.New("the job is not JSON")).Error()
	}
	if err := checkVersion(raw, "job", types.DeclarationSchema); err != nil {
		if missing := (*missingVersion)(nil); errors.As(err, &missing) {
			ps := recordInvalid("api_version", err)
			ps[0].Hint = fmt.Sprintf("add \"api_version\": %q to the record", job.APIVersion)
			return job.Declaration{}, nil, ps.Error()
		}
		return job.Declaration{}, nil, err
	}
	raw, legacy, err := splitLegacy(raw)
	if err != nil {
		return job.Declaration{}, nil, err
	}
	var row job.Declaration
	if err := codecjson.UnmarshalStrict(raw, &row); err != nil {
		return job.Declaration{}, nil, memberProblems(raw, err).Error()
	}
	var defaulted []string
	row.Postconditions, defaulted = resolveAccept(row.Postconditions)
	err = errors.Join(types.FoldLegacyNames(&row, legacy), foldValidation(&row, legacy.Validation), ValidateDeclaration(row))
	return row, defaultedAccepts(row.ID, defaulted), err
}

// splitLegacy is raw without the members [types.LegacySpellings] reads, and those members.
// A record naming none comes back as it was, so an error's byte offset still points into
// what the caller sent.
func splitLegacy(raw []byte) ([]byte, types.LegacySpellings, error) {
	var legacy types.LegacySpellings
	members, isObject := objectMembers(raw)
	if !isObject {
		return raw, legacy, nil
	}
	old := map[string]codecjson.RawMessage{}
	for _, name := range jsonMembers(reflect.TypeFor[types.LegacySpellings]()) {
		if v, ok := members[name]; ok {
			old[name] = v
			delete(members, name)
		}
	}
	if len(old) == 0 {
		return raw, legacy, nil
	}
	spelled, err := codecjson.Marshal(old)
	if err != nil {
		return nil, legacy, err
	}
	if err := codecjson.UnmarshalStrict(spelled, &legacy); err != nil {
		return nil, legacy, recordInvalid("", fmt.Errorf("a renamed member is not the shape it was: %w", err)).Error()
	}
	rest, err := codecjson.Marshal(members)
	return rest, legacy, err
}

// foldValidation parses line, a rendered check, into row's Check. A record carrying both
// spellings is refused, as is a line that is not one run.
func foldValidation(row *job.Declaration, line string) error {
	line = strings.TrimSpace(line)
	invalid := func(message, fix string) error {
		return types.JobProblems{{Code: types.JobRecordInvalid, Field: "validation", Message: message, Hint: fix}}.Error()
	}
	switch {
	case line == "":
		return nil
	case !row.Check.IsZero():
		return invalid("a job carries `check` or a rendered `validation` line, not both", "send `check` alone")
	}
	c, err := ParseCheckCommand(line)
	if err != nil {
		return invalid(err.Error(), "send `check` with the target and project instead")
	}
	raw, err := types.EncodeLeaseCheck(c)
	if err != nil {
		return err
	}
	row.Check = raw
	return nil
}

// DecodeStdinDeclaration is [decodeDeclaration] for `magus job fork --stdin`.
// A record naming no api_version is refused, never read as this magus's: the version is
// what tells a declaration from a record of another shape, and a guess at it re-declared a
// live job as an empty row. A claim or a settlement is refused too, since fork would
// declare it, and `magus job apply` is the door that takes them. It also names each check
// postcondition whose accept defaulted, for the caller to say so.
func DecodeStdinDeclaration(r io.Reader) (job.Declaration, []DefaultedAccept, error) {
	row, defaulted, err := decodeDeclaration(r)
	if err != nil {
		return job.Declaration{}, nil, err
	}
	switch {
	case len(row.Claim) > 0:
		return job.Declaration{}, nil, notDeclaration(row.ID, "claim", "a claim")
	case row.Settles():
		return job.Declaration{}, nil, notDeclaration(row.ID, "deferred", "a settlement")
	}
	return row, defaulted, nil
}

// notDeclaration is the refusal of a record that is not a declaration but reached the
// door that declares: it names what the record is and the door that takes it.
func notDeclaration(id, field, what string) error {
	return types.JobProblems{{
		Code:    types.JobRecordInvalid,
		Field:   field,
		Message: fmt.Sprintf("the record for %s is %s, not a declaration, and fork would declare %s over the live job", id, what, id),
		Hint:    fmt.Sprintf("send it to `%s`, or drop %s to declare", hint.JobApply.With("--stdin"), field),
	}}.Error()
}

// recordInvalid is err, the reason a record could not be read as a job, as its one problem.
func recordInvalid(field string, err error) types.JobProblems {
	return types.JobProblems{{
		Code:    types.JobRecordInvalid,
		Field:   field,
		Message: strings.TrimPrefix(strings.TrimPrefix(err.Error(), "jobs: "), "job: "),
		Hint:    fmt.Sprintf("send one JSON job; `%s` prints its fields", hint.JobFork.With("--schema")),
	}}
}

// memberProblems is the strict decode's failure err on raw as problems: one per member
// [job.Declaration] does not declare, or err itself when every member is known and a
// value is what failed.
func memberProblems(raw []byte, err error) types.JobProblems {
	members, _ := objectMembers(raw)
	known := jsonMembers(reflect.TypeFor[job.Declaration]())
	var ps types.JobProblems
	for _, name := range slices.Sorted(maps.Keys(members)) {
		if slices.Contains(known, name) {
			continue
		}
		ps = append(ps, types.JobProblem{
			Code:    types.JobRecordInvalid,
			Field:   name,
			Message: fmt.Sprintf("%q is an unknown member of a %s job", name, job.APIVersion),
			Hint:    fmt.Sprintf("drop it, or spell the field `%s` prints", hint.JobFork.With("--schema")),
		})
	}
	if len(ps) > 0 {
		return ps
	}
	return recordInvalid("", fmt.Errorf("the input is not a %s job: %w", job.APIVersion, err))
}

// storeStamped are the members of a stored row that the store computes and a declaration
// cannot carry. `magus describe job -o json` prints them beside the declared ones, and the
// edit loop (describe, edit, apply) hands that record back, so [DecodeDeclarations] drops
// them rather than refusing the loop at its second step. [decodeDeclaration] still refuses
// them, as `magus job fork` should: a caller declaring a creation time is wrong, while one
// re-applying a record it read back is not. Any other unknown member is an error in both.
var storeStamped = jobOnlyMembers()

// jobOnlyMembers are the JSON members [job.Job] serializes that neither [job.Declaration]
// nor its legacy spellings do: a field added to Job alone is the store's by construction.
func jobOnlyMembers() []string {
	declared := append(jsonMembers(reflect.TypeFor[job.Declaration]()), jsonMembers(reflect.TypeFor[types.LegacySpellings]())...)
	return slices.DeleteFunc(jsonMembers(reflect.TypeFor[job.Job]()), func(name string) bool {
		return slices.Contains(declared, name)
	})
}

// jsonMembers are the names t serializes its fields under, promoted ones included.
func jsonMembers(t reflect.Type) []string {
	var out []string
	for _, f := range reflect.VisibleFields(t) {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.Anonymous || !f.IsExported() || name == "" || name == "-" {
			continue
		}
		out = append(out, name)
	}
	return out
}

// dropStoreStamped is raw without the members in storeStamped; without `state`, the
// status a described row prints and apply never writes; and without `validation` beside a
// `check`: a stored row renders its check into that line, and a declaration carrying both
// is refused. A record that is not an object comes back as it was, for
// [decodeDeclaration] to refuse in its own words.
func dropStoreStamped(raw []byte) ([]byte, error) {
	members, isObject := objectMembers(raw)
	if !isObject {
		return raw, nil
	}
	dropped := false
	for _, name := range append(slices.Clone(storeStamped), "state") {
		if _, ok := members[name]; ok {
			delete(members, name)
			dropped = true
		}
	}
	if _, ok := members["check"]; ok {
		if _, ok := members["validation"]; ok {
			delete(members, "validation")
			dropped = true
		}
	}
	if !dropped {
		return raw, nil
	}
	return codecjson.Marshal(members)
}

// unwrapDescribed is the row inside a `describe job -o json` record: an object with an
// object `job` and no `id`. The derived members beside `job` are dropped and any other is
// refused, since a typo there would vanish unread. A row naming no
// api_version takes this magus's, as [DecodeStdinDeclaration] does.
// Any other record comes back as it was.
func unwrapDescribed(raw []byte) ([]byte, error) {
	members, isObject := objectMembers(raw)
	if !isObject {
		return raw, nil
	}
	if _, hasID := members["id"]; hasID {
		return raw, nil
	}
	row, isObject := objectMembers(members["job"])
	if !isObject || row == nil {
		return raw, nil
	}
	derived := append(jsonMembers(reflect.TypeFor[Terms]()), "postconditions")
	var unknown []string
	for _, name := range slices.Sorted(maps.Keys(members)) {
		if !slices.Contains(derived, name) {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		return nil, recordInvalid(unknown[0], fmt.Errorf("%s beside `job` is not a member `describe job -o json` prints",
			quoteAll(unknown))).Error()
	}
	if _, named := row["api_version"]; !named {
		row["api_version"] = codecjson.RawMessage(strconv.Quote(string(job.APIVersion)))
	}
	return codecjson.Marshal(row)
}

// objectMembers is raw's top-level members, false for a record that is not a JSON object.
func objectMembers(raw []byte) (map[string]codecjson.RawMessage, bool) {
	var members map[string]codecjson.RawMessage
	if err := codecjson.Unmarshal(raw, &members); err != nil {
		return nil, false
	}
	return members, true
}

// DecodeDeclarations reads the records `magus job apply -f` takes: one JSON object, a JSON
// array of them, or one object per line. Each is held to [decodeDeclaration]'s rules, and a
// failure names the record by its position, so nothing is applied from a stream with one
// bad record in it. It also names each check postcondition whose accept defaulted.
func DecodeDeclarations(r io.Reader) ([]job.Declaration, []DefaultedAccept, error) {
	raw, err := readInput(r, "records")
	if err != nil {
		return nil, nil, asRecordInvalid(err)
	}
	var parts []codecjson.RawMessage
	trimmed := strings.TrimSpace(string(raw))
	switch {
	case strings.HasPrefix(trimmed, "["):
		if err := codecjson.Unmarshal([]byte(trimmed), &parts); err != nil {
			return nil, nil, fmt.Errorf("jobs: the records are not a JSON array of jobs: %w", err)
		}
	case codecjson.Valid([]byte(trimmed)):
		parts = []codecjson.RawMessage{codecjson.RawMessage(trimmed)}
	default:
		for line := range strings.SplitSeq(trimmed, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				parts = append(parts, codecjson.RawMessage(line))
			}
		}
	}
	if len(parts) == 0 {
		return nil, nil, recordInvalid("", errors.New("the records hold no job")).Error()
	}
	rows := make([]job.Declaration, 0, len(parts))
	var defaulted []DefaultedAccept
	seen := map[string]int{}
	for i, part := range parts {
		unwrapped, err := unwrapDescribed(part)
		if err != nil {
			return nil, nil, fmt.Errorf("record %d: %w", i+1, err)
		}
		declared, err := dropStoreStamped(unwrapped)
		if err != nil {
			return nil, nil, fmt.Errorf("record %d: %w", i+1, err)
		}
		row, accepts, err := decodeDeclaration(strings.NewReader(string(declared)))
		if err != nil {
			return nil, nil, fmt.Errorf("record %d: %w", i+1, err)
		}
		if first, dup := seen[row.ID]; dup {
			return nil, nil, fmt.Errorf("record %d: job: %s is record %d too, and one stream applies each job once", i+1, row.ID, first)
		}
		seen[row.ID] = i + 1
		rows = append(rows, row)
		defaulted = append(defaulted, accepts...)
	}
	return rows, defaulted, nil
}

// readInput reads what r holds. It fails as an *invalidInput when the input is no record at
// all (blank, or larger than any), and as a plain error when r could not be read.
func readInput(r io.Reader, what string) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxInputBytes+1))
	if err != nil {
		return nil, fmt.Errorf("jobs: read the %s: %w", what, err)
	}
	if len(raw) > maxInputBytes {
		return nil, &invalidInput{what: what, reason: fmt.Sprintf("is larger than %d bytes, which no %s is", maxInputBytes, what)}
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, &invalidInput{what: what, reason: "is empty"}
	}
	return raw, nil
}

// invalidInput is readInput's failure for input that is no record at all, a defect of the
// record rather than of reading it.
type invalidInput struct {
	what, reason string
}

func (e *invalidInput) Error() string {
	return fmt.Sprintf("jobs: the %s %s", e.what, e.reason)
}

// asRecordInvalid is err as a JobRecordInvalid problem when it is an *invalidInput, and err
// itself otherwise.
func asRecordInvalid(err error) error {
	if invalid := (*invalidInput)(nil); errors.As(err, &invalid) {
		return recordInvalid("", invalid).Error()
	}
	return err
}

// missingVersion is checkVersion's failure for a record naming no
// api_version: the record's own defect, not this magus's age.
type missingVersion struct {
	what      string
	supported types.APIVersion
}

func (e *missingVersion) Error() string {
	return fmt.Sprintf("jobs: the %s carries no api_version, and this magus reads only %s", e.what, e.supported)
}

// checkVersion reads the envelope that decides whether the rest can be read at all.
// Non-strict on purpose: this pass must survive the very fields a newer sender added,
// or a version skew would be reported as an unknown member, which is the misdirect the
// version exists to prevent.
func checkVersion(raw []byte, what string, ledger types.FormatLedger) error {
	var envelope types.Schema
	if err := codecjson.Unmarshal(raw, &envelope); err != nil {
		return fmt.Errorf("jobs: the %s is not JSON: %w", what, err)
	}
	supported := ledger.Version
	if envelope.Version == "" {
		return &missingVersion{what: what, supported: supported}
	}
	if err := types.RefuseVersion(supported, envelope.Version, "job: the "+what, "send api_version "+string(supported)); err != nil {
		return err
	}
	if lacks := envelope.Unmet(ledger.Features()); lacks != nil {
		return fmt.Errorf("jobs: the %s requires %s, which this magus (%s) lacks, update magus",
			what, quoteAll(lacks), supported)
	}
	return nil
}
