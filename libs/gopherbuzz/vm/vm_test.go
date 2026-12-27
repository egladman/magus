package vm

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewVMNotNil(t *testing.T) {
	v := NewVM(context.Background())
	require.NotNil(t, v, "NewVM() returned nil")
}

func TestSetContextKeepsVMOnContext(t *testing.T) {
	v := NewVM(context.Background())
	v.SetContext(context.Background())
	assert.Same(t, v, FromContext(v.ctx), "FromContext(v.ctx) after SetContext")
}

func TestIsFiberIntIsFalse(t *testing.T) {
	assert.False(t, IsFiber(IntValue(1)), "IsFiber(IntValue(1))")
}

func TestIsFiberNullIsFalse(t *testing.T) {
	assert.False(t, IsFiber(NullValue()), "IsFiber(NullValue())")
}

func TestIsFiberBoolIsFalse(t *testing.T) {
	assert.False(t, IsFiber(BoolValue(false)), "IsFiber(BoolValue(false))")
}

func TestIsFiberStrIsFalse(t *testing.T) {
	assert.False(t, IsFiber(StringValue("fiber")), "IsFiber(StrValue('fiber'))")
}

func TestIsFiberListIsFalse(t *testing.T) {
	assert.False(t, IsFiber(ListValue(nil)), "IsFiber(ListValue(nil))")
}

func TestNewVMCallDepthZero(t *testing.T) {
	v := NewVM(context.Background())
	assert.Equal(t, 0, v.CallDepth(), "CallDepth() for a fresh VM")
}

func TestAVMOnACallersContextStartsAtItsDepth(t *testing.T) {
	caller := NewVM(context.Background())
	caller.depth = 5
	caller.frames = make([]frame, 10)
	assert.Equal(t, 15, NewVM(caller.ctx).depth, "a nested VM runs on the caller's Go stack")
}

// A fiber runs on whichever Go stack resumes it, so its depth follows the
// resumer, not the VM that made it.
func TestSetContextRebasesDepthOnTheResumer(t *testing.T) {
	maker := NewVM(context.Background())
	maker.frames = make([]frame, 3)
	fiber := newFiberVM(maker)
	assert.Equal(t, 3, fiber.depth)

	resumer := NewVM(context.Background())
	resumer.frames = make([]frame, 40)
	fiber.SetContext(resumer.ctx)
	assert.Equal(t, 40, fiber.depth)

	fiber.SetContext(context.Background())
	assert.Zero(t, fiber.depth, "a host resume carries no VM")

	fiber.SetContext(fiber.ctx)
	assert.Zero(t, fiber.depth, "a VM is never its own caller")
}

func TestPushFramePastTheCapIsTheSentinel(t *testing.T) {
	v := NewVM(context.Background())
	v.depth = maxFrames
	err := v.pushFrame(&funObj{Chunk: &Chunk{}}, nil)
	assert.ErrorIs(t, err, ErrStackOverflow)
}

// A collector runs on the sweeping VM's Go stack, so it counts against its depth.
func TestACollectorPastTheCapFailsWithTheSentinel(t *testing.T) {
	v := NewVM(context.Background())
	v.depth = maxFrames
	collect := &funObj{Chunk: &Chunk{}}
	inst := &objectInst{Def: &objectDefObj{Methods: []methodEntry{{Name: "collect", Fn: collect}}}}
	require.ErrorIs(t, v.callCollector(inst), ErrStackOverflow)
}

// A host callable that wraps the overflow still hands the catch the same str.
func TestRaiseHostErrorCatchesAWrappedOverflowAsItsMessage(t *testing.T) {
	v := NewVM(context.Background())
	v.frames = []frame{{chunk: &Chunk{}}}
	v.catchStack = []catchEntry{{frameIdx: 0, catchIP: 7}}
	faults := 0
	v.SetFaultHook(func(FaultKind) { faults++ })

	require.True(t, v.raiseHostError(fmt.Errorf("list.map: %w", ErrStackOverflow)))
	require.Len(t, v.stack, 1)
	assert.Equal(t, ErrStackOverflow.Error(), v.stack[0].AsString())
	assert.Equal(t, 7, v.frames[0].ip)
	assert.Zero(t, faults, "an overflow is a throw, not a host fault")
}

func TestRaiseHostErrorLeavesAnUncaughtOverflowToTheCaller(t *testing.T) {
	v := NewVM(context.Background())
	assert.False(t, v.raiseHostError(ErrStackOverflow))
}

// structured is a host error that opts into the map form.
type structured struct{ code, msg, url string }

