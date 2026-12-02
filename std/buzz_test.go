package std

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/types"
)

type BuzzParseSuite struct {
	suite.Suite
	dir string
}

func TestBuzzParseSuite(t *testing.T) {
	suite.Run(t, new(BuzzParseSuite))
}

func (s *BuzzParseSuite) SetupTest() {
	s.dir = s.T().TempDir()
}

func (s *BuzzParseSuite) parse(src string, embedded bool) types.BuzzFile {
	path := filepath.Join(s.dir, "fixture.buzz")
	s.Require().NoError(os.WriteFile(path, []byte(src), 0o600))
	file, err := BuzzParse(context.Background(), path, embedded)
	s.Require().NoError(err)
	s.Equal(path, file.Path)
	return file
}

const buzzFixture = `import "std";

// helper raises.
fun parsePort(text: str) > int !> str {
    if (text == "") {
        throw "empty";
    }
    return 1;
}

object Counter {
    n: int = 0,

    fun bump() > void !> str {
        final check = fun () > void !> str {
            throw "inner";
        };
        throw "outer";
    }
}

fun main(args: [str]) > void !> any {
    std\print("{parsePort("80")}");
}

test "port parses" {
    throw "fails";
}
`

func (s *BuzzParseSuite) TestFunctionsCarryExtentErrorTypeAndThrows() {
	file := s.parse(buzzFixture, false)
	s.Empty(file.Error)
	s.Equal([]types.BuzzFunction{
		{Name: "parsePort", Line: 4, EndLine: 9, ErrorType: "str", Throws: []int{6}},
		{Name: "bump", ObjectName: "Counter", Line: 14, EndLine: 19, ErrorType: "str", Throws: []int{18}},
		{Name: "", Line: 15, EndLine: 17, ErrorType: "str", Throws: []int{16}},
		{Name: "main", Line: 22, EndLine: 24, ErrorType: "any", Throws: []int{}},
	}, file.Functions)
}

func (s *BuzzParseSuite) TestStatementsSpanTheirLines() {
	file := s.parse(buzzFixture, false)
	s.Equal([]types.BuzzStatement{
		{Kind: "import", Name: "std", Line: 1, EndLine: 1},
		{Kind: "fun", Name: "parsePort", Line: 4, EndLine: 9},
		{Kind: "object", Name: "Counter", Line: 11, EndLine: 20},
		{Kind: "fun", Name: "main", Line: 22, EndLine: 24},
		{Kind: "test", Name: "port parses", Line: 26, EndLine: 28},
	}, file.Statements)
}

func (s *BuzzParseSuite) TestTestBlocksOwnTheirThrows() {
	file := s.parse(buzzFixture, false)
	s.Equal([]types.BuzzTest{
		{Name: "port parses", Line: 26, EndLine: 28, Throws: []int{27}},
	}, file.Tests)
}

func (s *BuzzParseSuite) TestParseErrorIsAValue() {
	file := s.parse("fun broken( > int {\n", false)
	s.Contains(file.Error, "line 1")
	s.Empty(file.Functions)
	s.Empty(file.Statements)
	s.Empty(file.Tests)
}

func (s *BuzzParseSuite) TestMissingFileIsAValue() {
	missing := filepath.Join(s.dir, "absent.buzz")
	file, err := BuzzParse(context.Background(), missing, false)
	s.Require().NoError(err)
	s.Contains(file.Error, "absent.buzz")
	s.Empty(file.Functions)
}

func (s *BuzzParseSuite) TestEmbeddedAcceptsTopLevelControlFlow() {
	src := "import \"std\";\nif (true) {\n    std\\print(\"x\");\n}\n"
	s.NotEmpty(s.parse(src, false).Error)
	file := s.parse(src, true)
	s.Empty(file.Error)
	s.Equal([]types.BuzzStatement{
		{Kind: "import", Name: "std", Line: 1, EndLine: 1},
		{Kind: "if", Line: 2, EndLine: 4},
	}, file.Statements)
}

// TestBuzzSignature pins the call form docs and `magus describe module` render.
func TestBuzzSignature(t *testing.T) {
	mod := Module{Name: "env"}

	for _, tc := range []struct {
		name   string
		method Method
		want   string
	}{
		{
			name:   "snake_case name camelCases, types render the returns",
			method: Method{Name: "get_or", Args: []Arg{{Name: "name", Type: TypeString}, {Name: "def", Type: TypeString}}, Returns: []Ret{{Type: TypeString}}},
			want:   "env\\getOr(name, def)" + covArrow + "string",
		},
		{
			name:   "several returns are comma-joined",
			method: Method{Name: "lookup", Args: []Arg{{Name: "name", Type: TypeString}}, Returns: []Ret{{Type: TypeString}, {Type: TypeBool}}},
			want:   "env\\lookup(name)" + covArrow + "string, bool",
		},
		{
			name:   "no declared return means no suffix",
			method: Method{Name: "set", Args: []Arg{{Name: "name", Type: TypeString}, {Name: "value", Type: TypeString}}},
			want:   "env\\set(name, value)",
		},
		{
			name:   "BuzzName overrides the camelCase derivation",
			method: Method{Name: "has_charm", BuzzName: "has_charm", Args: []Arg{{Name: "name", Type: TypeString}}, Returns: []Ret{{Type: TypeBool}}},
			want:   "env\\has_charm(name)" + covArrow + "bool",
		},
		{
			name:   "a variadic arg trails dots and is never also bracketed",
			method: Method{Name: "join", Args: []Arg{{Name: "parts", Type: TypeString, Variadic: true, Optional: true}}, Returns: []Ret{{Type: TypeString}}},
			want:   "env\\join(parts...)" + covArrow + "string",
		},
		{
			name:   "an optional arg is bracketed",
			method: Method{Name: "arch", Args: []Arg{{Name: "name", Type: TypeString}, {Name: "style", Type: TypeString, Optional: true}}, Returns: []Ret{{Type: TypeString}}},
			want:   "env\\arch(name, [style])" + covArrow + "string",
		},
		{
			name:   "a named return prints its name",
			method: Method{Name: "size", Returns: []Ret{{Name: "width", Type: TypeInt}, {Name: "height", Type: TypeInt}}},
			want:   "env\\size()" + covArrow + "width, height",
		},
		{
			name:   "an object return prints the object, not the map it marshals to",
			method: Method{Name: "stat", Args: []Arg{{Name: "path", Type: TypeString}}, Returns: []Ret{{Type: TypeAnyMap, Object: "FileInfo"}}},
			want:   "env\\stat(path)" + covArrow + "FileInfo",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, BuzzSignature(mod, tc.method))
		})
	}
}

// TestBuzzMethodName: the declared name and the callable one differ, and only the
// callable one resolves.
func TestBuzzMethodName(t *testing.T) {
	assert.Equal(t, "readFile", BuzzMethodName(Method{Name: "read_file"}))
	assert.Equal(t, "glob", BuzzMethodName(Method{Name: "glob"}))
	assert.Equal(t, "has_charm", BuzzMethodName(Method{Name: "has_charm", BuzzName: "has_charm"}))
}
