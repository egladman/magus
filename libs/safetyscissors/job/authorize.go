package job

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

// Actor is the party a job-store write is made by: the lease it is bound to. Unbound
// says nothing about who is writing: an orchestrator and an agent nobody bound are both
// unbound, and may write anything. A bound actor is a worker acting under one row. An
// [Actor.Unstamped] caller counts as bound, to no row. Who the writer is beyond its
// lease is stamped through [WithOrigin].
type Actor struct {
	// Lease is the row this session acts under, empty when it acts under none.
	Lease string
	// Unstamped is a caller the transport could not name: a shared server serves callers
	// other than itself. It is held to a worker's boundary with no row of its own: it may
	// read, and every graded write is refused.
	Unstamped bool
}

// Bound reports whether this actor is held to a worker's boundary.
func (a Actor) Bound() bool { return a.Lease != "" || a.Unstamped }

// Verifies reports whether this actor may verify row id: an unbound actor any row, a
// bound one only a row below its own lease. Its own row, a sibling's and an ancestor's
// stay refused, since each would be work grading itself or its peers.
func (a Actor) Verifies(rows []Job, id string) bool {
	if !a.Bound() {
		return true
	}
	return slices.ContainsFunc(Ancestors(rows, id), func(r Job) bool { return r.ID == a.Lease })
}

// WriteKind is what kind of write reaches [Store.Mutate]: whether the acting party's
// boundary applies, and which store-owned fields it may set. Each call site spells it,
// since a silent default is how an ungraded write gets added.
type WriteKind int

const (
	// AsDeclaration is a caller's row: graded, every store-owned field carried forward.
	AsDeclaration WriteKind = iota
	// AsExec is a worker reporting the base it landed on: graded, and the one write that
	// sets the registration fields.
	AsExec
	// AsVerdict is a waiter recording the pass it graded: the one write through which a
	// bound holder moves a row to pass.
	AsVerdict
	// AsObservation is a guard recording a write by somebody else: ungraded, since the row
	// is not the writer's, and the one write that sets Unattributed.
	AsObservation
	// AsNarrowing trades a whole-file hold for claims. Ungraded, since the claims sit inside
	// what the entry covered; it stamps its own release.
	AsNarrowing
	// AsClaim adds proved write paths, graded by [StageAuthorize]: the one write that
	// appends to Claims. With no hook every claim is refused.
	AsClaim
	// AsAdvance is the one write after a fork that sets Authority, decided by the store's
	// [Authorizer] as [ActAdvance]; with none it is refused.
	AsAdvance
)

// Graded reports whether the acting party's boundary applies to this write.
func (g WriteKind) Graded() bool { return g != AsObservation && g != AsNarrowing }

// RefusedError is a write the store would not apply: the verdict that refused it and
// the actor it applied to. The type lets a door tell a refusal from a failure such as a
// file that would not open.
type RefusedError struct {
	// Lease is the row the write targeted, and Actor the party that attempted it; they
	// differ when a worker writes a child.
	Lease string
	Actor Actor
	// Verdict is the refusal. Its Reason names what was refused and why; its Hint is what
	// the actor does instead.
	Verdict verdict.Verdict
}

// NewRefusedError is actor's refused write to lease: a [verdict.Deny] giving reason.
func NewRefusedError(lease string, actor Actor, reason, hint string) *RefusedError {
	return &RefusedError{Lease: lease, Actor: actor, Verdict: verdict.Verdict{Decision: verdict.Deny, Reason: reason, Hint: hint}}
}

func (e *RefusedError) Error() string {
	reason := e.Verdict.Reason
	msg := fmt.Sprintf("job: lease %s is bound to this session and row %s is what this targeted: %s",
		e.Actor.Lease, e.Lease, reason)
	switch {
	case e.Actor.Unstamped && e.Lease == "":
		msg = "job: this call arrived with no lease stamped on it: " + reason
	case e.Actor.Unstamped:
		msg = fmt.Sprintf("job: this call arrived with no lease stamped on it and row %s is what it targeted: %s",
			e.Lease, reason)
	}
	if e.Verdict.Hint == "" {
		return msg
	}
	return fmt.Sprintf("%s, %s", msg, e.Verdict.Hint)
}

