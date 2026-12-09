package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type ErrorsSuite struct{ lowering }

func TestErrors(t *testing.T) { suite.Run(t, new(ErrorsSuite)) }

func (s *ErrorsSuite) TestSQLNoRowsIsOneValueErrorsIsFinds() {
	s.agree(`package probe
import (
    "database/sql"
    "errors"
    "fmt"
)
func find(hit bool) error {
    if hit { return nil }
    return sql.ErrNoRows
}
func Probe() string {
    out := ""
    for _, hit := range []bool{true, false} {
        err := find(hit)
        out += fmt.Sprintf("[%v|%v", err, errors.Is(err, sql.ErrNoRows))
        if err != nil {
            wrapped := fmt.Errorf("get item: %w", err)
            out += fmt.Sprintf("|%v|%v|%v", wrapped, errors.Is(wrapped, sql.ErrNoRows), errors.Is(errors.New("sql: no rows in result set"), sql.ErrNoRows))
        }
        out += "]"
    }
    return out
}`)
}

func (s *ErrorsSuite) TestSQLNoRowsAloneImportsSupport() {
	s.agree(`package probe
import "database/sql"
func missing() error { return sql.ErrNoRows }
func Probe() string {
    err := missing()
    if err == sql.ErrNoRows { return "same" }
    return "other"
}`)
}

func (s *ErrorsSuite) TestErrorsAsRefuses() {
	s.refuses("import \"errors\"\n\ntype E struct{}\n\nfunc (e *E) Error() string { return \"\" }\n\nfunc F(err error) bool {\n\tvar e *E\n\treturn errors.As(err, &e)\n}", gapAddress, "errors.As")
}
