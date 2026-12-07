package bindings

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egladman/magus/internal/interp"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/testkit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const pryScript = `import "std";
import "magus";

fun add(a: int, b: int) > int {
    final sum = a + b;
    return sum;
}

fun main(args: [str]) > void !> any {
    final x = 1;
    magus\pry();
    final y = add(x, b: 2);
    std\print("y={y}");
    std\print("done");
}
`

// typedLines hands a reader one line per Read, as a terminal does. Each pry
// prompt opens its own scanner, and a scanner over a plain reader would take
// every later prompt's commands with the first.
type typedLines struct{ rest string }

func (l *typedLines) Read(p []byte) (int, error) {
	if l.rest == "" {
		return 0, io.EOF
	}
	line, rest, _ := strings.Cut(l.rest, "\n")
	n := copy(p, line+"\n")
	l.rest = rest
	return n, nil
}

// runPryScript runs pryScript as `magus buzz <file>` does, with commands typed
// at each pry prompt. It returns the script's path and what pry printed.
func runPryScript(t *testing.T, commands string) (path, out string) {
	t.Helper()
	testkit.Isolate(t)
	var printed strings.Builder
	typed := &typedLines{rest: commands}
	was := pryStreams
	pryStreams = func() interp.ReplOptions {
		return interp.ReplOptions{Stdin: typed, Stdout: &printed, Stderr: io.Discard}
	}
	t.Cleanup(func() { pryStreams = was })

	dir := t.TempDir()
	path = filepath.Join(dir, "app.buzz")
	require.NoError(t, os.WriteFile(path, []byte(pryScript), 0o644))
	runner := &interp.ScriptRunner{
		Open:    func(context.Context, string) (*interp.ScriptWorkspace, error) { return nil, nil },
		Adopted: func(context.Context) bool { return false },
		Quiet:   true,
		Host: interp.ScriptHost{
			RegisterModules: func(ctx context.Context, sess *buzz.Session, _ io.Writer) {
				RegisterModules(ctx, sess, WithScriptOutput(io.Discard))
			},
			RegisterSpellDecls:     RegisterSpellDecls,
			RegisterMagusNamespace: RegisterMagusNamespace,
			DeclareMagusTypes:      DeclareMagusTypes,
			RegisterSpellImports:   func(sess *buzz.Session) { RegisterSpellImports(sess, nil) },
		},
	}
	require.NoError(t, runner.Run(t.Context(), dir, interp.ScriptOptions{}, "", []string{path}, nil, false))
	return filepath.ToSlash(path), printed.String()
}

// pryStops lists where each pry banner in out says the run stopped.
func pryStops(out string) []string {
	var stops []string
	for line := range strings.SplitSeq(out, "\n") {
		if _, at, ok := strings.Cut(line, "*** magus.pry at "); ok {
			stops = append(stops, at)
		}
	}
	return stops
}

func TestPryStepStopsAtEachLine(t *testing.T) {
	path, out := runPryScript(t, ".step\n.step\n.finish\n.continue\n")
	assert.Equal(t, []string{
		path + ":11 in main",
		path + ":12 in main",
		path + ":5 in add",
		path + ":12 in main",
	}, pryStops(out), out)
}

func TestPryNextStepsOverACall(t *testing.T) {
	path, out := runPryScript(t, ".next\n.next\n.next\n.continue\n")
	assert.Equal(t, []string{
		path + ":11 in main",
		path + ":12 in main",
		path + ":13 in main",
		path + ":14 in main",
	}, pryStops(out), out)
}

func TestPryWhereamiPrintsTheSource(t *testing.T) {
	path, out := runPryScript(t, ".whereami\n.continue\n")
	assert.Contains(t, out, fmt.Sprintf("From: %s:11 in main", path))
	assert.Contains(t, out, `  11:     magus\pry();`)
	assert.NotContains(t, out, "cannot read source")
	assert.Equal(t, []string{path + ":11 in main"}, pryStops(out), out)
}
