package ffi

import (
	"context"
	"fmt"
	"slices"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// loggerProtocol is log's Logger as Session.Conforms spells it. The module
// declares no namespace, so its import path qualifies the name.
const loggerProtocol = `log\Logger`

// logSink holds the loggers installed through one log module. A child session
// shares its parent's module, so each logger is kept by the session that
// received log\sink.
type logSink struct {
	installed map[*buzz.Session]*installedLogger
}

type installedLogger struct {
	pin *vm.Pin
	// calling is true while the logger runs. A log call it makes reaches the
	// host, so a logger can forward without calling itself.
	calling bool
}

// RegisterLogSink adds sink to m, the log module map, and routes its six
// functions through the installed logger. Every host that binds log calls this.
//
// A sink lasts until its session is released: nothing marks where a run ends.
// A pooled session that installs one inside a target keeps it for later
// targets: install it where the run starts.
func RegisterLogSink(m vm.Value) {
	sink := &logSink{installed: map[*buzz.Session]*installedLogger{}}
	m.MapSet("sink", vm.DirectValue("log.sink", sink.install))
	for _, name := range []string{"trace", "debug", "info", "warn", "error"} {
		sink.route(m, name, 2)
	}
	sink.route(m, "at", 3)
}

func (l *logSink) install(ctx context.Context, args []vm.Value) (vm.Value, error) {
	sess, err := buzz.SessionFromContext(ctx)
	if err != nil {
		return vm.Null, Error(fmt.Errorf("log.sink: %w", err))
	}
	if len(args) == 0 || !sess.Conforms(args[0], loggerProtocol) {
		got := "nothing"
		if len(args) > 0 {
			got = valueKind(args[0])
		}
		return vm.Null, Error(fmt.Errorf("log.sink: logger must be an object declared as object<%s>, got %s", loggerProtocol, got))
	}
	if prev := l.installed[sess]; prev != nil {
		prev.pin.Release()
	}
	// No stack names the logger between log calls.
	l.installed[sess] = &installedLogger{pin: sess.Pin(args[0])}
	return vm.Null, nil
}

// route replaces m[name] with a function that calls the installed logger's
// method of that name, and the host function while none is installed. params
// counts the method's parameters, attrs last.
func (l *logSink) route(m vm.Value, name string, params int) {
	host, _ := m.MapGet(name)
	label := "log." + name
	// Captured: once replaced, only this closure names the host function.
	m.MapSet(name, vm.DirectClosure(label, func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		// A call no session runs has no logger to reach.
		sess, _ := buzz.SessionFromContext(ctx)
		logger := l.installed[sess]
		if logger == nil || logger.calling {
			return vm.CallDirect(ctx, host, args)
		}
		// CallMethod takes every parameter, so an omitted attrs gets its default.
		if len(args) == params-1 {
			args = append(slices.Clone(args), vm.NewMap())
		}
		logger.calling = true
		defer func() { logger.calling = false }()
		_, err := sess.CallMethod(ctx, logger.pin.Value(), name, args)
		return vm.Null, err
	}, host))
}

// valueKind names v for a refusal: its object type, else its Buzz kind.
func valueKind(v vm.Value) string {
	if name := v.ObjectTypeName(); name != "" {
		return name
	}
	return v.Kind()
}
