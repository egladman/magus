package buzz

import (
	"context"
	"testing"

	"github.com/egladman/magus/libs/gopherbuzz/trace"
	vmpackage "github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// namedCalls is a host's interceptor: it records the natives it is asked about.
type namedCalls struct{ names []string }

func (n *namedCalls) InterceptCall(ctx context.Context, name string, args []vmpackage.Value, call vmpackage.Callable) (vmpackage.Value, error) {
	n.names = append(n.names, name)
	return call(ctx, args)
}

func TestWithLineTraceKeepsTheInterceptorSetBeforeIt(t *testing.T) {
	tracer, err := trace.New(trace.Options{
		Ranges:     []trace.Range{{Start: 1, End: 1}},
		NoSyscalls: true, NoCounters: true,
	})
	require.NoError(t, err)
	host := &namedCalls{}
	sess := NewSession(t.Context(), WithEmbedded(), WithCallInterceptor(host), WithLineTrace(tracer))
	t.Cleanup(func() { _ = sess.Close() })
	sess.SetGlobal("ping", vmpackage.DirectValue("ping", func(context.Context, []vmpackage.Value) (vmpackage.Value, error) {
		return vmpackage.Null, nil
	}))
	require.NoError(t, sess.Exec(t.Context(), "ping();\n"))

	assert.Equal(t, []string{"ping"}, host.names, "the host still sees the call")
	ranges := tracer.Finish().Ranges
	require.Len(t, ranges, 1)
	assert.Equal(t, []trace.Count{{Name: "ping", Count: 1}}, ranges[0].Natives)
}
