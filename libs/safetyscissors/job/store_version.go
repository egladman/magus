package job

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/egladman/magus/libs/apiversion"
	"github.com/egladman/magus/libs/codec/json"
	codeclines "github.com/egladman/magus/libs/codec/json/lines"
)

// Migrate converts the store file at path from the store version found (its header's
// api_version, "" for a file without a header) to the version given to
// [WithMigrations], and refuses a file at a newer one. lines are the file as read. It
// runs under the store's lock, and the store reads the file again after.
type Migrate func(ctx context.Context, path string, found apiversion.APIVersion, lines []codeclines.Entry) error

// A headerless ledger predates migrations.
func (s *Store) current(ledger jobLedger) bool {
	if ledger.log.header == nil {
		return s.migrate == nil
	}
	return ledger.rows.APIVersion == s.version
}

// refuseVersion refuses a file whose header f is at another store version than s
// writes, for a store with no [WithMigrations]: a newer one is a [*NewerWriterError], any
// other a header this build does not read.
func (s *Store) refuseVersion(f Rows) error {
	if f.APIVersion.Group() == s.version.Group() && f.APIVersion.Compare(s.version) > 0 {
		return s.wrap(&NewerWriterError{Path: s.path, Found: f.APIVersion, Known: s.version})
	}
	return s.refuseRecord(s.listType(), f.TypeMeta, 1)
}

// listType is the type of the header s writes.
func (s *Store) listType() apiversion.TypeMeta {
	return apiversion.TypeMeta{APIVersion: s.version, Kind: jobListType().Kind}
}

// NewerWriterError is a store file a newer writer stamped: a store version past this
// build's, or a feature the header requires that this build lacks. Nothing in the file
// was read.
type NewerWriterError struct {
	Path string
	// Found and Known are the file's store version and this build's, both empty for a
	// feature refusal.
	Found, Known apiversion.APIVersion
	// Lacks are the features the file requires that this build does not implement.
	Lacks []string
}

func (e *NewerWriterError) Error() string {
	if len(e.Lacks) > 0 {
		return fmt.Sprintf("%s requires %s, which this build (%s) lacks", e.Path, quoteAll(e.Lacks), APIVersion)
	}
	return fmt.Sprintf("job store %s is at %s, past this build's %s", e.Path, e.Found, e.Known)
}

// RetiredNameError is a store line spelling a member or required feature by a name this
// build retired. Read as it stands, the member would be kept as unknown and reach no
// reader, so the line is refused until the caller's migration respells it.
type RetiredNameError struct {
	// Record names the row, "" for the header.
	Record string
	// Retired is the name the line spells, and Now the name this build reads.
	Retired, Now string
}

func (e *RetiredNameError) Error() string {
	at := "the header"
	if e.Record != "" {
		at = "job " + e.Record
	}
	return fmt.Sprintf("%s spells %s, a name this build retired for %s: migrate the store, respelling %s as %s, before reading it",
		at, e.Retired, e.Now, e.Retired, e.Now)
}

// retiredNames pairs each spec member and required feature a store spelled before the
// postcondition rename with its name after.
func retiredNames() map[string]string {
	return map[string]string{"spec.goals": "spec.postconditions", "signature-goals": "signature-postconditions"}
}

// refuseRetired is a [*RetiredNameError] for the first spec member in specUnknown or
// feature in requires that [retiredNames] lists, nil when none. record is the row's id,
// "" for the header.
func refuseRetired(record string, specUnknown map[string]json.RawMessage, requires []apiversion.Feature) error {
	renamed := retiredNames()
	for member := range specUnknown {
		if now, ok := renamed["spec."+member]; ok {
			return &RetiredNameError{Record: record, Retired: "spec." + member, Now: now}
		}
	}
	for _, f := range requires {
		if now, ok := renamed[string(f)]; ok {
			return &RetiredNameError{Record: record, Retired: string(f), Now: now}
		}
	}
	return nil
}

// NewerRecordsError is a record a newer writer stored that this build may read but not
// write: a row requiring features it lacks, or an attempt of another version or kind.
type NewerRecordsError struct {
	// Record names the row or attempt, and Path the file when known.
	Record, Path string
	// Lacks are the features a row requires that this build does not implement.
	Lacks []string
	// Want and Got are an attempt line's type, set when the refusal is of one.
	Want, Got apiversion.TypeMeta
}

