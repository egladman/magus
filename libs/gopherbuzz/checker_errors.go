package buzz

import (
	"fmt"

	"github.com/egladman/magus/libs/diagnostics"
)

// typeError is one finding of the parser or checker. An empty Code renders as
// plain text with no docs link. The zero Severity is an error.
type typeError struct {
	Line, Col int
	Code      diagnostics.Code
	Msg       string
	Severity  Severity
	// namespace is the module an error names, so the session can add its import line.
	namespace string
	// member is the name no module or scope here has, and bare is Msg without its hint.
	// The session, which knows every module, may have a better hint.
	member, bare string
	cause        error
}

func (e typeError) Unwrap() error { return e.cause }

func (e typeError) Error() string {
	severity := ""
	if e.Severity == SeverityWarning {
		severity = "warning: "
	}
	msg := fmt.Sprintf("buzz: line %d:%d: %s%s", e.Line, e.Col, severity, e.Msg)
	if e.Code == "" {
		return msg
	}
	return fmt.Sprintf("[%s] %s\n  see: %s", e.Code, msg, bzz.URL(e.Code))
}

// As hands errors.As a *diagnostics.Error, so an embedder can branch on the code
// without naming this type. An error with no code declines.
func (e typeError) As(target any) bool {
	p, ok := target.(**diagnostics.Error)
	if !ok || e.Code == "" {
		return false
	}
	*p = bzz.Errorf(e.Code, "%s", e.Msg)
	return true
}
