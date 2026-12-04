package types

import (
	"errors"
	"fmt"

	"gopkg.in/yaml.v3"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/job"
)

// The job module keeps a check as opaque JSON. These views are the module's records with
// each check read as the [LeaseCheck] magus writes there, which is what a Buzz script and
// a printed row show. Each embeds the module record and declares again only the members
// that carry a check: the shallower field wins, in JSON and in the generated bindings.

// Job is a job row with its checks read as lease checks.
type Job struct {
	job.Job
	// Check is the one check this lease runs; nil is none.
	Check *LeaseCheck `json:"check,omitzero" yaml:"check,omitempty"`
	// Postconditions are the job's definition of done that the store grades, each check postcondition's
	// check read as a lease check.
	Postconditions []Postcondition `json:"postconditions,omitempty" yaml:"postconditions,omitempty"`
}

// Postcondition is a job postcondition with its check read as a lease check.
type Postcondition struct {
	job.Postcondition
	// Check is the run a PostconditionKindCheck postcondition examines. Zero on every other kind.
	Check LeaseCheck `json:"check,omitzero" yaml:"check,omitempty"`
}

// JobList is a listing of the ledger with each row's checks read as lease checks.
type JobList struct {
	job.List
	Jobs []Job `json:"jobs" yaml:"jobs"`
}

// Declaration is the typed INPUT for one lease: the fields a caller DECLARES,
// and nothing the store computes.
//
// It is the module's [job.Declaration] with its checks read as lease checks, so the
// published schema spells a check out. It has its own JSON methods because the module
// record's would otherwise be promoted and drop Check and Postconditions.
type Declaration struct {
	job.Declaration
	// Check is the one check this lease runs, and acceptance binds a worker's evidence to it.
	Check *LeaseCheck `json:"check,omitzero"`
	// Postconditions are what done means, graded by [Store.Grade]. See [Job.Postconditions].
	Postconditions []Postcondition `json:"postconditions,omitempty"`
}

// ErrNoLeaseCheck is a stored check that declares none: the zero [job.Check].
var ErrNoLeaseCheck = errors.New("declares no check")

// CheckDecodeError is a stored check that does not read as a [LeaseCheck].
type CheckDecodeError struct {
	// Job is the row the check belongs to and Field where it sits: "check" or
	// "postconditions[<id>].check". Either is empty when the check was read on its own.
	Job, Field string
	Err        error
}

func (e *CheckDecodeError) Error() string {
	at := e.Field
	if at == "" {
		at = "check"
	}
	if e.Job != "" {
		at = fmt.Sprintf("%s's %s", e.Job, at)
	}
	return fmt.Sprintf("%s does not read as a lease check: %v", at, e.Err)
}

func (e *CheckDecodeError) Unwrap() error { return e.Err }

// DecodeLeaseCheck reads a stored check strictly, refusing a member LeaseCheck does not
// declare, and one that declares no check with [ErrNoLeaseCheck].
func DecodeLeaseCheck(c job.Check) (LeaseCheck, error) {
	if c.IsZero() {
		return LeaseCheck{}, &CheckDecodeError{Err: ErrNoLeaseCheck}
	}
	var lc LeaseCheck
	if err := c.Decode(&lc); err != nil {
		return LeaseCheck{}, &CheckDecodeError{Err: err}
	}
	return lc, nil
}

// EncodeLeaseCheck is c as the job module stores it.
func EncodeLeaseCheck(c LeaseCheck) (job.Check, error) {
	stored, err := job.NewCheck(c)
	if err != nil {
		return job.Check{}, fmt.Errorf("encode lease check: %w", err)
	}
	return stored, nil
}

// declaresCheck reports whether c names anything. A zero LeaseCheck is a postcondition with no
// check, which the module records as the zero [job.Check].
func declaresCheck(c LeaseCheck) bool {
	return c.Target != "" || c.Script != "" || c.Project != "" || len(c.Args) > 0 || c.NoDefaultCharms || c.Test
}

// decodeAt reads stored as DecodeLeaseCheck does, naming where it sits on a refusal.
func decodeAt(stored job.Check, id, field string) (LeaseCheck, error) {
	c, err := DecodeLeaseCheck(stored)
	if err != nil {
		var decode *CheckDecodeError
		if errors.As(err, &decode) {
			return LeaseCheck{}, &CheckDecodeError{Job: id, Field: field, Err: decode.Err}
		}
		return LeaseCheck{}, err
	}
	return c, nil
}

// NewPostcondition is g with its check read as a lease check.
func NewPostcondition(g job.Postcondition) (Postcondition, error) {
	view := Postcondition{Postcondition: g}
	view.Postcondition.Check = job.Check{}
	if !g.Check.IsZero() {
		c, err := decodeAt(g.Check, "", postconditionField(g.ID))
		if err != nil {
			return Postcondition{}, err
		}
		view.Check = c
	}
	return view, nil
}

// Module is g as the job module records it.
func (g Postcondition) Module() (job.Postcondition, error) {
	out := g.Postcondition
	out.Check = job.Check{}
	if !declaresCheck(g.Check) {
		return out, nil
	}
	stored, err := EncodeLeaseCheck(g.Check)
	if err != nil {
		return job.Postcondition{}, err
	}
	out.Check = stored
	return out, nil
}

// MarshalYAML prints g as its JSON reads. See [Job.MarshalYAML].
func (g Postcondition) MarshalYAML() (any, error) { return yamlOfJSON(g) }

