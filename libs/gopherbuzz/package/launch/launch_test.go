package launch

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/stretchr/testify/suite"
)

const entrySource = `import "std";
import "greet";
import "domain/greeting";

fun main(args: [str]) > void {
    std\print(greet\hello(greeting\subject(args)));
}
`

const greetSource = `namespace greet;
extern fun GreetShout(text: str) > str;
export fun hello(name: str) > str { return GreetShout("hello, {name}"); }
`

const greetingSource = `namespace greeting;
export fun subject(args: [str]) > str {
    if (args.len() > 0) {
        return args[0];
    }
    return "world";
}
`

func writeFile(dir, name, content string) error {
	return os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600)
}

// shout is the native greet's private extern binds to. It appends the app's
// version so a test can see the App a NativeFunc was handed.
func shout(app App) []buzz.Module {
	return []buzz.Module{{
		Name: "greet",
		Bind: func(s *buzz.Session, _ buzz.ModuleEnv) error {
			s.SetPrivateNatives("greet", map[string]vm.Value{
				"GreetShout": vm.DirectValue("greet.GreetShout", func(_ context.Context, args []vm.Value) (vm.Value, error) {
					return vm.StringValue(args[0].AsString() + "! (" + app.Version + ")"), nil
				}),
			})
			return nil
		},
	}}
}

// countingStore records how the session used it.
type countingStore struct {
	blobs  map[string][]byte
	hits   int
	stored int
}

func (c *countingStore) Load(key string) ([]byte, error) {
	blob, ok := c.blobs[key]
	if !ok {
		return nil, fs.ErrNotExist
	}
	c.hits++
	return blob, nil
}

func (c *countingStore) Store(key string, blob []byte) error {
	c.blobs[key] = blob
	c.stored++
	return nil
}

// fixture is the example program and what a run of it wrote.
type fixture struct {
	suite.Suite
	program Program
	stdout  bytes.Buffer
	log     bytes.Buffer
}

type launchSuite struct{ fixture }

func TestLaunchSuite(t *testing.T) { suite.Run(t, new(launchSuite)) }

func (s *fixture) SetupTest() {
	s.stdout.Reset()
	s.log.Reset()
	s.program = Program{
		App:   App{Name: "hello", BundleID: "test.example.hello", Version: "1.2.3"},
		Entry: "app",
		Sources: fstest.MapFS{
			"app.buzz":             {Data: []byte(entrySource)},
			"greet.buzz":           {Data: []byte(greetSource)},
			"domain/greeting.buzz": {Data: []byte(greetingSource)},
		},
		Natives: []NativeFunc{shout},
		Log:     &s.log,
	}
}

func (s *fixture) run(args ...string) error {
	return Run(context.Background(), s.program, args, &s.stdout)
}

func (s *launchSuite) TestMainRunsWithSourcesAndNatives() {
	s.Require().NoError(s.run())

	s.Equal("hello, world! (1.2.3)\n", s.stdout.String())
}

func (s *launchSuite) TestMainReceivesTheArguments() {
	s.Require().NoError(s.run("world", "ignored"))

	s.Equal("hello, world! (1.2.3)\n", s.stdout.String())
}

func (s *launchSuite) TestANativeReadsTheAssets() {
	s.program.Assets = fstest.MapFS{"motd.txt": {Data: []byte("from an asset")}}
	s.program.Natives = []NativeFunc{func(app App) []buzz.Module {
		return []buzz.Module{{Name: "greet", Bind: func(sess *buzz.Session, _ buzz.ModuleEnv) error {
			sess.SetPrivateNatives("greet", map[string]vm.Value{
				"GreetShout": vm.DirectValue("greet.GreetShout", func(context.Context, []vm.Value) (vm.Value, error) {
					data, err := fs.ReadFile(app.Assets, "motd.txt")
					return vm.StringValue(string(data)), err
				}),
			})
			return nil
		}}}
	}}

	s.Require().NoError(s.run())

	s.Equal("from an asset\n", s.stdout.String())
}

func (s *launchSuite) TestWithNoAssetsOpenReportsNotExist() {
	var assets fs.FS
	s.program.Natives = append(s.program.Natives, func(app App) []buzz.Module {
		assets = app.Assets
		return nil
	})

	s.Require().NoError(s.run())

	_, err := assets.Open("motd.txt")
	s.Require().ErrorIs(err, fs.ErrNotExist)
}

func (s *launchSuite) TestAnEmptyEntryIsRefused() {
	s.program.Entry = ""

	s.Require().EqualError(s.run(), "launch: the program names no entry module")
}

func (s *launchSuite) TestNilSourcesAreRefused() {
	s.program.Sources = nil

	s.Require().EqualError(s.run(), "launch: the program carries no sources")
}

