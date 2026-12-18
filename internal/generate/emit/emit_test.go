package emit

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/egladman/magus/libs/termkit/screen"
	"github.com/egladman/magus/libs/testkit"
	screenbindings "github.com/egladman/magus/std/termkit/gen/screen"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func TestMain(m *testing.M) { testkit.Main(m) }

func TestGeneratedRecordsRejectUnknownFields(t *testing.T) {
	cases := []struct {
		name   string
		decode func(any) (any, error)
		key    string
		value  any
		want   any
		zero   any
	}{
		{
			name: "theme", decode: func(v any) (any, error) { return screenbindings.DecodeTheme(v) },
			key: "background", value: "#ffffff", want: screen.Theme{Background: "#ffffff"}, zero: screen.Theme{},
		},
		{
			name: "options", decode: func(v any) (any, error) { return screenbindings.DecodeSVGOptions(v) },
			key: "fontSize", value: 18, want: screen.SVGOptions{FontSize: 18}, zero: screen.SVGOptions{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("unknown field", func(t *testing.T) {
				got, err := tc.decode(map[string]any{tc.key: tc.value, "typo": true})
				require.EqualError(t, err, `unknown field "typo"`)
				assert.Equal(t, tc.zero, got)
			})
			t.Run("field casing", func(t *testing.T) {
				key := strings.ToUpper(tc.key[:1]) + tc.key[1:]
				got, err := tc.decode(map[string]any{key: tc.value})
				require.EqualError(t, err, fmt.Sprintf("unknown field %q", key))
				assert.Equal(t, tc.zero, got)
			})
			t.Run("stable error order", func(t *testing.T) {
				got, err := tc.decode(map[string]any{"zeta": true, "alpha": true})
				require.EqualError(t, err, `unknown field "alpha"`)
				assert.Equal(t, tc.zero, got)
			})
			t.Run("partial record", func(t *testing.T) {
				got, err := tc.decode(map[string]any{tc.key: tc.value})
				require.NoError(t, err)
				assert.Equal(t, tc.want, got)
			})
			t.Run("empty record", func(t *testing.T) {
				got, err := tc.decode(map[string]any{})
				require.NoError(t, err)
				assert.Equal(t, tc.zero, got)
			})
		})
	}
}

func TestGeneratedRecordRejectsUnknownNestedFields(t *testing.T) {
	got, err := screenbindings.DecodeSVGOptions(map[string]any{
		"theme": map[string]any{"unexpected": "#ffffff"},
	})

	require.EqualError(t, err, `theme: unknown field "unexpected"`)
	assert.Equal(t, screen.SVGOptions{}, got)
}

// TestFileLeavesUnchangedFileAlone pins the mtime behavior the cache
// depends on. Rewriting identical bytes marks every downstream target dirty, so
// "wrote the same thing" and "did not write" are different outcomes here.
func TestFileLeavesUnchangedFileAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.txt")
	require.NoError(t, File(path, []byte("hello")))

	before, err := os.Stat(path)
	require.NoError(t, err)

	// Backdate so an unwanted rewrite is detectable without sleeping.
	old := before.ModTime().Add(-time.Hour)
	require.NoError(t, os.Chtimes(path, old, old))

	require.NoError(t, File(path, []byte("hello")))
	after, err := os.Stat(path)
	require.NoError(t, err)
	assert.True(t, after.ModTime().Equal(old), "identical content must not rewrite the file")

	require.NoError(t, File(path, []byte("goodbye")))
	changed, err := os.Stat(path)
	require.NoError(t, err)
	assert.False(t, changed.ModTime().Equal(old), "changed content must rewrite the file")

	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "goodbye", string(got))
}

func TestFileCreatesMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gen", "nested", "new.txt")
	require.NoError(t, File(path, []byte("x")))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, FileMode, info.Mode().Perm())
}

// TestGoRejectsUnparsable is the guard's point: a template emitting
// broken Go must fail naming the file, not at the next build inside generated output.
func TestGoRejectsUnparsable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "broken.go")
	err := writeGo(path, []byte("package p\nfunc ("))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "gofmt")
	assert.NoFileExists(t, path, "a file that failed to format must not be written")
}

func TestGoFormats(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ok.go")
	require.NoError(t, writeGo(path, []byte("package p\nvar  x   =  1")))
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "package p\n\nvar x = 1\n", string(got))
}