func postconditionField(id string) string {
	if id == job.PrimaryPostconditionID {
		return "check"
	}
	return fmt.Sprintf("postconditions[%s].check", id)
}

func newPostconditions(id string, in []job.Postcondition) ([]Postcondition, error) {
	if in == nil {
		return nil, nil
	}
	out := make([]Postcondition, len(in))
	for i, g := range in {
		view, err := NewPostcondition(g)
		if err != nil {
			var decode *CheckDecodeError
			if errors.As(err, &decode) {
				return nil, &CheckDecodeError{Job: id, Field: decode.Field, Err: decode.Err}
			}
			return nil, err
		}
		out[i] = view
	}
	return out, nil
}

func modulePostconditions(in []Postcondition) ([]job.Postcondition, error) {
	if in == nil {
		return nil, nil
	}
	out := make([]job.Postcondition, len(in))
	for i, g := range in {
		m, err := g.Module()
		if err != nil {
			return nil, err
		}
		out[i] = m
	}
	return out, nil
}

// viewChecks is a record's own check and its postconditions', the record named id, read as lease
// checks.
func viewChecks(id string, check job.Check, postconditions []job.Postcondition) (*LeaseCheck, []Postcondition, error) {
	var own *LeaseCheck
	if !check.IsZero() {
		c, err := decodeAt(check, id, "check")
		if err != nil {
			return nil, nil, err
		}
		own = &c
	}
	read, err := newPostconditions(id, postconditions)
	if err != nil {
		return nil, nil, err
	}
	return own, read, nil
}

// moduleChecks is a view's own check and its postconditions as the job module stores them.
func moduleChecks(check *LeaseCheck, postconditions []Postcondition) (job.Check, []job.Postcondition, error) {
	var own job.Check
	if check != nil {
		encoded, err := EncodeLeaseCheck(*check)
		if err != nil {
			return job.Check{}, nil, err
		}
		own = encoded
	}
	stored, err := modulePostconditions(postconditions)
	if err != nil {
		return job.Check{}, nil, err
	}
	return own, stored, nil
}

// NewJob is row with its checks read as lease checks.
func NewJob(row job.Job) (Job, error) {
	check, postconditions, err := viewChecks(row.ID, row.Check, row.Postconditions)
	if err != nil {
		return Job{}, err
	}
	view := Job{Job: row, Check: check, Postconditions: postconditions}
	view.Job.Check, view.Job.Postconditions = job.Check{}, nil
	return view, nil
}

// Module is j as the job module records it.
func (j Job) Module() (job.Job, error) {
	row := j.Job
	var err error
	if row.Check, row.Postconditions, err = moduleChecks(j.Check, j.Postconditions); err != nil {
		return job.Job{}, err
	}
	return row, nil
}

// MarshalYAML prints j as its JSON reads. A yaml tag cannot inline the module row
// beside the members that hide its own, so the row goes through its JSON.
func (j Job) MarshalYAML() (any, error) { return yamlOfJSON(j) }

// NewJobList is list with every row's checks read as lease checks.
func NewJobList(list job.List) (JobList, error) {
	view := JobList{List: list}
	view.List.Jobs = nil
	if list.Jobs != nil {
		view.Jobs = make([]Job, len(list.Jobs))
	}
	for i, row := range list.Jobs {
		j, err := NewJob(row)
		if err != nil {
			return JobList{}, err
		}
		view.Jobs[i] = j
	}
	return view, nil
}

// MarshalYAML prints l as its JSON reads. See [Job.MarshalYAML].
func (l JobList) MarshalYAML() (any, error) { return yamlOfJSON(l) }

// NewDeclaration is d with its checks read as lease checks.
func NewDeclaration(d job.Declaration) (Declaration, error) {
	view := Declaration{Declaration: d}
	view.Declaration.Check, view.Declaration.Postconditions = job.Check{}, nil
	var err error
	if view.Check, view.Postconditions, err = viewChecks(d.ID, d.Check, d.Postconditions); err != nil {
		return Declaration{}, err
	}
	return view, nil
}

// Module is d as the job module reads it.
func (d Declaration) Module() (job.Declaration, error) {
	out := d.Declaration
	var err error
	if out.Check, out.Postconditions, err = moduleChecks(d.Check, d.Postconditions); err != nil {
		return job.Declaration{}, err
	}
	return out, nil
}

// MarshalJSON writes d as the module's declaration does, its checks in their stored form.
func (d Declaration) MarshalJSON() ([]byte, error) {
	m, err := d.Module()
	if err != nil {
		return nil, err
	}
	return m.MarshalJSON()
}

// UnmarshalJSON reads d as the module's declaration does, then reads its checks strictly.
func (d *Declaration) UnmarshalJSON(data []byte) error {
	var m job.Declaration
	if err := m.UnmarshalJSON(data); err != nil {
		return err
	}
	view, err := NewDeclaration(m)
	if err != nil {
		return err
	}
	*d = view
	return nil
}

// yamlOfJSON is v's JSON as a YAML node, so its keys and their order are the JSON's.
func yamlOfJSON(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var node yaml.Node
	if err := yaml.Unmarshal(b, &node); err != nil {
		return nil, fmt.Errorf("read JSON as YAML: %w", err)
	}
	if len(node.Content) == 1 {
		return node.Content[0], nil
	}
	return &node, nil
}
