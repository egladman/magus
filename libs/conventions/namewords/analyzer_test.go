package namewords

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/suite"
	"golang.org/x/tools/go/analysis/analysistest"
)

func options() Options {
	return Options{
		ShortForms: []string{
			"Src", "Dst", "Cfg", "Msg", "Idx", "Tmp", "Ptr",
			"Ctx", "Req", "Resp", "Rsp", "Buf", "Fn", "Opts", "Str", "Strs", "Err", "Cmd", "Cwd", "Prev", "Impl", "Repo",
		},
	}
}

// TestAnalyzer covers each word list, both name spellings, a method, and each
// exemption: entry points, a method satisfying a standard library interface,
// and a generated file.
func TestAnalyzer(t *testing.T) {
	testdata := analysistest.TestData()
	t.Chdir(t.TempDir())
	policy := "namewords:\n  settings:\n    foreign-generators:\n      - {generator: protoc-gen-go, reason: the fixture's generator}\n"
	if err := os.WriteFile(policyFile, []byte(policy), 0o644); err != nil {
		t.Fatal(err)
	}
	analyzer, err := New(options())
	if err != nil {
		t.Fatal(err)
	}
	analysistest.Run(t, testdata, analyzer, "names", "generated")
}

type refusedSuite struct {
	suite.Suite
}

func TestRefusedSuite(t *testing.T) { suite.Run(t, new(refusedSuite)) }

// run lints files, laid out by import path, with opts, from a fresh working
// directory holding policy as analyzers.yaml when policy is not empty.
func (s *refusedSuite) run(opts Options, policy string, files map[string]string, pkgs ...string) {
	s.T().Chdir(s.T().TempDir())
	if policy != "" {
		s.Require().NoError(os.WriteFile(policyFile, []byte(policy), 0o644))
	}
	analyzer, err := New(opts)
	s.Require().NoError(err)
	dir, cleanup, err := analysistest.WriteFiles(files)
	s.Require().NoError(err)
	s.T().Cleanup(cleanup)
	analysistest.Run(s.T(), dir, analyzer, pkgs...)
}

func (s *refusedSuite) TestTheEmbeddedTableListsEachWordWithItsReason() {
	refused, err := parseRefused(refusedWords)
	s.Require().NoError(err)
	words := make([]string, 0, len(refused))
	for _, r := range refused {
		words = append(words, r.Word)
		s.NotEmpty(r.Reason, r.Word)
	}
	s.Equal([]string{"At", "To", "From", "For", "Of"}, words)
}

func (s *refusedSuite) TestAMalformedTableFailsAtParse() {
	_, err := parseRefused([]byte("refused:\n  - word: At\n"))
	s.ErrorContains(err, "At gives no reason")
	_, err = parseRefused([]byte("refused:\n  - {word: At, reason: r}\n  - {word: at, reason: r}\n"))
	s.ErrorContains(err, "listed twice")
	_, err = parseRefused([]byte("refused:\n  - {word: Look At, reason: r}\n"))
	s.ErrorContains(err, "not one word")
	_, err = parseRefused([]byte("refused: []\n"))
	s.ErrorContains(err, "no word")
	_, err = parseRefused([]byte("words: []\n"))
	s.ErrorContains(err, "not found")
}

func (s *refusedSuite) TestATrailingAtIsReportedWithItsReason() {
	s.run(Options{}, "", map[string]string{"dom/a/a.go": "package a\n\nfunc entryAt(i int) int { return i } // want `entryAt ends in the word \"At\": it names where the argument points`\n"}, "dom/a")
}

func (s *refusedSuite) TestAWordThatOnlyStartsWithARefusedWordPasses() {
	s.run(Options{}, "", map[string]string{"dom/a/a.go": `package a

func parseFormat()   {}
func targetPlatform() {}
func newAtom()       {}
func takeTop()       {}
func shownFor2()     {}
func Of()            {}
`}, "dom/a")
}

func (s *refusedSuite) TestACallSiteIsNeverJudged() {
	s.run(Options{}, "", map[string]string{"dom/a/a.go": `package a

import "reflect"

func kind(v any) reflect.Kind { return reflect.ValueOf(v).Kind() }
`}, "dom/a")
}

func (s *refusedSuite) TestSerializedNamesAreNeverJudged() {
	s.run(Options{}, "", map[string]string{"dom/a/a.go": `package a

const approvalOp = "approval_at"

type Change struct {
	CreatedAt int ` + "`json:\"created_at\" yaml:\"created_at\"`" + `
	SentTo    string
}

var flagFor = map[string]string{"read-from": "path"}

var lookupAt = func() {}
`}, "dom/a")
}

