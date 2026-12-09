package buzz

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	vmpackage "github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/stretchr/testify/suite"
)

const precompileLib = `report("lib ran");
export object Point { x: int }
export fun twice(n: int) > int { return n * 2; }
`

const precompileEntry = `import "lib";
report("entry ran");
final p = lib\Point{ x = 2 };
report(lib\twice(p.x));
`

// precompileFixture builds sessions over one program and records what they did.
type precompileFixture struct {
	suite.Suite
	// reported holds each value a program passed to the native report.
	reported []string
	compiles *compileCounter
}

func (s *precompileFixture) SetupTest() {
	s.reported = nil
	s.compiles = &compileCounter{}
}

type precompileSuite struct {
	precompileFixture
	store *memBytecodeStore
}

func TestPrecompileSuite(t *testing.T) { suite.Run(t, new(precompileSuite)) }

func (s *precompileSuite) SetupTest() {
	s.precompileFixture.SetupTest()
	s.store = &memBytecodeStore{}
}

// session is a session on store that imports lib and counts its compiles.
func (s *precompileFixture) session(store BytecodeStore, lib string) *Session {
	sess := NewSession(context.Background(), WithEmbedded(), WithoutFileImports())
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls("lib", lib)
	sess.SetGlobal("report", vmpackage.DirectValue("report", func(_ context.Context, args []vmpackage.Value) (vmpackage.Value, error) {
		for _, a := range args {
			s.reported = append(s.reported, a.String())
		}
		return vmpackage.Null, nil
	}))
	sess.SetCompileObserver(s.compiles)
	if store != nil {
		sess.SetBytecodeStore(store)
	}
	return sess
}

func (s *precompileFixture) precompile(store BytecodeStore) {
	s.Require().NoError(s.session(store, precompileLib).Precompile(context.Background(), precompileEntry))
	s.compiles.n = 0
}

func (s *precompileSuite) TestPrecompileRunsNoTopLevelStatementAndCallsNoNative() {
	err := s.session(s.store, precompileLib).Precompile(context.Background(), precompileEntry)

	s.Require().NoError(err)
	s.Empty(s.reported)
	s.Len(s.store.blobs, 2)
	s.Equal(2, s.compiles.n)
}

func (s *precompileSuite) TestARunFindsEveryPrecompiledChunk() {
	s.precompile(s.store)

	err := s.session(s.store, precompileLib).Exec(context.Background(), precompileEntry)

	s.Require().NoError(err)
	s.Equal([]string{"lib ran", "entry ran", "4"}, s.reported)
	s.Zero(s.compiles.n)
}

func (s *precompileSuite) TestAnAliasedImportPrecompilesAndRunsFromItsChunks() {
	entry := "import \"lib\" as l;\nfinal p = l\\Point{ x = 3 };\nreport(l\\twice(p.x));\n"
	s.Require().NoError(s.session(s.store, precompileLib).Precompile(context.Background(), entry))
	s.Require().Empty(s.reported)
	s.compiles.n = 0

	s.Require().NoError(s.session(s.store, precompileLib).Exec(context.Background(), entry))

	s.Equal([]string{"lib ran", "6"}, s.reported)
	s.Zero(s.compiles.n)
}

func (s *precompileSuite) TestASelectiveImportPrecompilesAndRunsFromItsChunks() {
	entry := "import twice, Point from \"lib\";\nfinal p = Point{ x = 4 };\nreport(twice(p.x));\n"
	s.Require().NoError(s.session(s.store, precompileLib).Precompile(context.Background(), entry))
	s.Require().Empty(s.reported)
	s.compiles.n = 0

	s.Require().NoError(s.session(s.store, precompileLib).Exec(context.Background(), entry))

	s.Equal([]string{"lib ran", "8"}, s.reported)
	s.Zero(s.compiles.n)
}

func (s *precompileSuite) TestPrecompileReportsATypeError() {
	err := s.session(s.store, precompileLib).Precompile(context.Background(), "import \"lib\";\nfinal n: int = lib\\twice(\"two\");\n")

	s.Require().Error(err)
	s.Empty(s.reported)
}

func (s *precompileSuite) TestPrecompileReportsAnImportThatDoesNotCompile() {
	err := s.session(s.store, "export fun broken() > int { return \"no\"; }\n").Precompile(context.Background(), precompileEntry)

	s.Require().ErrorContains(err, `import "lib"`)
}