func (e *NewerRecordsError) Error() string {
	if len(e.Lacks) > 0 {
		return fmt.Sprintf("%s requires %s, which this build (%s) lacks", e.Record, quoteAll(e.Lacks), APIVersion)
	}
	return fmt.Sprintf("%s: %s is %s %s, and this build reads %s %s", e.Path, e.Record, e.Got.APIVersion, e.Got.Kind, e.Want.APIVersion, e.Want.Kind)
}

// RecordVersionError is a line stamped with an api_version this build does not read. A
// known version of another kind is a [*codeclines.EntryError].
type RecordVersionError struct {
	Path string
	Line int
	Want apiversion.APIVersion
	Got  apiversion.APIVersion
}

func (e *RecordVersionError) Error() string {
	return fmt.Sprintf("job: %s:%d is %s, and this build reads %s", e.Path, e.Line, e.Got, e.Want)
}

// LegacyDocumentError is the directory still holding the plan an older writer kept as
// one JSON document, jobs.json. Reading past it would show an empty plan, which reads as
// nothing leased.
type LegacyDocumentError struct {
	// Path is the store file, and Document the jobs.json beside it.
	Path, Document string
	Err            error
}

func (e *LegacyDocumentError) Error() string {
	return fmt.Sprintf("cannot open job plan %s: %v: once no older writer writes it, set it aside with `mv %s %s.old`",
		e.Path, e.Err, shellQuote(e.Document), shellQuote(e.Document))
}

func (e *LegacyDocumentError) Unwrap() error { return e.Err }

// refuseRecord refuses the record at line, got where this build reads only want.
func (s *Store) refuseRecord(want, got apiversion.TypeMeta, line int) error {
	if got.APIVersion != want.APIVersion {
		return s.wrap(&RecordVersionError{Path: s.path, Line: line, Want: want.APIVersion, Got: got.APIVersion})
	}
	return s.wrap(&codeclines.EntryError{Path: s.path, Line: line, Err: &apiversion.RefusedError{Want: want, Got: got}})
}

// quoteAll is names each quoted, joined by commas.
func quoteAll(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = strconv.Quote(n)
	}
	return strings.Join(quoted, ", ")
}

// shellQuote is p as one POSIX shell word.
func shellQuote(p string) string {
	if p != "" && strings.Trim(p, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-+@:,") == "" {
		return p
	}
	return fmt.Sprintf("'%s'", strings.ReplaceAll(p, "'", `'\''`))
}

// AcceptWitnessedMigration names the migration [AcceptWitnessed] makes, for the caller's
// [WithMigrations] list, after every migration it already applies.
const AcceptWitnessedMigration = "check goals accept witnessed runs"

// AcceptWitnessed rewrites one stored line of jobs.jsonl, as its JSON members, so every
// check postcondition it holds accepts [BasisWitnessed]: postconditions stored before
// [Postcondition.Accept] existed were graded only from runs the store's own caller
// started. One that names an accept list keeps it, and the header and other lines come
// back unchanged, so applying it twice is the same. The line is read as the store spelled
// it then, with its postconditions under spec.goals.
//
// It is a one-time rewrite under the caller's migration, never a default a reader
// applies: a postcondition read without accept is a fault.
func AcceptWitnessed(line map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	raw, ok := line["spec"]
	if !ok {
		return line, nil
	}
	var spec map[string]json.RawMessage
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, fmt.Errorf("reading spec: %w", err)
	}
	goalsRaw, ok := spec["goals"]
	if !ok {
		return line, nil
	}
	var goals []map[string]json.RawMessage
	if err := json.Unmarshal(goalsRaw, &goals); err != nil {
		return nil, fmt.Errorf("reading spec.goals: %w", err)
	}
	// The CamelCase values the store wrote at this migration, before it stored Go values.
	witnessed, err := json.Marshal([]string{"Witnessed"})
	if err != nil {
		return nil, err
	}
	const check = "Check"
	changed := false
	for i, g := range goals {
		var kind string
		if k, ok := g["kind"]; ok {
			if err := json.Unmarshal(k, &kind); err != nil {
				return nil, fmt.Errorf("reading spec.goals[%d].kind: %w", i, err)
			}
		}
		// An empty kind is a check, as [Postcondition.Resolve] reads it.
		if _, named := g["accept"]; named || (kind != check && kind != "") {
			continue
		}
		g["accept"] = witnessed
		changed = true
	}
	if !changed {
		return line, nil
	}
	if spec["goals"], err = json.Marshal(goals); err == nil {
		line["spec"], err = json.Marshal(spec)
	}
	if err != nil {
		return nil, fmt.Errorf("writing spec.goals: %w", err)
	}
	return line, nil
}
