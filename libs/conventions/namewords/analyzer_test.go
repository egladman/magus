package namewords

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
	"golang.org/x/tools/go/analysis/analysistest"
)

// module is the fixtures' module. Its root, src/dom, holds the go.mod a
// project needs and the analyzers.yaml a fixture writes.
const module = "dom"

func options() Options {
	return Options{
		Module: module,
		ShortForms: []string{
			"Src", "Dst", "Cfg", "Msg", "Idx", "Tmp", "Ptr",
			"Ctx", "Req", "Resp", "Rsp", "Buf", "Fn", "Opts", "Str", "Strs", "Err", "Cmd", "Cwd", "Prev", "Impl", "Repo",
		},
	}
}

// lint lints files, laid out by import path, with opts from a module dom whose
// root holds policy as analyzers.yaml when policy is not empty.
func lint(t analysistest.Testing, cleanup func(func()), opts Options, policy string, files map[string]string, pkgs ...string) error {
	analyzer, err := New(opts)
	if err != nil {
		return err
	}
	tree := map[string]string{module + "/go.mod": "module " + module + "\n"}
	if policy != "" {
		tree[module+"/"+policyFile] = policy
	}
	maps.Copy(tree, files)
	dir, remove, err := analysistest.WriteFiles(tree)
	if err != nil {
		return err
	}
	cleanup(remove)
	analysistest.Run(t, dir, analyzer, pkgs...)
	return nil
}

// errorsSeen keeps what analysistest reports, for a run expected to fail.
type errorsSeen []string

func (e *errorsSeen) Errorf(format string, args ...any) {
	*e = append(*e, fmt.Sprintf(format, args...))
}

type refusedSuite struct {
	suite.Suite
}

func TestRefusedSuite(t *testing.T) { suite.Run(t, new(refusedSuite)) }

func (s *refusedSuite) run(policy string, files map[string]string, pkgs ...string) {
	s.Require().NoError(lint(s.T(), s.T().Cleanup, Options{Module: module}, policy, files, pkgs...))
}

// TestTheTestdataCoversEachListAndExemption covers each word list, both name
// spellings, a method, entry points, a method satisfying a standard library
// interface, and a foreign generator's file.
func (s *refusedSuite) TestTheTestdataCoversEachListAndExemption() {
	files := map[string]string{}
	for _, pkg := range []string{"names", "generated"} {
		dir := filepath.Join("testdata", "src", pkg)
		entries, err := os.ReadDir(dir)
		s.Require().NoError(err)
		for _, e := range entries {
			src, err := os.ReadFile(filepath.Join(dir, e.Name()))
			s.Require().NoError(err)
			files[module+"/"+pkg+"/"+e.Name()] = string(src)
		}
	}
	policy := "namewords:\n  settings:\n    foreign-generators:\n      - {generator: protoc-gen-go, reason: the fixture's generator}\n"
	s.Require().NoError(lint(s.T(), s.T().Cleanup, options(), policy, files, "dom/names", "dom/generated"))
}

func (s *refusedSuite) TestAnEmptyModuleFailsAtConstruction() {
	_, err := New(Options{})
	s.ErrorContains(err, "module is empty")
}

func (s *refusedSuite) TestAFileNoProjectHoldsFails() {
	analyzer, err := New(Options{Module: module})
	s.Require().NoError(err)
	dir, remove, err := analysistest.WriteFiles(map[string]string{"dom/a/a.go": "package a\n"})
	s.Require().NoError(err)
	s.T().Cleanup(remove)
	var seen errorsSeen
	analysistest.Run(&seen, dir, analyzer, "dom/a")
	s.Contains(strings.Join(seen, "\n"), "no go.mod at or above")
}

