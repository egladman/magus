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

// logSink holds the Logger a script installed with log\sink, for the sessions
// that share one log module.
type logSink struct {
	// pin is nil until a script installs a logger.
	pin *vm.Pin
	// calling is true while the logger runs. A log call it makes reaches the
	// host, so a logger can forward without calling itself.
	calling bool
}

// RegisterLogSink adds sink to m, the log module map, and routes its six
// functions through the logger sink installs. With none installed they run as
// generated. Every host that binds log calls this.
//
// No std.Method can declare these: a trampoline hands its Impl a Go copy of the
// object, which has no methods.
func RegisterLogSink(m vm.Value) {
	sink := &logSink{}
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
	if l.pin != nil {
		l.pin.Release()
	}
	// No stack names the logger between log calls.
	l.pin = sess.Pin(args[0])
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
		if l.pin == nil || l.calling {
			return vm.CallDirect(ctx, host, args)
		}
		sess, err := buzz.SessionFromContext(ctx)
		if err != nil {
			return vm.Null, Error(fmt.Errorf("%s: %w", label, err))
		}
		// CallMethod takes every parameter, so an omitted attrs gets its default.
		if len(args) == params-1 {
			args = append(slices.Clone(args), vm.NewMap())
		}
		l.calling = true
		defer func() { l.calling = false }()
		_, err = sess.CallMethod(ctx, l.pin.Value(), name, args)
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