func (s *launchSuite) TestAnEntryMissingFromTheSourcesIsRefused() {
	s.program.Entry = "absent"

	err := s.run()

	s.Require().ErrorIs(err, fs.ErrNotExist)
	s.ErrorContains(err, `launch: entry module "absent"`)
}

func (s *launchSuite) TestAnEntryWithNoMainIsRefused() {
	s.program.Sources = fstest.MapFS{"app.buzz": {Data: []byte("import \"std\";\n")}}

	s.Require().EqualError(s.run(), `launch: entry module "app" declares no main`)
}

func (s *launchSuite) TestAnExternWithNoNativeFailsTheRun() {
	s.program.Natives = []NativeFunc{func(App) []buzz.Module {
		return []buzz.Module{{Name: "greet", Bind: func(sess *buzz.Session, _ buzz.ModuleEnv) error {
			sess.SetPrivateNatives("greet", map[string]vm.Value{})
			return nil
		}}}
	}}

	s.Require().ErrorContains(s.run(), `extern "GreetShout" has no native member`)
}

func (s *launchSuite) TestAFileOnDiskIsNotImportable() {
	dir := s.T().TempDir()
	s.T().Chdir(dir)
	s.program.Sources = fstest.MapFS{"app.buzz": {Data: []byte("import \"ondisk\";\nfun main(args: [str]) > void {}\n")}}
	s.Require().NoError(writeFile(dir, "ondisk.buzz", "export fun f() > void {}\n"))

	s.Require().ErrorContains(s.run(), `import "ondisk"`)
}

func (s *launchSuite) TestARaisingMainFailsTheRun() {
	s.program.Sources = fstest.MapFS{"app.buzz": {Data: []byte("fun main(args: [str]) > void !> str {\n    throw \"no shop\";\n}\n")}}

	s.Require().ErrorContains(s.run(), "no shop")
}

func (s *launchSuite) TestASecondRunLoadsTheStoredEntryChunk() {
	store := &countingStore{blobs: map[string][]byte{}}
	s.Require().NoError(run(context.Background(), s.program, entrySource, nil, &s.stdout, store, nil))
	s.Require().Positive(store.stored)
	s.Require().Zero(store.hits)
	stored := store.stored
	s.stdout.Reset()

	s.Require().NoError(run(context.Background(), s.program, entrySource, nil, &s.stdout, store, nil))

	s.Equal("hello, world! (1.2.3)\n", s.stdout.String())
	s.Positive(store.hits)
	s.Equal(stored, store.stored)
}

// phaseCounter counts the type-checks and compiles a session ran.
type phaseCounter struct{ checks, compiles int }

func (c *phaseCounter) Phase(phase buzz.CompilePhase, _ time.Duration, _ error) {
	switch phase {
	case buzz.PhaseCheck:
		c.checks++
	case buzz.PhaseCompile:
		c.compiles++
	case buzz.PhaseParse:
	}
}

func (c *phaseCounter) Import(string, buzz.ImportOutcome, time.Duration, error) {}

// precompiledSuite runs a program whose top level calls a native, from the
// chunks Precompile wrote for it.
type precompiledSuite struct {
	fixture
	dir string
	// shouts counts the calls of greet's native.
	shouts int
}

func TestPrecompiledSuite(t *testing.T) { suite.Run(t, new(precompiledSuite)) }

const eagerGreetSource = `namespace greet;
extern fun GreetShout(text: str) > str;
final loaded: str = GreetShout("loaded");
export fun hello(name: str) > str { return GreetShout("hello, {name}"); }
`

func (s *precompiledSuite) SetupTest() {
	s.fixture.SetupTest()
	s.shouts = 0
	s.dir = s.T().TempDir()
	s.program.Sources = fstest.MapFS{
		"app.buzz":             {Data: []byte(entrySource)},
		"greet.buzz":           {Data: []byte(eagerGreetSource)},
		"domain/greeting.buzz": {Data: []byte(greetingSource)},
	}
	s.program.Natives = []NativeFunc{func(app App) []buzz.Module {
		return []buzz.Module{{Name: "greet", Bind: func(sess *buzz.Session, _ buzz.ModuleEnv) error {
			sess.SetPrivateNatives("greet", map[string]vm.Value{
				"GreetShout": vm.DirectValue("greet.GreetShout", func(_ context.Context, args []vm.Value) (vm.Value, error) {
					s.shouts++
					return vm.StringValue(args[0].AsString() + "! (" + app.Version + ")"), nil
				}),
			})
			return nil
		}}}
	}}
	s.Require().NoError(Precompile(context.Background(), s.program, s.dir))
	s.program.Bytecode = os.DirFS(s.dir)
}

// chunks lists the chunk files Precompile wrote.
func (s *precompiledSuite) chunks() []string {
	entries, err := os.ReadDir(s.dir)
	s.Require().NoError(err)
	var names []string
	for _, e := range entries {
		if e.Name() != sourcesFile && e.Name() != "FORMAT" {
			names = append(names, e.Name())
		}
	}
	return names
}

