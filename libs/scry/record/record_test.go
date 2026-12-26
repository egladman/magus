package record

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/codec/json"
)

type KeysSuite struct{ suite.Suite }

func TestRecord(t *testing.T) {
	suite.Run(t, new(KeysSuite))
}

func (s *KeysSuite) TestProcessKeys() {
	got, err := json.Marshal(Process{
		Version: ProcessVersion,
		ID:      ID{PID: 7, Started: time.Unix(0, 0).UTC()},
		PPID:    1,
		Name:    "worker",
		Args:    []string{"worker", "--token", "<masked 3 chars>"},
		Memory:  []Memory{{Measure: MeasureFootprintEstimate, Bytes: 9, Source: "status"}},
		Unread:  []Unread{{Field: "resident", Reason: "denied"}},
	})
	s.Require().NoError(err)
	s.JSONEq(`{
		"api_version":"scry.process/v1alpha1",
		"id":{"pid":7,"started":"1970-01-01T00:00:00Z"},
		"ppid":1,"name":"worker",
		"args":["worker","--token","<masked 3 chars>"],"args_masked":false,
		"memory":[{"measure":"footprint~","bytes":9,"source":"status"}],
		"unread":[{"field":"resident","reason":"denied"}]
	}`, string(got))
}

func (s *KeysSuite) TestAnswerKeys() {
	got, err := json.Marshal(Answer{
		Version:  AnswerVersion,
		Kind:     "ps",
		Platform: "linux/amd64",
		At:       time.Unix(0, 0).UTC(),
		Data:     "text",
		Unread:   []Unread{},
		Elided:   &Elided{Shown: 8, Total: 9, Next: "scry ps --all"},
		Next:     []Next{{Command: "scry ps --all", Reason: "one row left out"}},
		Error:    &Error{Code: "E1", Message: "failed", Hint: "retry", URL: "https://example.com"},
	})
	s.Require().NoError(err)
	s.JSONEq(`{
		"api_version":"scry.answer/v1alpha1","kind":"ps","platform":"linux/amd64",
		"at":"1970-01-01T00:00:00Z","data":"text","unread":[],
		"elided":{"shown":8,"total":9,"next":"scry ps --all"},
		"next":[{"command":"scry ps --all","reason":"one row left out"}],
		"error":{"code":"E1","message":"failed","hint":"retry","url":"https://example.com"}
	}`, string(got))
}

func (s *KeysSuite) TestAnswerWithoutErrorWritesNull() {
	got, err := json.Marshal(Answer{Version: AnswerVersion, Unread: []Unread{}, Next: []Next{}})
	s.Require().NoError(err)
	s.JSONEq(`{
		"api_version":"scry.answer/v1alpha1","kind":"","platform":"",
		"at":"0001-01-01T00:00:00Z","data":null,"unread":[],"next":[],"error":null
	}`, string(got))
}