// unstampedRemedy is what a refused [Actor.Unstamped] caller is told to do; a transport
// says how to send a lease through [WithErrorWrap].
const unstampedRemedy = "send the lease you act under with the call, or make the write from your own checkout, where the store reads it for you"

// refuse builds the refusal for actor's attempt to WRITE lease id under rule.
func refuse(actor Actor, id, rule string) error {
	hint := "ask your orchestrator to make this write"
	if actor.Unstamped {
		hint = unstampedRemedy
	}
	return NewRefusedError(id, actor, rule, hint)
}

// AuthorizeRow grades actor turning prev into next on row id; every write door reaches
// it. An unbound actor passes everything. A bound one may register its base, shrink its
// write paths and end its own row, create a child inside its boundary, or pass a row
// below it. Claims and advances are graded elsewhere.
func AuthorizeRow(actor Actor, id string, kind WriteKind, prev, next Job, exists bool, rows []Job, spec CheckSpec) error {
	switch kind {
	case AsClaim:
		return refuse(actor, id, "no claim rule grades a claim on this store, so none is accepted")
	case AsAdvance:
		return refuse(actor, id, "an advance is the store's Authorizer's to grade, and AuthorizeRow grades none")
	case AsDeclaration, AsExec, AsNarrowing, AsObservation, AsVerdict:
	}
	if !actor.Bound() {
		return nil
	}
	if actor.Unstamped {
		return refuse(actor, id, "a caller the transport cannot name may be any row's holder or none, so it writes no row")
	}
	if kind == AsVerdict {
		return authorizeVerdict(actor, id, prev, next, rows, spec)
	}
	if id != actor.Lease {
		return authorizeChild(actor, id, next, exists, rows)
	}
	if !exists {
		return refuse(actor, id, "nothing declares that row, and a worker does not declare its own lease")
	}
	changed, err := ChangedFields(prev, next, spec)
	if err != nil {
		return err
	}
	for _, field := range changed {
		switch field {
		case "paths.write":
			if !Subset(next.Paths.Write, prev.Paths.Write) {
				return refuse(actor, id, "a worker may only SHRINK paths.write, which is how it releases a path, and this write widens them")
			}
		case "state":
			if kind == AsExec && next.State == StateRunning && (prev.State == StateDeclared || prev.EndedWithSession()) {
				continue
			}
			// StatePass stays refused: that judgment belongs to whoever waits on the row.
			if next.State != StateFail && next.State != StateNoReturn && next.State != StateExited {
				return refuse(actor, id, fmt.Sprintf("a worker may only end its own row in %s, %s, or %s, never %s",
					StateFail, StateNoReturn, StateExited, next.State))
			}
		case "reported_base":
		default:
			return refuse(actor, id, fmt.Sprintf("a worker may not change %s on its own row", field))
		}
	}
	return nil
}

// authorizeVerdict grades a bound holder's verdict: on a row below its own lease, the
// move to pass and no other change.
func authorizeVerdict(actor Actor, id string, prev, next Job, rows []Job, spec CheckSpec) error {
	if !actor.Verifies(rows, id) {
		return refuse(actor, id, "a holder grades only the rows below its own lease, never its own, a sibling's or an ancestor's")
	}
	changed, err := ChangedFields(prev, next, spec)
	if err != nil {
		return err
	}
	for _, field := range changed {
		if field != "state" || next.State != StatePass {
			return refuse(actor, id, fmt.Sprintf("a verdict moves a row to %s and changes nothing else, and this one changes %s",
				StatePass, field))
		}
	}
	return nil
}