func (s *refusedSuite) TestAMethodAnOutsideInterfaceRequiresIsExempt() {
	s.run(Options{Module: "example.com/m"}, "", map[string]string{
		"ext.example/seek/seek.go": "package seek\n\ntype Seeker interface{ SeekTo(n int) }\n",
		"example.com/m/a/a.go": `package a

import "ext.example/seek"

var _ seek.Seeker = Tape{}

type Tape struct{}

func (Tape) SeekTo(n int) {}
`,
	}, "example.com/m/a")
}

func (s *refusedSuite) TestAMethodTheModulesOwnInterfaceRequiresIsJudged() {
	s.run(Options{Module: "example.com/m"}, "", map[string]string{
		"example.com/m/port/port.go": "package port\n\ntype Seeker interface{ SeekTo(n int) }\n",
		"example.com/m/a/a.go": `package a

import "example.com/m/port"

var _ port.Seeker = Tape{}

type Tape struct{}

func (Tape) SeekTo(n int) {} // want ` + "`SeekTo ends in the word \"To\"`" + `
`,
	}, "example.com/m/a")
}

func (s *refusedSuite) TestTheBaselineExcusesItsSymbolsAndReportsAStaleOne() {
	policy := `namewords:
  baseline:
    dom/a/a.go: [graphOf, Ring.moveTo, gone]
    dom/a/a.buzz: [readFrom]
`
	s.run(Options{}, policy, map[string]string{"dom/a/a.go": `package a // want ` + "`namewords lists gone, which no longer ends in a refused word`" + `

type Ring struct{}

func graphOf()        {}
func (*Ring) moveTo() {}
func pathFor()        {} // want ` + "`pathFor ends in the word \"For\"`" + `
`}, "dom/a")
}

func (s *refusedSuite) TestABaselineEntryWithNoSymbolFails() {
	s.ErrorContains(loadBaseline(s.writePolicy("namewords:\n  baseline:\n    a.go: []\n"), false).err, "with no symbol")
}

func (s *refusedSuite) TestABaselineSymbolListedTwiceFails() {
	s.ErrorContains(loadBaseline(s.writePolicy("namewords:\n  baseline:\n    a.go: [f, f]\n"), false).err, "twice or empty")
}

func (s *refusedSuite) TestAnUnknownBaselineFieldFails() {
	s.ErrorContains(loadBaseline(s.writePolicy("namewords:\n  baselines: {}\n"), false).err, "not found")
}

func (s *refusedSuite) TestABaselineNamingAMissingFileFailsWhenAModuleLocatesIt() {
	dir := s.writePolicy("namewords:\n  baseline:\n    gone/a.go: [graphOf]\n")
	s.ErrorContains(loadBaseline(dir, true).err, "which is not a file under")
	s.NoError(loadBaseline(dir, false).err)
}

func (s *refusedSuite) TestABuzzEntryIsLeftToTheBuzzRule() {
	l := loadBaseline(s.writePolicy("namewords:\n  baseline:\n    gone.buzz: []\n"), true)
	s.Require().NoError(l.err)
	s.Empty(l.files)
}

func (s *refusedSuite) TestEveryCasingIsJudgedByItsLastWord() {
	s.run(Options{}, "", map[string]string{"dom/a/a.go": `package a

func value_for()  {} // want ` + "`value_for ends in the word \"for\"`" + `
func LOOKUP_AT()  {} // want ` + "`LOOKUP_AT ends in the word \"AT\"`" + `
func ReadFrom2()  {}
func format_at_x() {}
`}, "dom/a")
}

func (s *refusedSuite) TestOutputOfAnOwnedGeneratorIsJudged() {
	s.run(Options{}, "", map[string]string{"dom/a/a.go": `// Code generated by magus-utils bindings. DO NOT EDIT.

package a

func entryAt() {} // want ` + "`entryAt ends in the word \"At\"`" + `

func parseSrc() {}
`}, "dom/a")
}

func (s *refusedSuite) TestOutputOfAForeignGeneratorIsNotJudged() {
	policy := "namewords:\n  settings:\n    foreign-generators:\n      - {generator: mockery, reason: a third-party tool names the mock's methods}\n"
	s.run(Options{}, policy, map[string]string{"dom/a/a.go": `// Code generated by mockery; DO NOT EDIT.

package a

type MockStore struct{}

func (MockStore) ReadAt() {}
`}, "dom/a")
}

func (s *refusedSuite) TestAForeignGeneratorExemptsOnlyItsOwnHeader() {
	policy := "namewords:\n  settings:\n    foreign-generators:\n      - {generator: mockery, reason: a third-party tool}\n"
	s.run(Options{}, policy, map[string]string{"dom/a/a.go": `// Code generated by protoc-gen-go. DO NOT EDIT.

package a

func GetCreatedAt() {} // want ` + "`GetCreatedAt ends in the word \"At\"`" + `
`}, "dom/a")
}

