package buzz

import (
	"context"
	"fmt"
	"testing"

	vmpackage "github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEvalReturnsValue verifies Eval surfaces the value of a trailing return,
// which the REPL relies on to print bare expressions.
func TestEvalReturnsValue(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	defer s.Close()

	v, err := s.Eval(context.Background(), "return 21 + 21")
	require.NoError(t, err, "eval")
	require.True(t, v.IsInt(), "got %v, want int 42", v)
	assert.Equal(t, int64(42), v.AsInt(), "got %v, want int 42", v)
}

// TestEvalSharesGlobals verifies definitions from one Eval are visible to the
// next, so REPL state accumulates across lines.
func TestEvalSharesGlobals(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	defer s.Close()

	require.NoError(t, s.Exec(context.Background(), "final x = 10"), "exec")
	v, err := s.Eval(context.Background(), "return x * 2")
	require.NoError(t, err, "eval")
	assert.Equal(t, int64(20), v.AsInt())
}

// TestGlobals verifies Globals reports user-defined top-level bindings.
func TestGlobals(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	defer s.Close()

	require.NoError(t, s.Exec(context.Background(), "final foo = 1\nfinal bar = 2"), "exec")
	g := s.Globals()
	assert.Equal(t, int64(1), g["foo"].AsInt(), "globals foo")
	assert.Equal(t, int64(2), g["bar"].AsInt(), "globals bar")
}

// TestStepHookLines verifies the line hook fires once per source line in order,
// proving the compiled line table and the dispatch-loop gate line up.
func TestStepHookLines(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	defer s.Close()

	var lines []int
	s.SetStepHook(vmpackage.MaskLine, func(ev vmpackage.StepEvent, f vmpackage.DebugFrame) {
		if ev == vmpackage.StepLine {
			lines = append(lines, f.Line)
		}
	})

	src := "final a = 1\n" + // line 1
		"final b = 2\n" + // line 2
		"final c = a + b\n" // line 3
	require.NoError(t, s.Exec(context.Background(), src), "exec")
	s.ClearStepHook()

	assert.Equal(t, []int{1, 2, 3}, lines)
}

// armOnCall registers a native module whose arm() installs a line hook on s,
// the way magus.pry() arms .step from inside the run it is stepping.
func armOnCall(s *Session, lines *[]string) {
	mod := vmpackage.NewMap()
	mod.MapSet("arm", vmpackage.DirectValue("probe.arm", func(context.Context, []vmpackage.Value) (vmpackage.Value, error) {
		s.SetStepHook(vmpackage.MaskLine, func(ev vmpackage.StepEvent, f vmpackage.DebugFrame) {
			if ev == vmpackage.StepLine {
				*lines = append(*lines, fmt.Sprintf("%s:%d", f.Name, f.Line))
			}
		})
		return vmpackage.Null, nil
	}))
	s.SetNativeModule("probe", mod)
}

// TestStepHookInstalledByNative verifies a hook a native installs mid-run fires
// for the lines after the native returns. That covers the caller and a function
// it calls.
func TestStepHookInstalledByNative(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	defer s.Close()
	var lines []string
	armOnCall(s, &lines)

	src := "import \"probe\";\n" + // 1
		"fun twice(n: int) > int {\n" + // 2
		"  return n * 2;\n" + // 3
		"}\n" + // 4
		"fun run() > int {\n" + // 5
		"  probe\\arm();\n" + // 6
		"  final d = twice(4);\n" + // 7
		"  return d;\n" + // 8
		"}\n" + // 9
		"final res = run();\n" // 10
	require.NoError(t, s.Exec(context.Background(), src), "exec")
	s.ClearStepHook()

	assert.Contains(t, lines, "run:7")
	assert.Contains(t, lines, "twice:3")
	assert.Contains(t, lines, "run:8")
}

// TestStepHookInstalledByMethodNative is the same through OpInvoke, the path a
// host module's function takes when it is called as a method on a value.
func TestStepHookInstalledByMethodNative(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	defer s.Close()
	var lines []string
	armOnCall(s, &lines)

	src := "import \"probe\";\n" + // 1
		"fun run() > int {\n" + // 2
		"  final p = probe;\n" + // 3
		"  p.arm();\n" + // 4
		"  final d = 4;\n" + // 5
		"  return d;\n" + // 6
		"}\n" + // 7
		"final res = run();\n" // 8
	require.NoError(t, s.Exec(context.Background(), src), "exec")
	s.ClearStepHook()

	assert.Contains(t, lines, "run:5")
	assert.Contains(t, lines, "run:6")
}

// TestStepHookDeclinesJIT verifies a chunk the JIT would take runs under the
// interpreter while a line hook is set: native code fires no line event.
func TestStepHookDeclinesJIT(t *testing.T) {
	if !vmpackage.JITAvailable() {
		t.Skip("no JIT backend on this architecture")
	}
	src := "var i = 0;\nvar sum = 0;\nwhile (i < 1000) {\n  sum = sum + i;\n  i = i + 1;\n}\nreturn sum;\n"
	prog, err := ParseEmbedded(src)
	require.NoError(t, err, "parse")
	chunk, err := CompileWith(prog, CompileOptions{DebugLines: true})
	require.NoError(t, err, "compile")
	vmpackage.SetJIT(true)
	defer vmpackage.SetJIT(false)

	vmpackage.ResetJITStats()
	_, err = vmpackage.NewVM(context.Background()).Run(chunk, vmpackage.NewEnv())
	require.NoError(t, err, "unhooked run")
	require.NotZero(t, vmpackage.JITRunCount(), "the chunk must be one the JIT takes, or the hooked run proves nothing")

	vmpackage.ResetJITStats()
	seen := map[int]bool{}
	hooked := vmpackage.NewVM(context.Background())
	hooked.SetStepHook(vmpackage.MaskLine, func(_ vmpackage.StepEvent, f vmpackage.DebugFrame) { seen[f.Line] = true })
	_, err = hooked.Run(chunk, vmpackage.NewEnv())
	require.NoError(t, err, "hooked run")
	assert.Zero(t, vmpackage.JITRunCount(), "native entries under a line hook")
	assert.True(t, seen[4] && seen[5], "the loop body's lines fired: %v", seen)
}

// TestFramesAndLocals verifies that, paused at a hook on a line inside a called
// function, Frames reports the nested stack and Locals reports the named slot.
func TestFramesAndLocals(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	defer s.Close()

	src := "fun inner(n: int) > int {\n" + // 1
		"  final doubled = n * 2\n" + // 2
		"  return doubled\n" + // 3
		"}\n" + // 4
		"final res = inner(21)\n" // 5

	var frames []vmpackage.DebugFrame
	var innerLocal vmpackage.Value
	var captured bool
	s.SetStepHook(vmpackage.MaskLine, func(ev vmpackage.StepEvent, f vmpackage.DebugFrame) {
		// Stop at line 3 (return), by which point `doubled` is assigned.
		if captured || f.Line != 3 || f.Name != "inner" {
			return
		}
		captured = true
		frames = s.Frames()
		innerLocal = s.Locals(0)["doubled"]
	})
	require.NoError(t, s.Exec(context.Background(), src), "exec")
	s.ClearStepHook()

	require.True(t, captured, "hook never fired at inner:3")
	require.GreaterOrEqual(t, len(frames), 2, "frames = %v, want at least inner + main", frames)
	assert.Equal(t, "inner", frames[0].Name, "innermost frame")
	require.True(t, innerLocal.IsInt(), "local doubled = %v, want 42", innerLocal)
	assert.Equal(t, int64(42), innerLocal.AsInt(), "local doubled = %v, want 42", innerLocal)
}

// TestDebugLinesOffByDefault verifies the one-shot compile path carries no line
// table, keeping the hot path allocation-free.
func TestDebugLinesOffByDefault(t *testing.T) {
	prog, err := ParseEmbedded("final x = 1")
	require.NoError(t, err, "parse")
	chunk, err := CompileWith(prog, CompileOptions{})
	require.NoError(t, err, "compile")
	assert.Nil(t, chunk.Lines, "expected nil line table without DebugLines")
	assert.Equal(t, 0, chunk.LineAt(0), "lineAt should be 0 without debug info")
}
