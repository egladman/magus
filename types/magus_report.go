package types

// ConformanceReport is Change.conformance()'s answer: the lens beside the
// freshness of the indexes it was drawn from.
type ConformanceReport struct {
	Conformance
	Indexes []SymbolIndexStatus `json:"indexes"`
}

// AttentionList is Workspace.attention()'s answer, the record
// `magus session attention -o json` prints.
type AttentionList struct {
	Requests []AttentionRequest `json:"requests"`
	Store    string             `json:"store"`
}

// AttentionRequest is one request as AttentionList carries it and a listing prints it.
// It is open while Answer and Withdrawal are both nil. sessions.AttentionRequest builds
// it: types cannot import sessions.
type AttentionRequest struct {
	ID         string               `json:"id"`
	Invocation string               `json:"invocation"`
	OpenedMs   int64                `json:"opened_ms"`
	Outcome    string               `json:"outcome"`
	Severity   string               `json:"severity,omitempty"`
	Source     string               `json:"source,omitempty"`
	Where      string               `json:"where,omitempty"`
	Files      []FileRef            `json:"files,omitempty"`
	Summary    string               `json:"summary"`
	Detail     string               `json:"detail,omitempty"`
	Options    []AttentionOption    `json:"options,omitempty"`
	Evidence   []string             `json:"evidence,omitempty"`
	Job        *AttentionJob        `json:"job,omitempty"`
	Origin     AttentionOrigin      `json:"origin"`
	Answer     *AttentionAnswer     `json:"answer,omitempty"`
	Withdrawal *AttentionWithdrawal `json:"withdrawal,omitempty"`
}

// AttentionOption is one answer a raised request offers the person. At most one
// option of a request is Recommended.
type AttentionOption struct {
	Label       string `json:"label"`
	Means       string `json:"means,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
}

// AttentionJob is the job a request concerns, stamped by magus when the request was
// raised. Dependents are the live jobs that depend on it. Checkpoint is the checkout's.
type AttentionJob struct {
	ID         string   `json:"id"`
	Parent     string   `json:"parent,omitempty"`
	Dependents []string `json:"dependents,omitempty"`
	Checkpoint string   `json:"checkpoint,omitempty"`
}

// AttentionOrigin is who raised, answered or withdrew a request, as the invocation that
// wrote the record started. Each field is a label its channel supplied, empty when it
// supplied none.
type AttentionOrigin struct {
	User    string          `json:"user,omitempty"`
	Harness string          `json:"harness,omitempty"`
	Session string          `json:"session,omitempty"`
	Agent   string          `json:"agent,omitempty"`
	Lease   *AttentionLease `json:"lease,omitempty"`
	// Unverified marks a raiser or withdrawer that no host's hook named with a session.
	Unverified bool `json:"unverified,omitempty"`
}

// AttentionLease is the job an origin acted under and how magus learned it. Source is
// binding, checkout, environment or flag, empty when Contested: a record answered while
// a weaker source named another job.
type AttentionLease struct {
	Job       string `json:"job"`
	Source    string `json:"source,omitempty"`
	Contested bool   `json:"contested,omitempty"`
}

// AttentionAnswer is a person's answer to a request. Option is the label Text named,
// empty for free text. Time is unix milliseconds.
type AttentionAnswer struct {
	Text   string          `json:"text,omitempty"`
	Option string          `json:"option,omitempty"`
	Origin AttentionOrigin `json:"origin"`
	Time   int64           `json:"time"`
}

// AttentionRaise is the request a caller raises for a person. Summary is the one line
// a listing shows. Evidence holds output refs or paths. A raiser names no job: magus
// stamps the one it holds.
type AttentionRaise struct {
	Summary  string            `json:"summary"`
	Detail   string            `json:"detail,omitempty"`
	Options  []AttentionOption `json:"options,omitempty"`
	Evidence []string          `json:"evidence,omitempty"`
}

// AttentionReason is why a raiser withdraws its request. Exactly one of the first three
// is set. Evidence is the output refs or paths that hold the answer it found. Job is the
// job that ended or carries the work now. Repeats is the request it repeats. Note is
// prose beside them.
type AttentionReason struct {
	Evidence []string `json:"evidence,omitempty"`
	Job      string   `json:"job,omitempty"`
	Repeats  string   `json:"repeats,omitempty"`
	Note     string   `json:"note,omitempty"`
}

// AttentionEmitted is what raising or withdrawing answers. ID names the request, which
// the queue holds only once the guard's after-call hook files the emission.
type AttentionEmitted struct {
	ID string `json:"id"`
}

// AttentionWithdrawal is why a request's raiser withdrew it. Exactly one of three is
// set. Evidence is the output refs or paths that hold the answer it found. Job is the
// job that ended or carries the work now. Repeats is the request it repeats. Note is
// prose beside them. magus stamps Origin and Time, in unix milliseconds.
type AttentionWithdrawal struct {
	Evidence []string        `json:"evidence,omitempty"`
	Job      string          `json:"job,omitempty"`
	Repeats  string          `json:"repeats,omitempty"`
	Note     string          `json:"note,omitempty"`
	Origin   AttentionOrigin `json:"origin"`
	Time     int64           `json:"time,omitempty"`
}
