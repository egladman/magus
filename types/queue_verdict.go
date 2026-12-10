package types

// CandidateVerdict is one merge queue verdict as mergequeue\validate returns it to
// Buzz. It is flat because a nested queue change requires fields, so its mirror would
// have no default. Decision, Code and Result hold the queue's wire names, such as
// merge and passed.
type CandidateVerdict struct {
	Change          string   `json:"change"` // the change's id
	Head            string   `json:"head"`
	BaseCommit      string   `json:"base_commit,omitempty"`
	CandidateCommit string   `json:"candidate_commit,omitempty"`
	Decision        string   `json:"decision"`
	Code            string   `json:"code,omitempty"`
	Reason          string   `json:"reason,omitempty"`
	Argv            []string `json:"argv,omitempty"`
	ExitCode        *int     `json:"exit_code,omitempty"`
	Result          string   `json:"result,omitempty"`
}