func (e structured) Error() string { return fmt.Sprintf("[%s] %s", e.code, e.msg) }
func (e structured) BuzzError() map[string]string {
	return map[string]string{"code": e.code, "message": e.msg, "url": e.url}
}

// emptyFields opts in but supplies nothing, which must degrade to the string form rather
// than handing a magusfile an empty map to index into.
type emptyFields struct{}

func (emptyFields) Error() string                { return "nothing here" }
func (emptyFields) BuzzError() map[string]string { return nil }

// noMessage supplies fields but omits "message"; the raiser fills it so a caught value is
// always printable.
type noMessage struct{}

func (noMessage) Error() string                { return "rendered form" }
func (noMessage) BuzzError() map[string]string { return map[string]string{"code": "MGS9999"} }

func TestCaughtValueRendersStructuredErrors(t *testing.T) {
	machine := NewVM(context.Background())
	caughtValue := func(err error) Value { return machine.caughtValue(nil, err) }
	t.Run("a plain error stays a string, per upstream", func(t *testing.T) {
		// Upstream Buzz surfaces a host failure as a str, and this package's conformance
		// fixtures pin that. Enriching is the EMBEDDER's opt-in, not a VM default.
		v := caughtValue(errors.New("boom"))
		if v.tag() == tagMap {
			t.Fatal("a plain error must stay a string; changing that diverges from upstream")
		}
		if v.String() != "boom" {
			t.Fatalf("got %q", v.String())
		}
	})

	t.Run("a structured error becomes an indexable map", func(t *testing.T) {
		v := caughtValue(structured{code: "MGS2001", msg: "denied", url: "https://x/MGS2001"})
		if v.tag() != tagMap {
			t.Fatal("a structured error must reach catch as a map, not a sentence to parse")
		}
		for key, want := range map[string]string{
			"code": "MGS2001", "message": "denied", "url": "https://x/MGS2001",
		} {
			got, ok := v.MapGet(key)
			if !ok || got.String() != want {
				t.Fatalf("%s: got %q present=%v, want %q", key, got.String(), ok, want)
			}
		}
	})

	t.Run("it is found through a wrap", func(t *testing.T) {
		// Host errors are routinely wrapped on the way out; the structure must survive.
		v := caughtValue(fmt.Errorf("while doing the thing: %w", structured{code: "MGS1", msg: "m"}))
		if v.tag() != tagMap {
			t.Fatal("errors.As must reach a wrapped structured error")
		}
	})

	t.Run("empty fields degrade to the string form", func(t *testing.T) {
		v := caughtValue(emptyFields{})
		if v.tag() == tagMap {
			t.Fatal("an empty map would be worse than the string it replaced")
		}
	})

	t.Run("a throw from another VM is caught as the value thrown", func(t *testing.T) {
		v := caughtValue(errorUncaught(IntValue(7)))
		if !v.IsInt() || v.AsInt() != 7 {
			t.Fatalf("got %s, want the int 7", v.String())
		}
	})

	t.Run("a wrapped throw keeps the host's message", func(t *testing.T) {
		v := caughtValue(fmt.Errorf("generate: %w", errorUncaught(StringValue("boom"))))
		if v.String() != "generate: buzz: uncaught error: boom" {
			t.Fatalf("got %q", v.String())
		}
	})

	t.Run("a missing message is filled from Error()", func(t *testing.T) {
		v := caughtValue(noMessage{})
		got, ok := v.MapGet("message")
		if !ok || got.String() != "rendered form" {
			t.Fatalf("message: got %q present=%v", got.String(), ok)
		}
	})
}

type nativeFailure struct{ structured }

func (nativeFailure) BuzzErrorType() string { return `first\Failure` }

func TestCaughtNativeErrorUsesDeclaredType(t *testing.T) {
	machine := NewVM(context.Background())
	env := NewEnv()
	first := &objectDefObj{Name: "Failure", Fields: []ast.ObjField{{Name: "url"}, {Name: "message"}}}
	second := &objectDefObj{Name: "Failure"}
	env.Define(`first\Failure`, machine.allocObjectDef(first))
	env.Define(NativeTypeKey(`first\Failure`), machine.allocObjectDef(first))
	env.Define(`second\Failure`, machine.allocObjectDef(second))
	env.Define("Failure", machine.allocObjectDef(second))
	v := machine.caughtValue(env, nativeFailure{structured{msg: "failed", url: "example"}})
	f := &frame{env: env, chunk: &Chunk{Consts: []Value{StringValue(`first\Failure`), StringValue(`second\Failure`)}}}
	require.True(t, machine.buzzIsType(v, "Failure"))
	assert.True(t, machine.sameTypeDef(v, f, 1))
	assert.False(t, machine.sameTypeDef(v, f, 2))
	fields := machine.asObject(v).Fields
	require.Len(t, fields, 2)
	assert.Equal(t, "example", fields[0].String())
	assert.Equal(t, "failed", fields[1].String())
}