func (s *refusedSuite) TestAnInterfaceMethodTheModuleDeclaresIsJudged() {
	s.run(Options{Module: "example.com/m"}, "", map[string]string{"example.com/m/a/a.go": `package a

type Files interface {
	ReadFileAt(rev, path string) ([]byte, error) // want ` + "`ReadFileAt ends in the word \"At\"`" + `
	Close() error
}
`}, "example.com/m/a")
}

func (s *refusedSuite) TestAnInterfaceMethodAnOutsideInterfaceRequiresIsExempt() {
	s.run(Options{Module: "example.com/m"}, "", map[string]string{"example.com/m/a/a.go": `package a

import "io"

var _ io.ReaderAt = Blob(nil)

type Blob interface {
	ReadAt(p []byte, off int64) (int, error)
	Size() int64
}
`}, "example.com/m/a")
}

func (s *refusedSuite) TestAnExitKeepsANameAWireBinds() {
	policy := "namewords:\n  exits:\n    - {path: dom/a/a.go, symbol: approval_at, reason: the provider dispatches the op by this name}\n"
	s.run(Options{}, policy, map[string]string{"dom/a/a.go": "package a\n\nfunc approval_at() {}\n"}, "dom/a")
}

func (s *refusedSuite) TestAnExitNeedsAReasonAndCannotSitInTheBaseline() {
	s.ErrorContains(loadBaseline(s.writePolicy("namewords:\n  exits:\n    - {path: a.go, symbol: f}\n"), false).err, "gives no reason")
	s.ErrorContains(loadBaseline(s.writePolicy("namewords:\n  baseline:\n    a.go: [f]\n  exits:\n    - {path: a.go, symbol: f, reason: r}\n"), false).err, "in both")
}

func (s *refusedSuite) TestAForeignGeneratorNeedsAReason() {
	s.ErrorContains(loadBaseline(s.writePolicy("namewords:\n  settings:\n    foreign-generators:\n      - {generator: mockery}\n"), false).err, "needs a generator and a reason")
}

func (s *refusedSuite) writePolicy(body string) string {
	dir := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(dir, policyFile), []byte(body), 0o644))
	return dir
}

func TestSplitWords(t *testing.T) {
	for name, want := range map[string][]string{
		"graphOf":       {"graph", "Of"},
		"URLFor":        {"URL", "For"},
		"value_of":      {"value", "of"},
		"parseHTTPSrc":  {"parse", "HTTP", "Src"},
		"base64Decode":  {"base", "64", "Decode"},
		"Of":            {"Of"},
		"ensureDstSafe": {"ensure", "Dst", "Safe"},
	} {
		if got := splitWords(name); !slices.Equal(got, want) {
			t.Errorf("splitWords(%q) = %q, want %q", name, got, want)
		}
	}
}

type bannedSuite struct {
	suite.Suite
}

func TestBannedSuite(t *testing.T) { suite.Run(t, new(bannedSuite)) }

func rowRule() Banned {
	return Banned{Packages: []string{"dom/..."}, Words: []string{"Row", "Rows"}, Why: "say job or record"}
}

func (s *bannedSuite) run(rule Banned, files map[string]string, pkgs ...string) {
	analyzer, err := New(Options{Banned: []Banned{rule}})
	s.Require().NoError(err)
	dir, cleanup, err := analysistest.WriteFiles(files)
	s.Require().NoError(err)
	s.T().Cleanup(cleanup)
	analysistest.Run(s.T(), dir, analyzer, pkgs...)
}

func (s *bannedSuite) TestATypeNamedWithTheWordIsReported() {
	s.run(rowRule(), map[string]string{"dom/a/a.go": "package a\n\ntype StepRow struct{} // want `StepRow carries the word \"Row\": say job or record`\n"}, "dom/a")
}

func (s *bannedSuite) TestAFieldNamedWithTheWordIsReported() {
	s.run(rowRule(), map[string]string{"dom/a/a.go": `package a

type Report struct {
	Rows []string // want ` + "`Rows carries`" + `
	Jobs []string
}
`}, "dom/a")
}

func (s *bannedSuite) TestAFunctionAndAMethodAreReported() {
	s.run(rowRule(), map[string]string{"dom/a/a.go": `package a

type Store struct{}

func jobRows() {} // want ` + "`jobRows carries`" + `

func (Store) ModelRows() {} // want ` + "`ModelRows carries`" + `
`}, "dom/a")
}

func (s *bannedSuite) TestAConstantAndAVariableAreReported() {
	s.run(rowRule(), map[string]string{"dom/a/a.go": `package a

const ToolRowsFile = "models" // want ` + "`ToolRowsFile carries`" + `

var currentRow int // want ` + "`currentRow carries`" + `
`}, "dom/a")
}

