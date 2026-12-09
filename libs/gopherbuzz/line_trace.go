package buzz

import "github.com/egladman/magus/libs/gopherbuzz/trace"

// WithLineTrace has the session's VMs report what they run to t. A nil t
// changes nothing.
//
// The tracer takes the call interceptor slot and passes calls on to the
// interceptor already there. Give WithCallInterceptor first: given after, it
// replaces the tracer.
//
// A range names a file as SetSourceFile stamped it.
func WithLineTrace(t *trace.Recorder) Option {
	return func(s *Session) {
		if t == nil {
			return
		}
		t.Wrap(s.interceptor)
		s.interceptor = t
	}
}