// invokeChunk builds `recv.name(1)` with the call on line 3 of probe.buzz.
func invokeChunk(recv Value, name string, lines bool) *Chunk {
	c := &Chunk{SourceFile: "probe.buzz"}
	if lines {
		c.Lines = []int32{}
	}
	c.CurLine = 1
	c.Emit(OpLoadConst, c.AddConst(recv), 0)
	c.CurLine = 3
	c.Emit(OpLoadConst, c.AddConst(IntValue(1)), 0)
	c.Emit(OpInvoke, c.AddConst(StringValue(name)), 1)
	c.Emit(OpReturn, 0, 0)
	return c
}

// TestUnknownMethodCarriesItsLine covers the call the checker cannot see: an
// untyped receiver whose member does not exist reached the caller as a bare
// "null is not callable".
func TestUnknownMethodCarriesItsLine(t *testing.T) {
	run := func(c *Chunk) error {
		_, err := NewVM(context.Background()).Run(c, NewEnv())
		return err
	}
	list := ListValue([]Value{IntValue(1)})

	assert.EqualError(t, run(invokeChunk(list, "push", true)), "buzz: probe.buzz:3: unknown method push on list")
	assert.EqualError(t, run(invokeChunk(StringValue("abc"), "toUpperCase", true)), "buzz: probe.buzz:3: unknown method toUpperCase on str")

	noFile := invokeChunk(list, "push", true)
	noFile.SourceFile = ""
	assert.EqualError(t, run(noFile), "buzz: line 3: unknown method push on list")
	assert.EqualError(t, run(invokeChunk(list, "push", false)), "buzz: unknown method push on list")

	// A map that STORES the name holds a value, so calling it is not a missing method.
	m := NewMap()
	m.MapSet("cb", Null)
	assert.EqualError(t, run(invokeChunk(m, "cb", true)), "buzz: null is not callable")
	assert.EqualError(t, run(invokeChunk(NewMap(), "cb", true)), "buzz: probe.buzz:3: unknown method cb on map")
}

// TestIsAndAsMatchDeclaredProtocols pins upstream's ObjObjectInstance.is: an
// object answers true for every protocol it declares, and only those.
func TestIsAndAsMatchDeclaredProtocols(t *testing.T) {
	m := NewVM(context.Background())
	a := m.allocObject(&objectInst{Def: &objectDefObj{Name: "A", Conforms: []string{"Namer", "Sizer"}}})
	b := m.allocObject(&objectInst{Def: &objectDefObj{Name: "B", Conforms: []string{"Namer"}}})

	assert.True(t, m.buzzIsType(a, "A"))
	assert.True(t, m.buzzIsType(a, "Namer"))
	assert.True(t, m.buzzIsType(a, "Sizer"))
	assert.False(t, m.buzzIsType(a, "B"))
	assert.True(t, m.buzzIsType(b, "Namer"))
	assert.False(t, m.buzzIsType(b, "Sizer"))
	assert.False(t, m.buzzIsType(Null, "Sizer"))
	assert.False(t, m.buzzIsType(NewMap(), "Sizer"))
}

// A protocol is known by the module that declared it and its name, as upstream
// interns it. Conformance is what the declaration said, never a shared name.
func TestConformsMatchesAProtocolByItsDeclaringModule(t *testing.T) {
	m := NewVM(context.Background())
	cat := m.allocObject(&objectInst{Def: &objectDefObj{Name: "Named", Conforms: []string{`cats\Named`}}})

	assert.True(t, cat.Conforms(`cats\Named`))
	assert.False(t, cat.Conforms(`dogs\Named`), "another module's protocol of the same name")
	assert.False(t, cat.Conforms("Named"), "an object named like a protocol does not conform to it")
	assert.False(t, Null.Conforms(`cats\Named`))
	assert.False(t, IntValue(1).Conforms(`cats\Named`))
	assert.False(t, NewMap().Conforms(`cats\Named`))

	// What OpIs and OpAs answer for a name the compiler resolved to a protocol.
	test := Instr{Op: OpIs, B: IsProtocolBit}
	assert.True(t, m.inhabits(cat, `cats\Named`, nil, test))
	assert.False(t, m.inhabits(cat, `dogs\Named`, nil, test))
	assert.False(t, m.inhabits(cat, "Named", nil, test), "the type's own name is not a protocol")
}