func TestGoTemplate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rendered.go")
	tmpl := template.Must(template.New("t").Parse("package p\nvar Name = {{printf \"%q\" .}}"))
	require.NoError(t, GoTemplate(path, tmpl, "magus"))
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "package p\n\nvar Name = \"magus\"\n", string(got))
}

func TestRegion(t *testing.T) {
	m := CommentMarker("#", "subcommands")
	src := fmt.Sprintf("before\n    %s\nstale\nlines\n    %s\nafter", m.Begin, m.End)

	got, err := Region(src, m, "fresh")
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("before\n    %s\nfresh\n    %s\nafter", m.Begin, m.End), got,
		"both marker lines and their indentation must survive")

	// Idempotent: replacing with what is already there is a no-op.
	again, err := Region(got, m, "fresh")
	require.NoError(t, err)
	assert.Equal(t, got, again)
}

// TestRegionRefusesAmbiguity covers the cases where appending or guessing
// would corrupt a hand-maintained file.
func TestRegionRefusesAmbiguity(t *testing.T) {
	m := CommentMarker("#", "list")
	for name, src := range map[string]string{
		"no markers at all": "just some text",
		"begin only":        fmt.Sprintf("a\n%s\nb", m.Begin),
		"end only":          fmt.Sprintf("a\n%s\nb", m.End),
		"reversed":          fmt.Sprintf("%s\nbody\n%s", m.End, m.Begin),
		"duplicate begin":   fmt.Sprintf("%s\nx\n%s\ny\n%s", m.Begin, m.Begin, m.End),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Region(src, m, "body")
			assert.Error(t, err, "must refuse rather than guess where the region belongs")
		})
	}
}

// TestFileSurfacesAnUnreadablePath covers the read error that is neither nil nor
// NotExist. The distinction matters: a missing file is the normal first-generation
// case and must fall through to the write, while anything else means the path is
// not a file this generator may own, and silently proceeding to WriteFile there
// would report success for output that never landed.
func TestFileSurfacesAnUnreadablePath(t *testing.T) {
	dir := t.TempDir()
	// A directory where a file is expected: ReadFile fails with neither nil nor
	// NotExist, which is exactly the branch under test.
	occupied := filepath.Join(dir, "occupied")
	require.NoError(t, os.Mkdir(occupied, 0o755))

	err := File(occupied, []byte("data"))
	require.Error(t, err, "a directory at the target path must not be reported as a successful write")
	assert.NotErrorIs(t, err, os.ErrNotExist, "NotExist is the create case, not this one")
}

