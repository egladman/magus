package buzzgen

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing/fstest"
	"time"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	bentfuzzy "github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/bent/fuzzy"
	bentgapbuffer "github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/bent/gapbuffer"
	bentledger "github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/bent/ledger"
	bentlines "github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/bent/lines"
	bentpiecetable "github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/bent/piecetable"
	benttokenizer "github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/bent/tokenizer"
	"github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/natural/fuzzy"
	"github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/natural/gapbuffer"
	"github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/natural/ledger"
	"github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/natural/lines"
	"github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/natural/piecetable"
	"github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/natural/replace"
	"github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/natural/search"
	"github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/natural/tokenizer"
	buzzstd "github.com/egladman/magus/libs/gopherbuzz/std"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// generated holds what buzzgen wrote: one module per workload package, and
// the support module they import.
//
//go:embed workloads gen/buzzgen.buzz
var generated embed.FS

const sourceExt = ".buzz"

// variant is one Go package of a workload and the module buzzgen wrote for it.
type variant struct {
	// module is the import path of the generated module.
	module string
	// prepare builds the input and returns the run over it.
	prepare func() func() int
}

// workload is one program measured in Go and in Buzz. natural is the Go a
// programmer would write. bent is the same program inside what buzzgen
// lowers, and is nil when natural needs no bending.
type workload struct {
	name    string
	want    int
	natural variant
	bent    *variant
}

func native[T any](prepare func() *T, run func(*T) int) func() func() int {
	return func() func() int {
		in := prepare()
		return func() int { return run(in) }
	}
}

const (
	naturalRoot = "benchmarks/buzzgen/workloads/natural/"
	bentRoot    = "benchmarks/buzzgen/workloads/bent/"
)

var workloads = []workload{
	{
		name:    "Ledger",
		want:    wantLedger,
		natural: variant{naturalRoot + "ledger/gen/ledger", native(ledger.Prepare, ledger.Run)},
		bent:    &variant{bentRoot + "ledger/gen/ledger", native(bentledger.Prepare, bentledger.Run)},
	},
	{
		name:    "GapBuffer",
		want:    wantGapBuffer,
		natural: variant{naturalRoot + "gapbuffer/gen/gapbuffer", native(gapbuffer.Prepare, gapbuffer.Run)},
		bent:    &variant{bentRoot + "gapbuffer/gen/gapbuffer", native(bentgapbuffer.Prepare, bentgapbuffer.Run)},
	},
	{
		name:    "PieceTable",
		want:    wantPieceTable,
		natural: variant{naturalRoot + "piecetable/gen/piecetable", native(piecetable.Prepare, piecetable.Run)},
		bent:    &variant{bentRoot + "piecetable/gen/piecetable", native(bentpiecetable.Prepare, bentpiecetable.Run)},
	},
	{
		name:    "Lines",
		want:    wantLines,
		natural: variant{naturalRoot + "lines/gen/lines", native(lines.Prepare, lines.Run)},
		bent:    &variant{bentRoot + "lines/gen/lines", native(bentlines.Prepare, bentlines.Run)},
	},
	{
		name:    "Fuzzy",
		want:    wantFuzzy,
		natural: variant{naturalRoot + "fuzzy/gen/fuzzy", native(fuzzy.Prepare, fuzzy.Run)},
		bent:    &variant{bentRoot + "fuzzy/gen/fuzzy", native(bentfuzzy.Prepare, bentfuzzy.Run)},
	},
	{
		name:    "Replace",
		want:    wantReplace,
		natural: variant{naturalRoot + "replace/gen/replace", native(replace.Prepare, replace.Run)},
	},
	{
		name:    "Search",
		want:    wantSearch,
		natural: variant{naturalRoot + "search/gen/search", native(search.Prepare, search.Run)},
	},
	{
		name:    "Tokenizer",
		want:    wantTokenizer,
		natural: variant{naturalRoot + "tokenizer/gen/tokenizer", native(tokenizer.Prepare, tokenizer.Run)},
		bent:    &variant{bentRoot + "tokenizer/gen/tokenizer", native(benttokenizer.Prepare, benttokenizer.Run)},
	},
}

// moduleName is the import path of the module embedded at path.
// Generated imports name a workload module from the module root.
func moduleName(path string) string {
	if strings.HasPrefix(path, "workloads/") {
		return "benchmarks/buzzgen/" + path
	}
	return path
}

// sources maps each generated module's import path to its source.
func sources() (map[string]string, error) {
	found := map[string]string{}
	err := fs.WalkDir(generated, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, sourceExt) {
			return err
		}
		src, err := fs.ReadFile(generated, path)
		if err != nil {
			return err
		}
		found[moduleName(strings.TrimSuffix(path, sourceExt))] = string(src)
		return nil
	})
	return found, err
}

// lowered reports whether buzzgen wrote v's Run. A refusal anywhere under Run
// leaves it out of the module.
func (v variant) lowered(sources map[string]string) bool {
	return strings.Contains(sources[v.module], "export fun Run(")
}