func (s *precompileSuite) TestExecAfterPrecompileIsRefused() {
	sess := s.session(s.store, precompileLib)
	s.Require().NoError(sess.Precompile(context.Background(), precompileEntry))

	err := sess.Exec(context.Background(), precompileEntry)

	s.Require().EqualError(err, "buzz: this session precompiled; run the program in a new session")
	s.Empty(s.reported)
}

func (s *precompileSuite) TestPrecompileNeedsAStore() {
	err := s.session(nil, precompileLib).Precompile(context.Background(), precompileEntry)

	s.Require().EqualError(err, "buzz: precompile: the session has no bytecode store")
}

type precompiledStoreSuite struct {
	precompileFixture
	dir    string
	missed []string
}

func TestPrecompiledStoreSuite(t *testing.T) { suite.Run(t, new(precompiledStoreSuite)) }

func (s *precompiledStoreSuite) SetupTest() {
	s.precompileFixture.SetupTest()
	s.dir = s.T().TempDir()
	s.missed = nil
	store, err := CreatePrecompiledDir(s.dir)
	s.Require().NoError(err)
	s.precompile(store)
}

func (s *precompiledStoreSuite) open() (*PrecompiledStore, error) {
	return OpenPrecompiledStore(os.DirFS(s.dir), func(key string, _ error) { s.missed = append(s.missed, key) })
}

func (s *precompiledStoreSuite) TestARunOverTheDirectoryCompilesNothing() {
	store, err := s.open()
	s.Require().NoError(err)

	s.Require().NoError(s.session(store, precompileLib).Exec(context.Background(), precompileEntry))

	s.Equal([]string{"lib ran", "entry ran", "4"}, s.reported)
	s.Zero(s.compiles.n)
	s.Empty(s.missed)
}

func (s *precompiledStoreSuite) TestChunksOfAnotherFormatAreRefused() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, precompiledFormatFile), []byte("gopherbuzz bytecode 1 record 1\n"), 0o600))

	_, err := s.open()

	s.Require().ErrorIs(err, ErrBytecodeFormat)
	s.ErrorContains(err, `they are "gopherbuzz bytecode 1 record 1"`)
}

func (s *precompiledStoreSuite) TestADirectoryWithNoFormatIsRefused() {
	s.Require().NoError(os.Remove(filepath.Join(s.dir, precompiledFormatFile)))

	_, err := s.open()

	s.Require().ErrorIs(err, os.ErrNotExist)
}

func (s *precompiledStoreSuite) TestAChangedSourceIsReportedAndCompiled() {
	store, err := s.open()
	s.Require().NoError(err)
	changed := precompileLib + "report(\"changed\");\n"

	s.Require().NoError(s.session(store, changed).Exec(context.Background(), precompileEntry))

	s.Equal([]string{"lib ran", "changed", "entry ran", "4"}, s.reported)
	s.Len(s.missed, 1)
	s.Equal(1, s.compiles.n)
}

func (s *precompiledStoreSuite) TestAChunkThatDoesNotDecodeIsReportedAndCompiled() {
	entries, err := os.ReadDir(s.dir)
	s.Require().NoError(err)
	for _, e := range entries {
		if e.Name() != precompiledFormatFile {
			s.Require().NoError(os.WriteFile(filepath.Join(s.dir, e.Name()), []byte("not a chunk"), 0o600))
		}
	}
	store, err := s.open()
	s.Require().NoError(err)

	s.Require().NoError(s.session(store, precompileLib).Exec(context.Background(), precompileEntry))

	s.Equal([]string{"lib ran", "entry ran", "4"}, s.reported)
	s.Len(s.missed, 2)
	s.Equal(2, s.compiles.n)
}

func (s *precompiledStoreSuite) TestASourceMarkedUncompiledIsNotReported() {
	store, err := s.open()
	s.Require().NoError(err)
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, "marked"), uncompiledChunk, 0o600))

	_, err = store.Load("marked")

	s.Require().ErrorIs(err, os.ErrNotExist)
	s.Empty(s.missed)
}

func (s *precompiledStoreSuite) TestTheStoreKeepsNothing() {
	store, err := s.open()
	s.Require().NoError(err)

	s.Require().ErrorIs(store.Store("key", []byte("blob")), ErrReadOnlyStore)
	s.NoFileExists(filepath.Join(s.dir, "key"))
}

func (s *precompiledStoreSuite) TestANilMissIsRefused() {
	_, err := OpenPrecompiledStore(os.DirFS(s.dir), nil)

	s.Require().EqualError(err, "buzz: precompiled chunks: nothing would hear of a missing chunk")
}
