package host

import (
	"bytes"
	"context"
	"io/fs"
	"testing"
	"testing/fstest"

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

type hostSuite struct {
	suite.Suite
	program Program
	stdout  bytes.Buffer
}

func TestHostSuite(t *testing.T) { suite.Run(t, new(hostSuite)) }

func (s *hostSuite) SetupTest() {
	s.stdout.Reset()
	s.program = Program{
		App:   App{Name: "hello", BundleID: "test.example.hello", Version: "1.2.3"},
		Entry: "app",
		Sources: fstest.MapFS{
			"app.buzz":             {Data: []byte(entrySource)},
			"greet.buzz":           {Data: []byte(greetSource)},
			"domain/greeting.buzz": {Data: []byte(greetingSource)},
		},
		Natives: []NativeFunc{shout},
	}
}

func (s *hostSuite) run(args ...string) error {
	return Run(context.Background(), s.program, args, &s.stdout)
}

func (s *hostSuite) TestMainRunsWithSourcesAndNatives() {
	s.Require().NoError(s.run())

	s.Equal("hello, world! (1.2.3)\n", s.stdout.String())
}

func (s *hostSuite) TestMainReceivesTheArguments() {
	s.Require().NoError(s.run("world", "ignored"))

	s.Equal("hello, world! (1.2.3)\n", s.stdout.String())
}

func (s *hostSuite) TestANativeReadsTheAssets() {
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

func (s *hostSuite) TestWithNoAssetsOpenReportsNotExist() {
	var assets fs.FS
	s.program.Natives = append(s.program.Natives, func(app App) []buzz.Module {
		assets = app.Assets
		return nil
	})

	s.Require().NoError(s.run())

	_, err := assets.Open("motd.txt")
	s.Require().ErrorIs(err, fs.ErrNotExist)
}

func (s *hostSuite) TestAnEmptyEntryIsRefused() {
	s.program.Entry = ""

	s.Require().EqualError(s.run(), "host: the program names no entry module")
}

func (s *hostSuite) TestNilSourcesAreRefused() {
	s.program.Sources = nil

	s.Require().EqualError(s.run(), "host: the program carries no sources")
}

func (s *hostSuite) TestAnEntryMissingFromTheSourcesIsRefused() {
	s.program.Entry = "absent"

	err := s.run()

	s.Require().ErrorIs(err, fs.ErrNotExist)
	s.ErrorContains(err, `host: entry module "absent"`)
}

func (s *hostSuite) TestAnEntryWithNoMainIsRefused() {
	s.program.Sources = fstest.MapFS{"app.buzz": {Data: []byte("import \"std\";\n")}}

	s.Require().EqualError(s.run(), `host: entry module "app" declares no main`)
}

func (s *hostSuite) TestAnExternWithNoNativeFailsTheRun() {
	s.program.Natives = []NativeFunc{func(App) []buzz.Module {
		return []buzz.Module{{Name: "greet", Bind: func(sess *buzz.Session, _ buzz.ModuleEnv) error {
			sess.SetPrivateNatives("greet", map[string]vm.Value{})
			return nil
		}}}
	}}

	s.Require().ErrorContains(s.run(), `extern "GreetShout" has no native member`)
}

func (s *hostSuite) TestAFileOnDiskIsNotImportable() {
	dir := s.T().TempDir()
	s.T().Chdir(dir)
	s.program.Sources = fstest.MapFS{"app.buzz": {Data: []byte("import \"ondisk\";\nfun main(args: [str]) > void {}\n")}}
	s.Require().NoError(writeFile(dir, "ondisk.buzz", "export fun f() > void {}\n"))

	s.Require().ErrorContains(s.run(), `import "ondisk"`)
}

func (s *hostSuite) TestARaisingMainFailsTheRun() {
	s.program.Sources = fstest.MapFS{"app.buzz": {Data: []byte("fun main(args: [str]) > void !> str {\n    throw \"no shop\";\n}\n")}}

	s.Require().ErrorContains(s.run(), "no shop")
}

func (s *hostSuite) TestASecondRunLoadsTheStoredEntryChunk() {
	store := &countingStore{blobs: map[string][]byte{}}
	s.Require().NoError(run(context.Background(), s.program, entrySource, nil, &s.stdout, store))
	s.Require().Positive(store.stored)
	s.Require().Zero(store.hits)
	stored := store.stored
	s.stdout.Reset()

	s.Require().NoError(run(context.Background(), s.program, entrySource, nil, &s.stdout, store))

	s.Equal("hello, world! (1.2.3)\n", s.stdout.String())
	s.Positive(store.hits)
	s.Equal(stored, store.stored)
}

func (s *hostSuite) TestTheBytecodeCacheNeedsABundleIDAndAVersion() {
	s.program.BytecodeCache = true
	s.program.Version = ""

	s.Require().EqualError(s.run(), "host: the bytecode cache needs a bundle id and a version")
}

func (s *hostSuite) TestTheBytecodeCacheWritesUnderTheUsersCacheDirectory() {
	cache := s.T().TempDir()
	s.T().Setenv("HOME", cache)
	s.T().Setenv("XDG_CACHE_HOME", cache)
	s.program.BytecodeCache = true

	s.Require().NoError(s.run())

	dir, err := bytecodeDir(s.program.App)
	s.Require().NoError(err)
	s.Contains(dir, cache)
	s.Contains(dir, "test.example.hello")
	s.Contains(dir, "1.2.3")
	entries, err := fs.ReadDir(dirFS(dir), ".")
	s.Require().NoError(err)
	s.NotEmpty(entries)
}
