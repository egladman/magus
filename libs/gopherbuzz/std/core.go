package std

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// coreModule builds the "std" module matching Buzz's std reference:
// https://buzz-lang.dev/0.5.0/reference/std/std.html
//
// out picks std.print's writer per call; Register's always answers os.Stdout.
// Embeddings that capture a program's output (e.g. a browser playground) supply
// their own writer via RegisterWithOutput, or pick one per call with
// ModuleEnv.OutFunc.
func coreModule(out func(context.Context) io.Writer) vm.Value {
	m := mod()
	m.MapSet("assert", function("std.assert", stdAssert))
	m.MapSet("print", function("std.print", makeStdPrint(out)))
	m.MapSet("parseInt", function("std.parseInt", stdParseInt))
	m.MapSet("parseDouble", function("std.parseDouble", stdParseDouble))
	m.MapSet("toInt", function("std.toInt", stdToInt))
	m.MapSet("toDouble", function("std.toDouble", stdToDouble))
	m.MapSet("char", function("std.char", stdChar))
	m.MapSet("random", function("std.random", stdRandom))
	m.MapSet("pattern", function("std.pattern", stdPattern))
	m.MapSet("currentFiber", function("std.currentFiber", stdCurrentFiber))
	m.MapSet("panic", function("std.panic", stdPanic))
	m.MapSet("toUd", function("std.toUd", stdToUd))
	m.MapSet("parseUd", function("std.parseUd", stdParseUd))
	return m
}

// unsupported returns a Callable that always fails with a descriptive error.
func unsupported(name, reason string) func(context.Context, []vm.Value) (vm.Value, error) {
	return func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.Null, fmt.Errorf("%s: not supported in the magus/buzz embedding: %s", name, reason)
	}
}

func stdAssert(_ context.Context, args []vm.Value) (vm.Value, error) {
	if len(args) < 1 {
		return vm.Null, fmt.Errorf("std.assert: requires at least 1 argument")
	}
	if !args[0].Bool() {
		msg := "assertion failed"
		if len(args) >= 2 && args[1].IsString() {
			msg = args[1].AsString()
		}
		return vm.Null, fmt.Errorf("std.assert: %s", msg)
	}
	return vm.Null, nil
}

func makeStdPrint(out func(context.Context) io.Writer) func(context.Context, []vm.Value) (vm.Value, error) {
	return func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		w := out(ctx)
		if w == nil {
			return vm.Null, errors.New("std.print: the host supplied no output writer")
		}
		if len(args) < 1 {
			fmt.Fprintln(w)
			return vm.Null, nil
		}
		fmt.Fprintln(w, args[0].String())
		return vm.Null, nil
	}
}

func stdParseInt(_ context.Context, args []vm.Value) (vm.Value, error) {
	if len(args) < 1 || !args[0].IsString() {
		return vm.Null, fmt.Errorf("std.parseInt: requires a str argument")
	}
	// 48 bits, upstream's i48: past it upstream returns null, where IntValue
	// would wrap.
	n, err := strconv.ParseInt(args[0].AsString(), 10, 48)
	if err != nil {
		return vm.Null, nil // return null on parse failure (Buzz returns int?)
	}
	return vm.IntValue(n), nil
}

func stdParseDouble(_ context.Context, args []vm.Value) (vm.Value, error) {
	if len(args) < 1 || !args[0].IsString() {
		return vm.Null, fmt.Errorf("std.parseDouble: requires a str argument")
	}
	f, err := strconv.ParseFloat(args[0].AsString(), 64)
	if err != nil {
		return vm.Null, nil // return null on parse failure (Buzz returns double?)
	}
	return vm.FloatValue(f), nil
}

func stdToInt(_ context.Context, args []vm.Value) (vm.Value, error) {
	if len(args) < 1 {
		return vm.Null, fmt.Errorf("std.toInt: requires 1 argument")
	}
	switch {
	case args[0].IsFloat():
		n, err := vm.FloatToInt(args[0].AsFloat())
		if err != nil {
			return vm.Null, fmt.Errorf("std.toInt: %w", err)
		}
		return vm.IntValue(n), nil
	case args[0].IsInt():
		return args[0], nil
	default:
		return vm.Null, fmt.Errorf("std.toInt: expected double, got %s", args[0].Kind())
	}
}

func stdToDouble(_ context.Context, args []vm.Value) (vm.Value, error) {
	if len(args) < 1 {
		return vm.Null, fmt.Errorf("std.toDouble: requires 1 argument")
	}
	switch {
	case args[0].IsInt():
		return vm.FloatValue(float64(args[0].AsInt())), nil
	case args[0].IsFloat():
		return args[0], nil
	default:
		return vm.Null, fmt.Errorf("std.toDouble: expected int, got %s", args[0].Kind())
	}
}