// variants lists natural, then bent when there is one.
func (w workload) variants() []variant {
	if w.bent == nil {
		return []variant{w.natural}
	}
	return []variant{w.natural, *w.bent}
}

// precompiled returns the variant the Buzz side runs and its chunks, written
// under dir. That is natural once buzzgen lowers it and it precompiles, and
// bent until then.
func (w workload) precompiled(ctx context.Context, sources map[string]string, dir string) (variant, fs.FS, error) {
	var stopped []error
	for i, v := range w.variants() {
		if !v.lowered(sources) {
			stopped = append(stopped, fmt.Errorf("%s: buzzgen did not lower Run; see gen/refusals.jsonl", v.module))
			continue
		}
		chunks, err := precompile(ctx, v, sources, filepath.Join(dir, fmt.Sprint(i)))
		if err != nil {
			stopped = append(stopped, fmt.Errorf("%s: %w", v.module, err))
			continue
		}
		return v, chunks, nil
	}
	return variant{}, nil, errors.Join(stopped...)
}

// entry is the program a session runs: it prepares the input once, as it
// loads, and leaves run to be called.
func (v variant) entry() string {
	return fmt.Sprintf("import %q as w;\n\nfinal input = w\\Prepare();\n\nfun run() > int {\n    return w\\Run(input!);\n}\n", v.module)
}

// loadEntry imports v's module and does nothing with it, so a session that
// runs it pays for loading alone.
func (v variant) loadEntry() string {
	return fmt.Sprintf("import %q as w;\n", v.module)
}

// compiles counts what a session parsed, checked or compiled.
type compiles struct {
	phases int
}

func (c *compiles) Phase(buzz.CompilePhase, time.Duration, error) { c.phases++ }

func (c *compiles) Import(string, buzz.ImportOutcome, time.Duration, error) {}

// instance is a session that has loaded an entry, ready for run.
type instance struct {
	sess *buzz.Session
	run  vm.Value
}

// newSession registers the generated modules the way a packaged app's
// launcher registers its sources: by import path, with no file on disk.
func newSession(ctx context.Context, sources map[string]string, store buzz.BytecodeStore) (*buzz.Session, error) {
	sess := buzz.NewSession(ctx, buzz.WithoutFileImports())
	if err := sess.Provide(buzz.ModuleEnv{Ctx: ctx, Out: io.Discard}, buzzstd.Modules...); err != nil {
		return nil, errors.Join(err, sess.Close())
	}
	for path, src := range sources {
		sess.SetModuleDecls(path, src)
	}
	if store != nil {
		sess.SetBytecodeStore(store)
	}
	sess.SetSourceFile("entry" + sourceExt)
	return sess, nil
}

// load runs entry in a new session. A nil store compiles every source.
func load(ctx context.Context, entry string, sources map[string]string, store buzz.BytecodeStore, observe buzz.CompileObserver) (*buzz.Session, error) {
	sess, err := newSession(ctx, sources, store)
	if err != nil {
		return nil, err
	}
	sess.AddCompileObserver(observe)
	if err := sess.Exec(ctx, entry); err != nil {
		return nil, errors.Join(err, sess.Close())
	}
	return sess, nil
}

// start loads v's entry, which prepares the input, and finds its run.
func start(ctx context.Context, v variant, sources map[string]string, store buzz.BytecodeStore, observe buzz.CompileObserver) (*instance, error) {
	sess, err := load(ctx, v.entry(), sources, store, observe)
	if err != nil {
		return nil, err
	}
	run := sess.GetGlobal("run")
	if !run.IsFun() {
		return nil, errors.Join(errors.New("the entry declares no run"), sess.Close())
	}
	return &instance{sess: sess, run: run}, nil
}

func (i *instance) call(ctx context.Context) (int, error) {
	got, err := i.sess.CallValue(ctx, i.run, nil)
	if err != nil {
		return 0, err
	}
	if !got.IsInt() {
		return 0, fmt.Errorf("run returned %s, not an int", got.String())
	}
	return int(got.AsInt()), nil
}

func (i *instance) close() error { return i.sess.Close() }

// precompile compiles v's two entries and every module they import into dir.
// It returns the chunks held in memory, as a packaged app embeds them.
func precompile(ctx context.Context, v variant, sources map[string]string, dir string) (fs.FS, error) {
	store, err := buzz.CreatePrecompiledDir(dir)
	if err != nil {
		return nil, err
	}
	for _, entry := range []string{v.entry(), v.loadEntry()} {
		sess, err := newSession(ctx, sources, store)
		if err != nil {
			return nil, err
		}
		if err := errors.Join(sess.Precompile(ctx, entry), sess.Close()); err != nil {
			return nil, err
		}
	}
	chunks := fstest.MapFS{}
	onDisk := os.DirFS(dir)
	err = fs.WalkDir(onDisk, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(onDisk, path)
		if err != nil {
			return err
		}
		chunks[path] = &fstest.MapFile{Data: data}
		return nil
	})
	return chunks, err
}