// TestGoTemplateNamesTheFailingKey covers the template-execution branch. missingkey
// =error is what turned a misspelled field from a silent "<no value>" in shipped
// output into a failure, so the error must name the lookup that failed; otherwise
// the report is "template failed" over a template with fifty fields.
func TestGoTemplateNamesTheFailingKey(t *testing.T) {
	tmpl := template.Must(template.New("x").Option("missingkey=error").
		Parse("package p\n\nconst V = \"{{.Nope}}\"\n"))

	path := filepath.Join(t.TempDir(), "out.go")
	err := GoTemplate(path, tmpl, map[string]string{"Yep": "v"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Nope", "the error must name the missing key")
	assert.NoFileExists(t, path, "a failed template must not leave a partial file")
}

// TestGoTemplateSurfacesAWriteFailure covers the branch after a SUCCESSFUL format:
// the template rendered, gofmt accepted it, and only the write failed. Reported as
// a template error it would send the reader to the template that was fine.
func TestGoTemplateSurfacesAWriteFailure(t *testing.T) {
	tmpl := template.Must(template.New("x").Parse("package p\n"))
	// A path under a non-directory: formatting succeeds, writing cannot.
	file := filepath.Join(t.TempDir(), "notadir")
	require.NoError(t, os.WriteFile(file, []byte("x"), FileMode))

	err := GoTemplate(filepath.Join(file, "out.go"), tmpl, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "write", "a write failure must not read as a template failure")
}

// TestRegionIsIdempotent is the property the marker design rests on, and nothing
// proved it: re-running a generator over its own output must be a no-op. If the
// second pass differed, every generate run would dirty the file and the cache
// would rebuild the world on a target that changed nothing.
func TestRegionIsIdempotent(t *testing.T) {
	m := CommentMarker("#", "subcommands")
	src := fmt.Sprintf("before\n%s\nstale\n%s\nafter\n", m.Begin, m.End)

	once, err := Region(src, m, "run\ntest")
	require.NoError(t, err)
	twice, err := Region(once, m, "run\ntest")
	require.NoError(t, err)
	assert.Equal(t, once, twice, "a generator re-run over its own output must not change it")

	// And it converges from any prior body, not only from its own: replacing a
	// longer region with a shorter one must not leave a tail behind.
	shorter, err := Region(once, m, "run")
	require.NoError(t, err)
	assert.NotContains(t, shorter, "test", "the previous body must be gone, not appended to")
}

// TestRegionTreatsAMarkerInAStringLiteralAsAMarker pins the known limitation
// rather than pretending it does not exist. Region is line-based and matches by
// substring, so a marker spelled inside a string literal in the target file IS
// found and the "region" between it and the real end marker is replaced.
//
// This is left as-is deliberately. Every consumer is a generator writing a region
// into an artifact it owns (four shell completion scripts), the markers carry a
// magus-utils: prefix no unrelated line would spell by accident, and teaching
// Region to lex Go and four shell dialects to avoid it would be far more machinery
// than the hazard justifies. The test exists so the behavior is a documented
// choice, and so anyone who later needs marker-in-string to be safe finds this
// first instead of discovering it in a corrupted artifact.
func TestRegionTreatsAMarkerInAStringLiteralAsAMarker(t *testing.T) {
	m := CommentMarker("//", "list")
	src := fmt.Sprintf("package p\n\nconst doc = \"%s\"\n%s\ntail\n", m.Begin, m.End)

	out, err := Region(src, m, "BODY")
	require.NoError(t, err, "the quoted marker is matched, not skipped")
	assert.Contains(t, out, "BODY")
	assert.Contains(t, out, "const doc", "the marker line itself is preserved, quotes and all")
}

// TestRegionRefusesADuplicateEndMarker completes the ambiguity guard. A duplicated
// BEGIN was already covered; a duplicated END is the more dangerous half, because
// the first-wins reading would silently truncate everything between the two ends,
// deleting hand-written content the generator does not own.
func TestRegionRefusesADuplicateEndMarker(t *testing.T) {
	m := CommentMarker("#", "list")
	src := fmt.Sprintf("%s\nbody\n%s\nkeep me\n%s\n", m.Begin, m.End, m.End)

	_, err := Region(src, m, "new")
	require.Error(t, err, "two end markers is ambiguous, and guessing would delete 'keep me'")
	assert.Contains(t, err.Error(), "more than once")
}

const termkitGen = "github.com/egladman/magus/std/termkit/gen"

type LibModulesSuite struct{ suite.Suite }

func TestLibModules(t *testing.T) { suite.Run(t, new(LibModulesSuite)) }

func (s *LibModulesSuite) termkit() *libModule {
	lib, err := loadLib(filepath.Join("..", "..", "..", "libs", "termkit"), termkitGen)
	s.Require().NoError(err)
	return lib
}

// writeLib lays out a one-package library module in a temp directory.
func (s *LibModulesSuite) writeLib(src string) string {
	dir := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/libs/kit\n\ngo 1.26.0\n"), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "kit.go"), []byte(src), 0o644))
	return dir
}

func (s *LibModulesSuite) TestEveryTermkitExportHasABinding() {
	s.Empty(s.termkit().gaps())
}

func (s *LibModulesSuite) TestBuzzModulesMirrorTheGoImportPaths() {
	paths := map[string]string{}
	for _, p := range s.termkit().pkgs {
		paths[p.importPath] = p.buzzPath
	}
	s.Equal(map[string]string{
		"github.com/egladman/magus/libs/termkit":          "termkit",
		"github.com/egladman/magus/libs/termkit/layout":   "termkit/layout",
		"github.com/egladman/magus/libs/termkit/notify":   "termkit/notify",
		"github.com/egladman/magus/libs/termkit/pick":     "termkit/pick",
		"github.com/egladman/magus/libs/termkit/progress": "termkit/progress",
		"github.com/egladman/magus/libs/termkit/recorder": "termkit/recorder",
		"github.com/egladman/magus/libs/termkit/screen":   "termkit/screen",
	}, paths)
}

func (s *LibModulesSuite) TestAnExportWithNoBuzzFormIsAGap() {
	lib, err := loadLib(s.writeLib("package kit\n\nfunc Feed(c chan int) {}\n"), termkitGen)
	s.Require().NoError(err)
	s.Equal([]string{"example.com/libs/kit.Feed: parameter c: type chan int has no Buzz form"}, lib.gaps())
}

func (s *LibModulesSuite) TestInternalPackagesAreNotBound() {
	dir := s.writeLib("package kit\n\nfunc Ok() bool { return true }\n")
	s.Require().NoError(os.MkdirAll(filepath.Join(dir, "internal", "x"), 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "internal", "x", "x.go"), []byte("package x\n\nfunc Feed(c chan int) {}\n"), 0o644))
	lib, err := loadLib(dir, termkitGen)
	s.Require().NoError(err)
	s.Len(lib.pkgs, 1)
	s.Empty(lib.gaps())
}

func (s *LibModulesSuite) TestARecordMethodBelongsToItsObject() {
	lib, err := loadLib(s.writeLib("package kit\n\ntype Pair struct{ A, B string }\n\nfunc (p Pair) Join() string { return p.A + p.B }\n"), termkitGen)
	s.Require().NoError(err)
	src, err := lib.emitPackage(lib.pkgs[0])
	s.Require().NoError(err)
	s.Contains(string(src), "Objects: []std.Object{")
	s.Regexp(`Name:\s+"Pair"`, string(src))
	s.Regexp(`Name:\s+"join"`, string(src))
	s.Contains(string(src), "recv lib.Pair")
	s.NotContains(string(src), `Name: "pair"`)
	s.NotContains(string(src), `Name: "pair_join"`)
}

func (s *LibModulesSuite) TestAStatefulTypeCrossesAsAHandle() {
	lib, err := loadLib(s.writeLib("package kit\n\ntype Box struct{ n int }\n\nfunc New() *Box { return &Box{} }\n\nfunc (b *Box) Add(n int) int { b.n += n; return b.n }\n"), termkitGen)
	s.Require().NoError(err)
	src, err := lib.emitPackage(lib.pkgs[0])
	s.Require().NoError(err)
	s.Contains(string(src), `var BoxHandles = convert.NewTable[*lib.Box]("Box")`)
	s.Contains(string(src), `{Name: "box"}`)
	s.Contains(string(src), "box int")
}

func (s *LibModulesSuite) TestRecordArgumentAndReturnKeepTheirGoType() {
	dir := s.writeLib("package kit\n\ntype Pair struct{ A, B string }\n\nfunc Swap(p Pair) Pair { return Pair{p.B, p.A} }\n")
	lib, err := loadLib(dir, termkitGen)
	s.Require().NoError(err)
	src, err := lib.emitPackage(lib.pkgs[0])
	s.Require().NoError(err)
	s.Contains(string(src), "func ImplSwap(ctx context.Context, aP lib.Pair) (lib.Pair, error)")
	s.Contains(string(src), "lib.Swap(aP)")
}

func (s *LibModulesSuite) TestSnakeSplitsAcronyms() {
	s.Equal("sgr_bold", snake("SGRBold"))
	s.Equal("utf8_locale", snake("UTF8Locale"))
	s.Equal("new_zone", snake("NewZone"))
}

func (s *LibModulesSuite) TestFallibleCallsCarryTheirPayloadInResult() {
	dir := s.writeLib("package kit\n\ntype Pair struct{ A, B string }\nfunc Read() (Pair, error) { return Pair{}, nil }\nfunc Close() error { return nil }\n")
	lib, err := loadLib(dir, termkitGen)
	s.Require().NoError(err)
	src, err := lib.emitPackage(lib.pkgs[0])
	s.Require().NoError(err)
	s.Contains(string(src), "(types.Result[lib.Pair], error)")
	s.Contains(string(src), "types.Ok[lib.Pair](r0)")
	s.Contains(string(src), "(types.Result[bool], error)")
	s.Contains(string(src), "types.Ok[bool](true)")
	s.NotContains(string(src), "Raises:")
}

type ShadowInner struct {
	Check string
	Name  string
}

type shadowView struct {
	ShadowInner
	Check []byte
	Extra int
}

type ObjectFieldsSuite struct{ suite.Suite }

func TestObjectFields(t *testing.T) { suite.Run(t, new(ObjectFieldsSuite)) }

// A view embeds a module type and redeclares one field: the shallower field
// is the only one mirrored, and it keeps the position of the field it hides.
func (s *ObjectFieldsSuite) TestShallowerFieldReplacesTheEmbeddedOneInPlace() {
	var got []string
	for _, f := range ObjectFields(reflect.TypeFor[shadowView]()) {
		got = append(got, f.Selector)
	}
	s.Equal([]string{"Check", "ShadowInner.Name", "Extra"}, got)
}