// authorizeChild grades a bound worker's write to a row that is not its own: a new
// child of its own lease, inside its own boundary, and nothing else. Every boundary is
// subsetted: a child's read paths are the read boundary and its deny paths are
// subtracted from the write one, so spawning cannot widen either. Which check a child
// runs is free; a caller whose checks carry a capability adds that rule through
// [StageAuthorize].
func authorizeChild(actor Actor, id string, next Job, exists bool, rows []Job) error {
	if exists {
		return refuse(actor, id, "a worker writes no row but its own and the children it hands out")
	}
	if next.Parent != actor.Lease {
		return refuse(actor, id, fmt.Sprintf("a row a worker creates must name %s as its parent, and this one names %q", actor.Lease, next.Parent))
	}
	own := slices.IndexFunc(rows, func(r Job) bool { return r.ID == actor.Lease })
	if own < 0 {
		return refuse(actor, id, "its own row is not in the job store, so there is no boundary to hand a child")
	}
	parent := rows[own]
	switch {
	case !Subset(next.Paths.Write, parent.Paths.Write):
		return refuse(actor, id, "a child may only be handed paths its parent owns, and this one claims more")
	case !Subset(next.Paths.Remove, parent.HardPaths()):
		return refuse(actor, id, "a child may only remove paths its parent owns, and this one removes more")
	case !Subset(ReadBoundary(next), ReadBoundary(parent)):
		return refuse(actor, id, "a child may only read what its parent reads, and this one's read paths reach further")
	case !listedIn(next.Breaks, parent.Breaks):
		return refuse(actor, id, "a child may only break what its parent may break, and this one's breaks reach further")
	case !Subset(parent.Paths.Deny, next.Paths.Deny):
		return refuse(actor, id, "a child carries every deny_path its parent carries, and this one drops some")
	case next.State != "" && next.State != StateDeclared:
		return refuse(actor, id, fmt.Sprintf("a child is handed out %s or with no state at all, never %s: grading a row is the orchestrator's",
			StateDeclared, next.State))
	}
	return nil
}

// ReadBoundary is the declarations a row may read: its write, read and remove paths.
func ReadBoundary(row Job) []string {
	if len(row.Paths.Read) == 0 && len(row.Paths.Remove) == 0 {
		return row.Paths.Write
	}
	return slices.Concat(row.Paths.Read, row.Paths.Write, row.Paths.Remove)
}

// authorizeClear grades wiping the book. A worker never does: clear drops rows it did
// not write, including the one grading it.
func authorizeClear(actor Actor) error {
	if !actor.Bound() {
		return nil
	}
	return refuse(actor, actor.Lease, "clearing the job store drops every other lease's row, so it belongs to whoever declared the plan")
}

// ChangedFields names the declared fields that differ between two versions of a row, in
// the wire spelling a refusal quotes. Store-computed fields are not here. spec compares
// two postconditions' checks (see [WithCheckSpec]); its error is a
// [*CheckRefusedError], and a nil spec asked to compare two checks gives an
// [*UnconfiguredError].
func ChangedFields(prev, next Job, spec CheckSpec) ([]string, error) {
	postconditions, err := postconditionsEqual(next.ID, prev.Postconditions, next.Postconditions, spec)
	if err != nil {
		return nil, err
	}
	var out []string
	add := func(name string, differs bool) {
		if differs {
			out = append(out, name)
		}
	}
	add("parent", prev.Parent != next.Parent)
	out = append(out, changedAgentFields(prev.Agent, next.Agent)...)
	add("checkpoint", prev.Checkpoint != next.Checkpoint)
	add("paths.write", !slices.Equal(prev.Paths.Write, next.Paths.Write))
	add("paths.deny", !slices.Equal(prev.Paths.Deny, next.Paths.Deny))
	add("paths.read", !slices.Equal(prev.Paths.Read, next.Paths.Read))
	add("paths.remove", !slices.Equal(prev.Paths.Remove, next.Paths.Remove))
	add("depends_on", !slices.Equal(prev.DependsOn, next.DependsOn))
	add("integrates", !slices.Equal(prev.Integrates, next.Integrates))
	add("paths.soft", !slices.Equal(prev.Paths.Soft, next.Paths.Soft))
	add("breaks", !slices.Equal(prev.Breaks, next.Breaks))
	add("follows", prev.Follows != next.Follows)
	add("brief_format", prev.BriefFormat != next.BriefFormat)
	add("delivery", prev.Delivery != next.Delivery)
	add("parent_head", prev.ParentHead != next.ParentHead)
	add("validation", prev.Validation != next.Validation)
	add("postconditions", !postconditions)
	add("deviations", !slices.Equal(prev.Deviations, next.Deviations))
	add("state", prev.State != next.State)
	add("read_only", prev.ReadOnly != next.ReadOnly)
	add("max_attempts", prev.MaxAttempts != next.MaxAttempts)
	add("max_claims", prev.MaxClaims != next.MaxClaims)
	add("weight", prev.Weight != next.Weight)
	add("reported_base", prev.ReportedBase != next.ReportedBase)
	// A worker's put can move it through a timeout, and a holder that extends its own
	// bound has none.
	add("deadline", prev.Deadline != next.Deadline)
	return out, nil
}

