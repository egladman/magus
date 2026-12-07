package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type ErrorsSuite struct{ lowering }

func TestErrors(t *testing.T) { suite.Run(t, new(ErrorsSuite)) }

func (s *ErrorsSuite) TestErrorsAsRefuses() {
	s.refuses("import \"errors\"\n\ntype E struct{}\n\nfunc (e *E) Error() string { return \"\" }\n\nfunc F(err error) bool {\n\tvar e *E\n\treturn errors.As(err, &e)\n}", gapAddressOf, "errors.As")
}