func (s *refusedSuite) TestAPackageOutsideTheModuleIsJudgedByItsOwnModule() {
	s.run("", map[string]string{
		"other/go.mod":           "module other\n",
		"other/port/port.go":     "package port\n\ntype Seeker interface{ SeekTo(n int) }\n",
		"ext.example/seek/at.go": "package seek\n\ntype ReaderAt interface{ ReadAt() }\n",
		"other/a/a.go": `package a

import (
	"ext.example/seek"
	"other/port"
)

var (
	_ port.Seeker   = Tape{}
	_ seek.ReaderAt = Tape{}
)

type Tape struct{}

func (Tape) SeekTo(n int) {} // want ` + "`SeekTo ends in the word \"To\"`" + `

func (Tape) ReadAt() {}
`,
	}, "other/a")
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

func (s *refusedSuite) TestASplitsRowTheSplitterDisagreesWithFailsAtParse() {
	_, err := parseRefused([]byte("refused:\n  - {word: At, reason: r}\nsplits:\n  - {name: URLFor, words: [U, RLFor]}\n"))
	s.ErrorContains(err, `splits[0]: URLFor splits into ["URL" "For"], not ["U" "RLFor"]`)
}

func (s *refusedSuite) TestATrailingAtIsReportedWithItsReason() {
	s.run("", map[string]string{"dom/a/a.go": "package a\n\nfunc entryAt(i int) int { return i } // want `entryAt ends in the word \"At\": it names where the argument points`\n"}, "dom/a")
}

func (s *refusedSuite) TestAWordThatOnlyStartsWithARefusedWordPasses() {
	s.run("", map[string]string{"dom/a/a.go": `package a

func parseFormat()   {}
func targetPlatform() {}
func newAtom()       {}
func takeTop()       {}
func shownFor2()     {}
func Of()            {}
`}, "dom/a")
}

func (s *refusedSuite) TestACallSiteIsNeverJudged() {
	s.run("", map[string]string{"dom/a/a.go": `package a

import "reflect"

func kind(v any) reflect.Kind { return reflect.ValueOf(v).Kind() }
`}, "dom/a")
}

func (s *refusedSuite) TestSerializedNamesAreNeverJudged() {
	s.run("", map[string]string{"dom/a/a.go": `package a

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
	s.run("", map[string]string{
		"ext.example/seek/seek.go": "package seek\n\ntype Seeker interface{ SeekTo(n int) }\n",
		"dom/a/a.go": `package a

import "ext.example/seek"

var _ seek.Seeker = Tape{}

type Tape struct{}

func (Tape) SeekTo(n int) {}
`,
	}, "dom/a")
}

func (s *refusedSuite) TestAMethodTheModulesOwnInterfaceRequiresIsJudged() {
	s.run("", map[string]string{
		"dom/port/port.go": "package port\n\ntype Seeker interface{ SeekTo(n int) }\n",
		"dom/a/a.go": `package a

import "dom/port"

var _ port.Seeker = Tape{}

type Tape struct{}

func (Tape) SeekTo(n int) {} // want ` + "`SeekTo ends in the word \"To\"`" + `
`,
	}, "dom/a")
}

func (s *refusedSuite) TestTheBaselineExcusesItsSymbolsAndReportsAStaleOne() {
	policy := `namewords:
  baseline:
    a/a.go: [graphOf, Ring.moveTo, gone]
    a/a.buzz: [readFrom]
`
	s.run(policy, map[string]string{"dom/a/a.go": `package a // want ` + "`namewords lists gone, which no longer ends in a refused word`" + `

type Ring struct{}

func graphOf()        {}
func (*Ring) moveTo() {}
func pathFor()        {} // want ` + "`pathFor ends in the word \"For\"`" + `
`}, "dom/a")
}

func (s *refusedSuite) TestABaselineEntryWithNoSymbolFails() {
	s.ErrorContains(loadBaseline(s.writePolicy("namewords:\n  baseline:\n    a.go: []\n")).err, "with no symbol")
}

func (s *refusedSuite) TestABaselineSymbolListedTwiceFails() {
	s.ErrorContains(loadBaseline(s.writePolicy("namewords:\n  baseline:\n    a.go: [f, f]\n")).err, "twice or empty")
}

func (s *refusedSuite) TestAnUnknownBaselineFieldFails() {
	s.ErrorContains(loadBaseline(s.writePolicy("namewords:\n  baselines: {}\n")).err, "not found")
}

func (s *refusedSuite) TestABaselineNamingAMissingFileFails() {
	s.ErrorContains(loadBaseline(s.writePolicy("namewords:\n  baseline:\n    gone/a.go: [graphOf]\n")).err, "which is not a file under")
}

func (s *refusedSuite) TestABuzzEntryIsLeftToTheBuzzRule() {
	l := loadBaseline(s.writePolicy("namewords:\n  baseline:\n    gone.buzz: []\n"))
	s.Require().NoError(l.err)
	s.Empty(l.files)
}

func (s *refusedSuite) TestEveryCasingIsJudgedByItsLastWord() {
	s.run("", map[string]string{"dom/a/a.go": `package a

func value_for()  {} // want ` + "`value_for ends in the word \"for\"`" + `
func LOOKUP_AT()  {} // want ` + "`LOOKUP_AT ends in the word \"AT\"`" + `
func ReadFrom2()  {}
func format_at_x() {}
`}, "dom/a")
}

func (s *refusedSuite) TestOutputOfAnOwnedGeneratorIsJudged() {
	s.run("", map[string]string{"dom/a/a.go": `// Code generated by magus-utils bindings. DO NOT EDIT.

package a

func entryAt() {} // want ` + "`entryAt ends in the word \"At\"`" + `

func parseSrc() {}
`}, "dom/a")
}

func (s *refusedSuite) TestOutputOfAForeignGeneratorIsNotJudged() {
	policy := "namewords:\n  settings:\n    foreign-generators:\n      - {generator: mockery, reason: a third-party tool names the mock's methods}\n"
	s.run(policy, map[string]string{"dom/a/a.go": `// Code generated by mockery; DO NOT EDIT.

package a

type MockStore struct{}

func (MockStore) ReadAt() {}
`}, "dom/a")
}

func (s *refusedSuite) TestAForeignGeneratorExemptsOnlyItsOwnHeader() {
	policy := "namewords:\n  settings:\n    foreign-generators:\n      - {generator: mockery, reason: a third-party tool}\n"
	s.run(policy, map[string]string{"dom/a/a.go": `// Code generated by protoc-gen-go. DO NOT EDIT.

package a

func GetCreatedAt() {} // want ` + "`GetCreatedAt ends in the word \"At\"`" + `
`}, "dom/a")
}

func (s *refusedSuite) TestAnInterfaceMethodTheModuleDeclaresIsJudged() {
	s.run("", map[string]string{"dom/a/a.go": `package a

type Files interface {
	ReadFileAt(rev, path string) ([]byte, error) // want ` + "`ReadFileAt ends in the word \"At\"`" + `
	Close() error
}
`}, "dom/a")
}

func (s *refusedSuite) TestAnInterfaceMethodAnOutsideInterfaceRequiresIsExempt() {
	s.run("", map[string]string{"dom/a/a.go": `package a

import "io"

var _ io.ReaderAt = Blob(nil)

type Blob interface {
	ReadAt(p []byte, off int64) (int, error)
	Size() int64
}
`}, "dom/a")
}

func (s *refusedSuite) TestAnExitKeepsANameAWireBinds() {
	policy := "namewords:\n  exits:\n    - {path: a/a.go, symbol: approval_at, reason: the provider dispatches the op by this name}\n"
	s.run(policy, map[string]string{"dom/a/a.go": "package a\n\nfunc approval_at() {}\n"}, "dom/a")
}

func (s *refusedSuite) TestAnExitNeedsAReasonAndCannotSitInTheBaseline() {
	s.ErrorContains(loadBaseline(s.writePolicy("namewords:\n  exits:\n    - {path: a.go, symbol: f}\n")).err, "gives no reason")
	s.ErrorContains(loadBaseline(s.writePolicy("namewords:\n  baseline:\n    a.go: [f]\n  exits:\n    - {path: a.go, symbol: f, reason: r}\n")).err, "in both")
}

func (s *refusedSuite) TestLocalWordSettings() {
	const settings = `namewords:
  settings:
    short-forms: [Src]
    banned:
      - packages: [dom/a]
        words: [Row]
`
	s.Require().NoError(loadBaseline(s.writePolicy(settings + "        why: reserved for storage\n")).err)
	s.ErrorContains(loadBaseline(s.writePolicy(settings+"        wyh: reserved for storage\n")).err, "field wyh not found")
	s.ErrorContains(loadBaseline(s.writePolicy(settings)).err, "why is empty")
}

func (s *refusedSuite) TestAForeignGeneratorNeedsAGeneratorAndAReason() {
	s.ErrorContains(loadBaseline(s.writePolicy("namewords:\n  settings:\n    foreign-generators:\n      - {generator: mockery}\n")).err, "needs a generator and a reason")
	l := loadBaseline(s.writePolicy("namewords:\n  settings:\n    foreign-generators:\n      - {reason: r}\n"))
	s.ErrorContains(l.err, "needs a generator and a reason")
	s.Empty(l.foreign, "a row with no generator exempts nothing")
}

func (s *refusedSuite) writePolicy(body string) string {
	dir := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(dir, policyFile), []byte(body), 0o644))
	return dir
}

type bannedSuite struct {
	suite.Suite
}

func TestBannedSuite(t *testing.T) { suite.Run(t, new(bannedSuite)) }

func rowRule() Banned {
	return Banned{Packages: []string{"dom/..."}, Words: []string{"Row", "Rows"}, Why: "say job or record"}
}

func (s *bannedSuite) run(rules []Banned, files map[string]string, pkgs ...string) {
	s.Require().NoError(lint(s.T(), s.T().Cleanup, Options{Module: module, Banned: rules}, "", files, pkgs...))
}

func (s *bannedSuite) TestATypeNamedWithTheWordIsReported() {
	s.run([]Banned{rowRule()}, map[string]string{"dom/a/a.go": "package a\n\ntype StepRow struct{} // want `StepRow carries the word \"Row\": say job or record`\n"}, "dom/a")
}

func (s *bannedSuite) TestAFieldNamedWithTheWordIsReported() {
	s.run([]Banned{rowRule()}, map[string]string{"dom/a/a.go": `package a

type Report struct {
	Rows []string // want ` + "`Rows carries`" + `
	Jobs []string
}
`}, "dom/a")
}

func (s *bannedSuite) TestAFunctionAndAMethodAreReported() {
	s.run([]Banned{rowRule()}, map[string]string{"dom/a/a.go": `package a

type Store struct{}

func jobRows() {} // want ` + "`jobRows carries`" + `

func (Store) ModelRows() {} // want ` + "`ModelRows carries`" + `
`}, "dom/a")
}

func (s *bannedSuite) TestAConstantAndAVariableAreReported() {
	s.run([]Banned{rowRule()}, map[string]string{"dom/a/a.go": `package a

const ToolRowsFile = "models" // want ` + "`ToolRowsFile carries`" + `

var currentRow int // want ` + "`currentRow carries`" + `
`}, "dom/a")
}

func (s *bannedSuite) TestAnInterfaceMethodIsReported() {
	s.run([]Banned{rowRule()}, map[string]string{"dom/a/a.go": `package a

type Reader interface {
	ListRows() []string // want ` + "`ListRows carries`" + `
}
`}, "dom/a")
}

func (s *bannedSuite) TestAnUnexportedNameIsReported() {
	s.run([]Banned{rowRule()}, map[string]string{"dom/a/a.go": "package a\n\ntype stepRow struct{} // want `stepRow carries`\n"}, "dom/a")
}

func (s *bannedSuite) TestAPackageBelowTheDotsPatternIsJudged() {
	s.run([]Banned{rowRule()}, map[string]string{"dom/a/b/b.go": "package b\n\nfunc SpecRow() {} // want `SpecRow carries`\n"}, "dom/a/b")
}

func (s *bannedSuite) TestAPackageOutsideTheRuleIsNotJudged() {
	rule := rowRule()
	rule.Packages = []string{"dom/a/..."}
	s.run([]Banned{rule}, map[string]string{"dom/store/s.go": "package store\n\ntype jobRow struct{ Rows int }\n\nfunc decodeRows() {}\n"}, "dom/store")
}

func (s *bannedSuite) TestAnExactPathDoesNotCoverThePackagesBelowIt() {
	rule := rowRule()
	rule.Packages = []string{"dom/a"}
	s.run([]Banned{rule}, map[string]string{
		"dom/a/a.go":   "package a\n\nfunc OneRow() {} // want `OneRow carries`\n",
		"dom/a/b/b.go": "package b\n\nfunc TwoRow() {}\n",
	}, "dom/a", "dom/a/b")
}

func (s *bannedSuite) TestAWordInsideAnotherWordPasses() {
	s.run([]Banned{rowRule()}, map[string]string{"dom/a/a.go": "package a\n\nfunc Borrow() {}\n\ntype Arrow struct{ Crows int }\n"}, "dom/a")
}

func (s *bannedSuite) TestAParameterAndALocalPass() {
	s.run([]Banned{rowRule()}, map[string]string{"dom/a/a.go": `package a

func Keep(rows []string) (row string) {
	for _, row := range rows {
		return row
	}
	return ""
}
`}, "dom/a")
}

func (s *bannedSuite) TestAnEmbeddedFieldIsNotJudgedApartFromItsType() {
	s.run([]Banned{rowRule()}, map[string]string{"dom/a/a.go": "package a\n\ntype stepRow struct{} // want `stepRow carries`\n\ntype Wrap struct{ stepRow }\n"}, "dom/a")
}

func (s *bannedSuite) TestAGeneratedFilePasses() {
	s.run([]Banned{rowRule()}, map[string]string{"dom/a/a.go": "// Code generated by protoc-gen-go. DO NOT EDIT.\n\npackage a\n\ntype ModelRow struct{}\n"}, "dom/a")
}

func (s *bannedSuite) TestATestEntryPointPassesAndAHelperDoesNot() {
	s.run([]Banned{rowRule()}, map[string]string{
		"dom/a/a.go":      "package a\n",
		"dom/a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestRows(t *testing.T) {}\n\nfunc helperRows() {} // want `helperRows carries`\n",
	}, "dom/a")
}

func (s *bannedSuite) TestTheFirstRuleThatMatchesNamesTheReport() {
	other := Banned{Packages: []string{"dom/..."}, Words: []string{"Tuple"}, Why: "say pair"}
	s.run([]Banned{rowRule(), other}, map[string]string{"dom/a/a.go": "package a\n\nfunc RowTuple() {} // want `RowTuple carries the word \"Row\": say job`\n"}, "dom/a")
}

func (s *bannedSuite) TestARuleNamingNoPackageFailsAtConstruction() {
	_, err := New(Options{Module: module, Banned: []Banned{{Words: []string{"Row"}, Why: "x"}}})
	s.ErrorContains(err, "banned[0]: packages is empty")
}

func (s *bannedSuite) TestARuleNamingNoWordFailsAtConstruction() {
	_, err := New(Options{Module: module, Banned: []Banned{{Packages: []string{"dom"}, Why: "x"}}})
	s.ErrorContains(err, "banned[0]: words is empty")
}

func (s *bannedSuite) TestARuleGivingNoReasonFailsAtConstruction() {
	_, err := New(Options{Module: module, Banned: []Banned{{Packages: []string{"dom"}, Words: []string{"Row"}}}})
	s.ErrorContains(err, "banned[0]: why is empty")
}

func (s *bannedSuite) TestABannedRuleAloneIsEnoughToConstruct() {
	_, err := New(Options{Module: module, Banned: []Banned{rowRule()}})
	s.NoError(err)
}