// SpecChanges names the spec fields that differ between prev and next: [ChangedFields]
// less the ones a declaration never writes.
func SpecChanges(prev, next Job, spec CheckSpec) ([]string, error) {
	changed, err := ChangedFields(prev, next, spec)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(changed, func(f string) bool {
		return f == "state" || f == "reported_base" || f == "deadline"
	}), nil
}

// changedAgentFields names what differs between two agent sections: agent when only one
// exists, else each member that differs.
func changedAgentFields(prev, next *Agent) []string {
	switch {
	case prev == nil && next == nil:
		return nil
	case prev == nil || next == nil:
		return []string{"agent"}
	}
	var out []string
	if prev.Model != next.Model {
		out = append(out, "agent.model")
	}
	if prev.Instructions != next.Instructions {
		out = append(out, "agent.instructions")
	}
	if prev.Worker != next.Worker {
		out = append(out, "agent.worker")
	}
	return out
}

// postconditionsEqual is explicit rather than reflect.DeepEqual because it grades every
// bound worker mutation: a holder that could rewrite a postcondition's kind,
// expectation or subject could grade itself done. Checks go through spec; id names the
// row in a refusal.
func postconditionsEqual(id string, a, b []Postcondition, spec CheckSpec) (bool, error) {
	if len(a) != len(b) {
		return false, nil
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Description != b[i].Description ||
			a[i].Kind != b[i].Kind || a[i].Expect != b[i].Expect ||
			!slices.Equal(a[i].Paths, b[i].Paths) || !slices.Equal(a[i].Symbols, b[i].Symbols) ||
			!slices.Equal(a[i].DependsOn, b[i].DependsOn) ||
			!slices.Equal(a[i].Accept, b[i].Accept) || a[i].Signature != b[i].Signature {
			return false, nil
		}
		same, err := checksEqual(id, a[i], b[i], spec)
		if err != nil || !same {
			return false, err
		}
	}
	return true, nil
}

// checksEqual compares a's and b's checks through spec; two that declare none are equal.
func checksEqual(id string, a, b Postcondition, spec CheckSpec) (bool, error) {
	switch has := !a.Check.IsZero(); {
	case has != !b.Check.IsZero():
		return false, nil
	case !has:
		return true, nil
	case spec == nil:
		return false, &UnconfiguredError{Op: "ChangedFields", Option: "WithCheckSpec"}
	}
	same, err := spec.Equal(a.Check, b.Check)
	if err != nil {
		return false, &CheckRefusedError{Job: id, Field: postconditionCheckField(b.ID), Err: err}
	}
	return same, nil
}

// listedIn reports whether every entry of inner is one outer also lists, as exact
// strings. Breaks entries are free text, so unlike [Subset] a `#` claims nothing.
func listedIn(inner, outer []string) bool {
	return !slices.ContainsFunc(inner, func(p string) bool {
		return !slices.ContainsFunc(outer, func(o string) bool { return strings.TrimSpace(o) == strings.TrimSpace(p) })
	})
}

// Subset reports whether every declaration in inner is within some entry of outer by
// [PathWithin]. Widening a glob is not within the narrower (`internal/**` is not within
// `internal/job/*.go`).
func Subset(inner, outer []string) bool {
	for _, p := range inner {
		p := strings.TrimSpace(p)
		if !slices.ContainsFunc(outer, func(o string) bool { return PathWithin(p, strings.TrimSpace(o)) }) {
			return false
		}
	}
	return true
}

// authorizeDelete refuses a bound holder deleting a row, its own included. A holder may
// end its job, which leaves the report the orchestrator reads; deleting it would remove
// the evidence the work was handed out.
func authorizeDelete(actor Actor, id string) error {
	if !actor.Bound() {
		return nil
	}
	return refuse(actor, id, "deleting a row removes the record that the work was handed out, so it belongs to whoever declared the plan;"+
		" a holder ENDS its job instead")
}

// forkAuthority is the Authority a fork by actor records (ADR 0045). A worker's child
// takes its parent's, and an unbound fork the store's head.
func forkAuthority(actor Actor, rows []Job, head func() string) string {
	if !actor.Bound() {
		return head()
	}
	if i := slices.IndexFunc(rows, func(r Job) bool { return r.ID == actor.Lease }); i >= 0 {
		return rows[i].Authority
	}
	return ""
}