func (s *precompiledSuite) TestPrecompileCallsNoNativeAndPrintsNothing() {
	s.Zero(s.shouts)
	s.Empty(s.stdout.String())
	s.Len(s.chunks(), 3)
}

func (s *precompiledSuite) TestTheChunksServeEverySourceSoALaunchCompilesNothing() {
	store, err := openBytecode(s.program)
	s.Require().NoError(err)
	counter := &phaseCounter{}

	err = run(context.Background(), s.program, entrySource, nil, &s.stdout, store, counter)

	s.Require().NoError(err)
	s.Equal("hello, world! (1.2.3)\n", s.stdout.String())
	s.Equal(phaseCounter{}, *counter)
	s.Equal(2, s.shouts)
	s.Empty(s.log.String())
}

func (s *precompiledSuite) TestRunReadsTheChunksAndLogsNothing() {
	s.Require().NoError(s.run("you"))

	s.Equal("hello, you! (1.2.3)\n", s.stdout.String())
	s.Empty(s.log.String())
}

func (s *precompiledSuite) TestChunksOfAnotherBytecodeFormatAreUnusedAndTheLogSaysSo() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, "FORMAT"), []byte("gopherbuzz bytecode 1 record 1\n"), 0o600))

	s.Require().NoError(s.run())

	s.Equal("hello, world! (1.2.3)\n", s.stdout.String())
	s.Contains(s.log.String(), "hello: precompiled chunks unused, compiling every source: ")
	s.Contains(s.log.String(), "another bytecode format")
}

func (s *precompiledSuite) TestChunksOfOtherSourcesAreUnusedAndTheLogSaysSo() {
	changed := `namespace greeting;
export fun subject(args: [str]) > str { return "moon"; }
`
	s.program.Sources.(fstest.MapFS)["domain/greeting.buzz"] = &fstest.MapFile{Data: []byte(changed)}

	s.Require().NoError(s.run())

	s.Equal("hello, moon! (1.2.3)\n", s.stdout.String())
	s.Equal("hello: precompiled chunks unused, compiling every source: launch: the chunks were compiled from other sources\n", s.log.String())
}

func (s *precompiledSuite) TestASourceAddedSinceThePrecompileLeavesTheChunksUnused() {
	s.program.Sources.(fstest.MapFS)["extra.buzz"] = &fstest.MapFile{Data: []byte("namespace extra;\n")}

	s.Require().NoError(s.run())

	s.Contains(s.log.String(), "compiled from other sources")
}

func (s *precompiledSuite) TestAMissingChunkIsLoggedAndItsSourceCompiled() {
	for _, name := range s.chunks() {
		s.Require().NoError(os.Remove(filepath.Join(s.dir, name)))
	}

	s.Require().NoError(s.run())

	s.Equal("hello, world! (1.2.3)\n", s.stdout.String())
	s.Contains(s.log.String(), "hello: precompiled chunk ")
	s.Contains(s.log.String(), " unused, compiling its source: ")
}

func (s *precompiledSuite) TestChunksWithNoSourcesDigestAreUnused() {
	s.Require().NoError(os.Remove(filepath.Join(s.dir, sourcesFile)))

	s.Require().NoError(s.run())

	s.Contains(s.log.String(), "precompiled chunks unused, compiling every source: launch: precompiled chunks: ")
}

type precompileRefusalSuite struct{ fixture }

func TestPrecompileRefusalSuite(t *testing.T) { suite.Run(t, new(precompileRefusalSuite)) }

func (s *precompileRefusalSuite) TestASourceThatDoesNotTypeCheckIsAnError() {
	broken := `namespace greeting;
export fun subject(args: [str]) > str { return 1; }
`
	s.program.Sources.(fstest.MapFS)["domain/greeting.buzz"] = &fstest.MapFile{Data: []byte(broken)}

	err := Precompile(context.Background(), s.program, s.T().TempDir())

	s.Require().ErrorContains(err, `import "domain/greeting"`)
}

func (s *precompileRefusalSuite) TestAnExternWithNoNativeIsAnError() {
	s.program.Natives = []NativeFunc{func(App) []buzz.Module {
		return []buzz.Module{{Name: "greet", Bind: func(sess *buzz.Session, _ buzz.ModuleEnv) error {
			sess.SetPrivateNatives("greet", map[string]vm.Value{})
			return nil
		}}}
	}}

	err := Precompile(context.Background(), s.program, s.T().TempDir())

	s.Require().ErrorContains(err, `extern "GreetShout" has no native member`)
}

func (s *precompileRefusalSuite) TestAnEmptyEntryIsRefused() {
	s.program.Entry = ""

	err := Precompile(context.Background(), s.program, s.T().TempDir())

	s.Require().EqualError(err, "launch: the program names no entry module")
}
