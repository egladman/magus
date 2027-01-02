package buzz

import (
	"context"
	"testing"

	vmpackage "github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/stretchr/testify/suite"
)

// unknownNamesSuite checks what a report of a name nothing binds offers instead.
type unknownNamesSuite struct {
	suite.Suite
	session *Session
}

func TestUnknownNamesSuite(t *testing.T) { suite.Run(t, new(unknownNamesSuite)) }

func (s *unknownNamesSuite) SetupTest() {
	s.session = NewSession(context.Background())
	for path, members := range map[string][]string{
		"std": {"print"}, "os": {"sleep"}, "fs": {"makeDirectory", "readFile"}, "encoding/json": {"decode"}, "a": {"both"}, "b": {"both"},
	} {
		module := vmpackage.NewMap()
		for _, m := range members {
			module.MapSet(m, vmpackage.DirectValue(m, func(context.Context, []vmpackage.Value) (vmpackage.Value, error) {
				return vmpackage.Null, nil
			}))
		}
		s.session.SetNativeModule(path, module)
	}
}

func (s *unknownNamesSuite) TearDownTest() { _ = s.session.Close() }

// only is the message of the one diagnostic src raises.
func (s *unknownNamesSuite) only(src string) Diagnostic {
	got := s.session.Diagnostics(src)
	s.Require().Len(got, 1)
	return got[0]
}

func (s *unknownNamesSuite) TestAnUndefinedCallNamesTheModuleThatHasIt() {
	s.Equal("undefined: sleep; it is `os\\sleep` after `import \"os\";`", s.only(`sleep(1);`).Msg)
	s.Equal("undefined: both; these modules have it: a, b", s.only(`both();`).Msg)
}

func (s *unknownNamesSuite) TestAnUndefinedNameOffersTheNearestInScope() {
	s.Equal("undefined: totl; the nearest is total", s.only("final total = 1;\nfinal x = totl;").Msg)
	s.Equal("undefined: nil; write `null`", s.only(`final x = nil;`).Msg)
	s.Equal("undefined: qqq", s.only(`final x = qqq;`).Msg, "nothing close gets no guess")
}

func (s *unknownNamesSuite) TestAMissingMemberOffersTheNearestThenTheList() {
	s.Equal(`object P has no field or method "widht"; the nearest is width`, s.only("object P { width: int }\nfinal p = P{ width = 1 };\nfinal w = p.widht;").Msg)
	s.Equal(`enum E has no case "x"; it has one, two`, s.only("enum E { one, two }\nfinal e = E.x;").Msg)
}

func (s *unknownNamesSuite) TestAMissingModuleIsReportedAtItsImport() {
	got := s.only("final x = 1;\nimport \"json\";")
	s.Equal(Diagnostic{Line: 2, Col: 1, Code: UnresolvedImport, Msg: "import \"json\": module not found; the nearest is `import \"encoding/json\";`"}, got)
	s.Contains(s.only(`import "zzz";`).Msg, "; the modules are a, b, fs, os, std")
}

func (s *unknownNamesSuite) TestEveryMissingImportIsReportedInOnePass() {
	got := s.session.Diagnostics("import \"stdd\";\nimport \"std\";\nimport \"oss\";\nif (true) { std\\print(\"x\"); }")
	s.Require().Len(got, 3)
	s.Equal([]int{1, 3, 4}, []int{got[0].Line, got[1].Line, got[2].Line})
}

func (s *unknownNamesSuite) TestASelectiveImportOffersTheNearestMember() {
	s.Equal(`import "std": module has no exported member "pritn"; the nearest is print`, s.only(`import pritn from "std";`).Msg)
}

func (s *unknownNamesSuite) TestNearestNameIsStricterForShortNames() {
	s.Equal("abs", nearestName("ABS", []string{"abs"}))
	s.Equal("cargoTest", nearestName("cargoTset", []string{"build", "cargoTest"}))
	s.Empty(nearestName("pi", []string{"ps"}))
	s.Empty(nearestName("name", []string{"time"}))
}