func (s *bannedSuite) TestAnInterfaceMethodIsReported() {
	s.run(rowRule(), map[string]string{"dom/a/a.go": `package a

type Reader interface {
	ListRows() []string // want ` + "`ListRows carries`" + `
}
`}, "dom/a")
}

func (s *bannedSuite) TestAnUnexportedNameIsReported() {
	s.run(rowRule(), map[string]string{"dom/a/a.go": "package a\n\ntype stepRow struct{} // want `stepRow carries`\n"}, "dom/a")
}

func (s *bannedSuite) TestAPackageBelowTheDotsPatternIsJudged() {
	s.run(rowRule(), map[string]string{"dom/a/b/b.go": "package b\n\nfunc SpecRow() {} // want `SpecRow carries`\n"}, "dom/a/b")
}

func (s *bannedSuite) TestAPackageOutsideTheRuleIsNotJudged() {
	s.run(rowRule(), map[string]string{"store/s.go": "package store\n\ntype jobRow struct{ Rows int }\n\nfunc decodeRows() {}\n"}, "store")
}

func (s *bannedSuite) TestAnExactPathDoesNotCoverThePackagesBelowIt() {
	rule := rowRule()
	rule.Packages = []string{"dom/a"}
	s.run(rule, map[string]string{
		"dom/a/a.go":   "package a\n\nfunc OneRow() {} // want `OneRow carries`\n",
		"dom/a/b/b.go": "package b\n\nfunc TwoRow() {}\n",
	}, "dom/a", "dom/a/b")
}

func (s *bannedSuite) TestAWordInsideAnotherWordPasses() {
	s.run(rowRule(), map[string]string{"dom/a/a.go": "package a\n\nfunc Borrow() {}\n\ntype Arrow struct{ Crows int }\n"}, "dom/a")
}

func (s *bannedSuite) TestAParameterAndALocalPass() {
	s.run(rowRule(), map[string]string{"dom/a/a.go": `package a

func Keep(rows []string) (row string) {
	for _, row := range rows {
		return row
	}
	return ""
}
`}, "dom/a")
}

func (s *bannedSuite) TestAnEmbeddedFieldIsNotJudgedApartFromItsType() {
	s.run(rowRule(), map[string]string{"dom/a/a.go": "package a\n\ntype stepRow struct{} // want `stepRow carries`\n\ntype Wrap struct{ stepRow }\n"}, "dom/a")
}

func (s *bannedSuite) TestAGeneratedFilePasses() {
	s.run(rowRule(), map[string]string{"dom/a/a.go": "// Code generated by protoc-gen-go. DO NOT EDIT.\n\npackage a\n\ntype ModelRow struct{}\n"}, "dom/a")
}

func (s *bannedSuite) TestATestEntryPointPassesAndAHelperDoesNot() {
	s.run(rowRule(), map[string]string{
		"dom/a/a.go":      "package a\n",
		"dom/a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestRows(t *testing.T) {}\n\nfunc helperRows() {} // want `helperRows carries`\n",
	}, "dom/a")
}

func (s *bannedSuite) TestTheFirstRuleThatMatchesNamesTheReport() {
	other := Banned{Packages: []string{"dom/..."}, Words: []string{"Tuple"}, Why: "say pair"}
	analyzer, err := New(Options{Banned: []Banned{rowRule(), other}})
	s.Require().NoError(err)
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{"dom/a/a.go": "package a\n\nfunc RowTuple() {} // want `RowTuple carries the word \"Row\": say job`\n"})
	s.Require().NoError(err)
	s.T().Cleanup(cleanup)
	analysistest.Run(s.T(), dir, analyzer, "dom/a")
}

func (s *bannedSuite) TestARuleNamingNoPackageFailsAtConstruction() {
	_, err := New(Options{Banned: []Banned{{Words: []string{"Row"}, Why: "x"}}})
	s.ErrorContains(err, "banned[0]: packages is empty")
}

func (s *bannedSuite) TestARuleNamingNoWordFailsAtConstruction() {
	_, err := New(Options{Banned: []Banned{{Packages: []string{"dom"}, Why: "x"}}})
	s.ErrorContains(err, "banned[0]: words is empty")
}

func (s *bannedSuite) TestARuleGivingNoReasonFailsAtConstruction() {
	_, err := New(Options{Banned: []Banned{{Packages: []string{"dom"}, Words: []string{"Row"}}}})
	s.ErrorContains(err, "banned[0]: why is empty")
}

func (s *bannedSuite) TestABannedRuleAloneIsEnoughToConstruct() {
	_, err := New(Options{Banned: []Banned{rowRule()}})
	s.NoError(err)
}
