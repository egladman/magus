package verdict

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/codec/json"
)

type JudgmentSuite struct{ suite.Suite }

func TestJudgment(t *testing.T) { suite.Run(t, new(JudgmentSuite)) }

// The hook glue of every host parses this envelope, so its keys and their order are the
// contract.
func (s *JudgmentSuite) TestWireShapeKeepsEveryKeyInOrder() {
	full := Judgment{
		APIVersion: "safetyscissors.verdict/v1alpha2",
		Decision:   Deny,
		Reason:     "no <b>",
		Context:    "fyi",
		Rule:       "some-rule",
		Lease:      "job-a",
		LeaseFrom:  "flag",
		NextSteps: []NextStep{{
			ID:    "deny-remedy-some-rule",
			Run:   "magus run test . && echo done",
			Argv:  []string{"magus", "run", "test", "."},
			Why:   "because",
			Reads: true,
		}},
		Notice: "for the person",
	}
	got, err := json.Marshal(full)
	s.Require().NoError(err)
	s.Equal(`{"api_version":"safetyscissors.verdict/v1alpha2","decision":"deny","reason":"no <b>","context":"fyi","rule":"some-rule",`+
		`"lease":"job-a","lease_from":"flag","next_steps":[{"id":"deny-remedy-some-rule","run":"magus run test . && echo done",`+
		`"argv":["magus","run","test","."],"why":"because","reads":true}],"notice":"for the person"}`, string(got))

	var back Judgment
	s.Require().NoError(json.Unmarshal(got, &back))
	s.Equal(full, back)
}

func (s *JudgmentSuite) TestADeferNamesOnlyItsDecision() {
	deferred, err := json.Marshal(Judgment{APIVersion: APIVersion, Decision: Defer})
	s.Require().NoError(err)
	s.Equal(`{"api_version":"safetyscissors.verdict/v1alpha1","decision":"defer"}`, string(deferred))
}

// A glue older than the notice reads the envelope it always did: the notice comes last and
// leaves the decision a defer.
func (s *JudgmentSuite) TestANoticeRidesADeferUnchanged() {
	noticed, err := json.Marshal(Judgment{APIVersion: APIVersion, Decision: Defer, Notice: "n"})
	s.Require().NoError(err)
	s.Equal(`{"api_version":"safetyscissors.verdict/v1alpha1","decision":"defer","notice":"n"}`, string(noticed))

	var older struct {
		Decision Decision `json:"decision"`
		Reason   string   `json:"reason"`
		Context  string   `json:"context"`
	}
	s.Require().NoError(json.Unmarshal(noticed, &older))
	s.Equal(Defer, older.Decision)
	s.Empty(older.Reason)
	s.Empty(older.Context)
}

// The retired names are refused on the way in, so an envelope from an older build fails
// loudly instead of reading as a yes.
func (s *JudgmentSuite) TestUnmarshalRefusesTheRetiredDecisions() {
	for _, name := range []string{"pass", "allow"} {
		var back Judgment
		err := json.Unmarshal([]byte(`{"api_version":"safetyscissors.verdict/v1alpha1","decision":"`+name+`"}`), &back)
		var unknown *UnknownDecisionError
		s.Require().ErrorAs(err, &unknown, name)
		s.Equal(name, unknown.Decision)
	}
}

// A refused call reports the deny itself: its reason as the message, and the whole
// judgment for a caller that reads the rule or the remedy.
func (s *JudgmentSuite) TestDeniedErrorCarriesTheJudgment() {
	deny := Judgment{Decision: Deny, Reason: "run it through the target", Rule: "raw-tool"}
	var err error = &DeniedError{Judgment: deny}

	s.Equal(deny.Reason, err.Error())
	var denied *DeniedError
	s.Require().ErrorAs(fmt.Errorf("run: %w", err), &denied)
	s.Equal(deny, denied.Judgment)
}
