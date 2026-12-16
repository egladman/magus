package buzz

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	vmpackage "github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/stretchr/testify/suite"
)

const preludeModule = `
export object Result::<T> { value: T? = null, error: str? = null }
export fun ok::<T>(v: T) > Result::<T> { return Result::<T>{ value = v }; }
`

// The alias keeps ok qualified: a plain import of a declaration module also
// binds its exports bare.
const preludeSource = "import Result from \"m\";\nimport \"m\" as m;\n"

// preludeProgram names Result bare and reaches ok only through its module.
const preludeProgram = `
final r: Result::<int> = m\ok::<int>(41);
final got = r.value! + 1;
`

type PreludeSuite struct {
	suite.Suite
}

func TestPreludeSuite(t *testing.T) { suite.Run(t, new(PreludeSuite)) }

func (s *PreludeSuite) prelude(src string) Prelude {
	p, err := ParsePrelude(src)
	s.Require().NoError(err)
	return p
}

func (s *PreludeSuite) session(opts ...Option) *Session {
	sess := NewSession(context.Background(), append([]Option{WithPrelude(s.prelude(preludeSource))}, opts...)...)
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls("m", preludeModule)
	return sess
}

func (s *PreludeSuite) execGot(sess *Session, code string) string {
	s.Require().NoError(sess.Exec(context.Background(), code))
	return sess.GetGlobal("got").String()
}

func (s *PreludeSuite) TestStrictExecNamesResultBare() {
	s.Equal("42", s.execGot(s.session(), preludeProgram))
}

func (s *PreludeSuite) TestEmbeddedExecNamesResultBare() {
	s.Equal("42", s.execGot(s.session(WithEmbedded()), preludeProgram))
}

func (s *PreludeSuite) TestStrictDiagnosticsNamesResultBare() {
	s.Empty(s.session().Diagnostics(preludeProgram))
}

func (s *PreludeSuite) TestEmbeddedDiagnosticsNamesResultBare() {
	s.Empty(s.session(WithEmbedded()).Diagnostics(preludeProgram))
}

func (s *PreludeSuite) TestOkStaysUndefinedBare() {
	got := s.session().Diagnostics("final r: Result::<int> = ok::<int>(1);\n")
	s.Require().NotEmpty(got)
	s.Contains(got[0].Msg, "ok")
}

func (s *PreludeSuite) TestAModuleImportedByPathSeesThePrelude() {
	dir := s.T().TempDir()
	writeFiles(s.T(), dir, map[string]string{
		"lib.buzz": "export fun wrap(n: int) > Result::<int> { return m\\ok::<int>(n); }\n",
	})
	sess := s.session(WithSearchPaths(filepath.Join(dir, "?.buzz")))
	s.Equal("42", s.execGot(sess, "import \"lib\";\nfinal got = lib\\wrap(41).value! + 1;\n"))
}

// importCounter counts the resolutions of each import path.
type importCounter struct{ paths map[string]int }

func (c *importCounter) Phase(CompilePhase, time.Duration, error) {}

func (c *importCounter) Import(path string, _ ImportOutcome, _ time.Duration, _ error) {
	c.paths[path]++
}

// A module read with the prelude would resolve "m" again from its own import
// list, and so would one it imports.
func (s *PreludeSuite) TestThePreludeModuleAndItsImportsGetNoPrelude() {
	sess := NewSession(context.Background(), WithPrelude(s.prelude(preludeSource)))
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls("m", "import \"n\";\n"+preludeModule)
	sess.SetModuleDecls("n", "export final k = 1;\n")
	counter := &importCounter{paths: map[string]int{}}
	sess.SetCompileObserver(counter)
	s.Equal("42", s.execGot(sess, preludeProgram))
	s.Equal(2, counter.paths["m"], "the prelude's two imports, and none from m or n")
	s.Equal(1, counter.paths["n"])
}

func (s *PreludeSuite) TestAnExplicitImportBesideThePreludeIsAccepted() {
	code := "import \"m\";\n" + preludeProgram
	s.Empty(s.session().Diagnostics(code))
	s.Equal("42", s.execGot(s.session(), code))
}

func (s *PreludeSuite) TestANonImportStatementIsRefusedWithItsLine() {
	_, err := ParsePrelude("import \"m\";\nfinal x = 1;\n")
	s.Require().Error(err)
	s.Contains(err.Error(), "line 2")
}

func (s *PreludeSuite) TestAParseErrorIsRefusedWithItsLine() {
	_, err := ParsePrelude("import \"m\";\nimport ;\n")
	s.Require().Error(err)
	s.Contains(err.Error(), "line 2")
}

func (s *PreludeSuite) TestProgramDiagnosticsKeepTheirLines() {
	got := s.session().Diagnostics("\n\nfinal x: int = \"s\";\n")
	s.Require().NotEmpty(got)
	s.Equal(3, got[0].Line)
}

func (s *PreludeSuite) TestABlankPreludeImportsNothing() {
	sess := NewSession(context.Background(), WithPrelude(s.prelude(" \n")))
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls("m", preludeModule)
	s.NotEmpty(sess.Diagnostics(preludeProgram))
}

// answerSession resolves `answer` through a prelude naming module "a" or "b".
func (s *PreludeSuite) answerSession(module string, opts ...Option) *Session {
	opts = append([]Option{WithPrelude(s.prelude("import \"" + module + "\" as _;\n"))}, opts...)
	sess := NewSession(context.Background(), opts...)
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls("a", "export final answer = \"from a\";\n")
	sess.SetModuleDecls("b", "export final answer = \"from b\";\n")
	return sess
}

// answerProgram is long enough for a ParseCache to keep it.
var answerProgram = "final got = answer;\n" + strings.Repeat("// padding\n", minCachedSource/10)

func (s *PreludeSuite) TestALaterPreludeReplacesAnEarlierOne() {
	sess := s.answerSession("b", WithPrelude(s.prelude("import \"a\" as _;\n")))
	s.Equal(vmpackage.StringValue("from a").String(), s.execGot(sess, answerProgram))
}

func (s *PreludeSuite) TestSessionsSharingAParseCacheKeepTheirOwnPrelude() {
	cache := NewParseCache(1 << 20)
	a := s.execGot(s.answerSession("a", WithParseCache(cache)), answerProgram)
	b := s.execGot(s.answerSession("b", WithParseCache(cache)), answerProgram)
	s.Equal(vmpackage.StringValue("from a").String(), a)
	s.Equal(vmpackage.StringValue("from b").String(), b)
}

func (s *PreludeSuite) TestSessionsSharingABytecodeStoreKeepTheirOwnPrelude() {
	store := &memBytecodeStore{}
	answer := func(module string) string {
		sess := s.answerSession(module)
		sess.SetBytecodeStore(store)
		return s.execGot(sess, answerProgram)
	}
	s.Equal(vmpackage.StringValue("from a").String(), answer("a"))
	s.Equal(vmpackage.StringValue("from b").String(), answer("b"))
}
