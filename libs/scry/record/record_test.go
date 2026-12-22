package record_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/scry/record"
)

type RecordSuite struct{ suite.Suite }

func TestRecord(t *testing.T) {
	suite.Run(t, new(RecordSuite))
}

func (s *RecordSuite) TestProcessKeys() {
	got, err := json.Marshal(record.Process{
		Version: record.ProcessVersion,
		ID:      record.ID{PID: 7, Started: time.Unix(0, 0).UTC()},
		PPID:    1,
		Name:    "worker",
		Args:    []string{"worker", "--token", "<masked 3 chars>"},
		Memory:  []record.Memory{{Measure: record.MeasureFootprintEstimate, Bytes: 9, Source: "status"}},
		Unread:  []record.Unread{{Field: "resident", Reason: "denied"}},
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

func (s *RecordSuite) TestAnswerKeys() {
	got, err := json.Marshal(record.Answer{
		Version:  record.AnswerVersion,
		Kind:     "ps",
		Platform: "linux/amd64",
		At:       time.Unix(0, 0).UTC(),
		Data:     "text",
		Unread:   []record.Unread{},
		Elided:   &record.Elided{Shown: 8, Total: 9, Next: "scry ps --all"},
		Next:     []record.Next{{Command: "scry ps --all", Reason: "one row left out"}},
		Error:    &record.Error{Code: "E1", Message: "failed", Hint: "retry", URL: "https://example.com"},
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

func (s *RecordSuite) TestAnswerWithoutErrorWritesNull() {
	got, err := json.Marshal(record.Answer{Version: record.AnswerVersion, Unread: []record.Unread{}, Next: []record.Next{}})
	s.Require().NoError(err)
	s.JSONEq(`{
		"api_version":"scry.answer/v1alpha1","kind":"","platform":"",
		"at":"0001-01-01T00:00:00Z","data":null,"unread":[],"next":[],"error":null
	}`, string(got))
}