func stdChar(_ context.Context, args []vm.Value) (vm.Value, error) {
	if len(args) < 1 || !args[0].IsInt() {
		return vm.Null, fmt.Errorf("std.char: requires an int argument")
	}
	r := rune(args[0].AsInt())
	if !utf8.ValidRune(r) {
		return vm.Null, fmt.Errorf("std.char: invalid Unicode code point %d", args[0].AsInt())
	}
	return vm.StringValue(string(r)), nil
}

func stdRandom(_ context.Context, args []vm.Value) (vm.Value, error) {
	var lo, hi int64
	switch len(args) {
	case 0:
		// random() with no args: 0..maxInt
		return vm.IntValue(rand.Int64()), nil //nolint:gosec
	case 1:
		if !args[0].IsInt() {
			return vm.Null, fmt.Errorf("std.random: arguments must be int")
		}
		hi = args[0].AsInt()
		lo = 0
	case 2:
		if !args[0].IsInt() || !args[1].IsInt() {
			return vm.Null, fmt.Errorf("std.random: arguments must be int")
		}
		lo = args[0].AsInt()
		hi = args[1].AsInt()
	default:
		return vm.Null, fmt.Errorf("std.random: expected 0, 1 or 2 arguments")
	}
	if lo > hi {
		return vm.Null, fmt.Errorf("std.random: min (%d) > max (%d)", lo, hi)
	}
	if lo == hi {
		return vm.IntValue(lo), nil
	}
	n := rand.Int64N(hi-lo) + lo //nolint:gosec
	return vm.IntValue(n), nil
}

// stdCurrentFiber returns null in the Go embedding — there is no current fiber
// object from the host's perspective. A running Buzz fiber has no way to surface
// its own value to Go; this stub keeps scripts that call currentFiber() from
// crashing.
func stdCurrentFiber(_ context.Context, _ []vm.Value) (vm.Value, error) {
	return vm.Null, nil
}

func stdPanic(_ context.Context, args []vm.Value) (vm.Value, error) {
	msg := "panic"
	if len(args) >= 1 && args[0].IsString() {
		msg = args[0].AsString()
	}
	return vm.Null, fmt.Errorf("std.panic: %s", msg)
}

// stdPattern compiles a runtime string into a pat value — the dynamic twin of
// the $"..." literal, for patterns that arrive from config files or user
// input. A malformed pattern raises (catchable) rather than returning null,
// so the caller hears *why* it is bad. (Callers writing the pattern as a Buzz
// string literal must escape braces — \{2\} — since ordinary strings
// interpolate; $"..." literals don't have this problem.)
func stdPattern(_ context.Context, args []vm.Value) (vm.Value, error) {
	if len(args) < 1 || !args[0].IsString() {
		return vm.Null, fmt.Errorf("std.pattern: requires a str argument")
	}
	return vm.PatValue(args[0].AsString())
}

// stdToUd converts a number to userdata. Upstream's `ud` is a Zig `*anyopaque`,
// which is why this pair was stubbed as unsupported for as long as it existed, but
// the VM has carried a userdata value (`udObj`, a bare uintptr) all along, and what
// upstream's std.buzz actually asserts of one is only that `toUd(23) is ud` and
// that `parseUd("42") == toUd(42)`. Both are satisfied by carrying the numeric
// payload in the address slot, so the Go embedding can answer this after all.
//
// It is NOT a pointer here, and nothing dereferences it. A ud that came from FFI
// still holds a real address; one made this way holds a number, exactly as
// upstream's own toUd does with an integer cast.
func stdToUd(_ context.Context, args []vm.Value) (vm.Value, error) {
	if len(args) < 1 {
		return vm.Null, fmt.Errorf("std.toUd: requires 1 argument")
	}
	switch {
	case args[0].IsInt():
		return vm.UDValue(uintptr(args[0].AsInt())), nil
	case args[0].IsFloat():
		return vm.UDValue(uintptr(args[0].AsFloat())), nil
	}
	return vm.Null, fmt.Errorf("std.toUd: requires an int or double argument")
}

// stdParseUd parses a decimal string into userdata. Null on a malformed input,
// matching how std's other parse* functions report a miss rather than raising.
func stdParseUd(_ context.Context, args []vm.Value) (vm.Value, error) {
	if len(args) < 1 || !args[0].IsString() {
		return vm.Null, fmt.Errorf("std.parseUd: requires a str argument")
	}
	n, err := strconv.ParseUint(strings.TrimSpace(args[0].AsString()), 10, 64)
	if err != nil {
		return vm.Null, nil
	}
	return vm.UDValue(uintptr(n)), nil
}
