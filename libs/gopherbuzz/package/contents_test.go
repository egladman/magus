package pack

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
)

type checkSuite struct {
	suite.Suite
	app *App
}

func TestCheckSuite(t *testing.T) { suite.Run(t, new(checkSuite)) }

func (s *checkSuite) SetupTest() { s.app = example(s.T()) }

func (s *checkSuite) path(rel string) string { return filepath.Join(s.app.Dir, rel) }

func (s *checkSuite) refused(field, reason string) {
	requireRefusal(s.T(), Check(s.app, "linux"), field, reason)
}

func (s *checkSuite) TestTheExamplePasses() {
	s.Require().NoError(Check(s.app, "linux"))
	s.Require().NoError(Check(s.app, "darwin"))
}

func (s *checkSuite) TestTheExampleYieldsItsModulesAndAssets() {
	c, err := s.app.check("linux")

	s.Require().NoError(err)
	s.Equal(map[string]string{
		"app":             s.path("buzz/app.buzz"),
		"greet":           s.path("buzz/greet.buzz"),
		"domain/greeting": s.path("gen/domain/greeting.buzz"),
	}, c.sources)
	s.Equal(map[string]string{"motd.txt": s.path("assets/motd.txt")}, c.assets)
	s.Equal(s.app.Dir, c.moduleRoot)
	s.Equal(s.path("gen/buzzpack/hello"), c.stage)
}

func (s *checkSuite) TestValidationRefusalsComeFirst() {
	s.app.Entry = ""
	s.refused("entry", "is not an import path")
}

func (s *checkSuite) TestAnAppWithNoDirectoryIsRefused() {
	s.app.Dir = ""
	s.refused("dir", "no directory to resolve its paths against")
}

func (s *checkSuite) TestADirectoryOutsideAnyGoModuleIsRefused() {
	s.Require().NoError(os.Remove(s.path("go.mod")))
	s.refused("dir", "no go.mod at or above")
}

func (s *checkSuite) TestAMissingSourceDirectoryIsRefused() {
	s.app.Sources[1].Dir = "gen/absent"
	s.refused("sources[1].dir", `"gen/absent" is not a directory`)
}

func (s *checkSuite) TestASourceDirectoryWithNoBuzzFileIsRefused() {
	s.Require().NoError(os.Mkdir(s.path("empty"), 0o755))
	s.app.Sources[1].Dir = "empty"
	s.refused("sources[1].dir", `"empty" holds no .buzz file`)
}

func (s *checkSuite) TestASourceDirectoryHoldingTheStageIsRefused() {
	s.app.Sources[1].Dir = "gen"
	s.refused("sources[1].dir", `"gen" overlaps gen/buzzpack`)
}

func (s *checkSuite) TestAnAssetDirectoryInsideTheStageIsRefused() {
	s.app.Assets[0].Dir = "gen/buzzpack/hello/bundle"
	s.refused("assets[0].dir", "overlaps gen/buzzpack")
}

func (s *checkSuite) TestTwoSourcesWithOneImportPathAreRefused() {
	s.app.Sources[1].Prefix = ""
	write(s.T(), s.path("gen/domain/greet.buzz"), "namespace greet;\n")
	s.refused("gen/domain/greet.buzz", `import path "greet" is already buzz/greet.buzz`)
}

func (s *checkSuite) TestASourceFileThatNamesNoIdentifierIsRefused() {
	write(s.T(), s.path("buzz/my-list.buzz"), "namespace list;\n")
	s.refused("buzz/my-list.buzz", `its import path "my-list" is not made of identifiers`)
}

func (s *checkSuite) TestASourceThatDoesNotParseIsRefused() {
	write(s.T(), s.path("buzz/broken.buzz"), "fun (\n")
	s.refused("buzz/broken.buzz", "does not parse")
}

func (s *checkSuite) TestASymlinkedSourceIsRefused() {
	s.Require().NoError(os.Symlink(s.path("buzz/greet.buzz"), s.path("buzz/alias.buzz")))
	s.refused("sources[0]", "buzz/alias.buzz is not a regular file")
}

func (s *checkSuite) TestAnEntryNoSourceProvidesIsRefused() {
	s.app.Entry = "start"
	s.refused("entry", `no source has the import path "start"`)
}

func (s *checkSuite) TestAnEntryWithNoMainIsRefused() {
	s.app.Entry = "greet"
	s.refused("entry", "buzz/greet.buzz declares no fun main(args: [str])")
}

func (s *checkSuite) TestAMissingAssetDirectoryIsRefused() {
	s.app.Assets[0].Dir = "absent"
	s.refused("assets[0].dir", `"absent" is not a directory`)
}

func (s *checkSuite) TestTwoAssetsWithOnePathAreRefused() {
	write(s.T(), s.path("more/motd.txt"), "again\n")
	s.app.Assets = append(s.app.Assets, Tree{Dir: "more"})
	s.refused("more/motd.txt", `asset path "motd.txt" is already assets/motd.txt`)
}

func (s *checkSuite) TestAnAssetPrefixSeparatesTwoTrees() {
	write(s.T(), s.path("more/motd.txt"), "again\n")
	s.app.Assets = append(s.app.Assets, Tree{Dir: "more", Prefix: "extra"})

	c, err := s.app.check("linux")

	s.Require().NoError(err)
	s.Equal(s.path("more/motd.txt"), c.assets["extra/motd.txt"])
}

func (s *checkSuite) TestAMissingIconIsRefused() {
	s.Require().NoError(os.Remove(s.path("icon.png")))
	s.refused("icon", "no such file or directory")
}

func (s *checkSuite) TestAnIconThatIsNotAPNGIsRefused() {
	write(s.T(), s.path("icon.png"), "not an image")
	s.refused("icon", "is not a PNG")
}

func (s *checkSuite) TestAnIconThatIsNotSquareIsRefused() {
	writeIcon(s.T(), s.path("icon.png"), 1024, 512)
	s.refused("icon", "is 1024x512; an icon is square")
}

func (s *checkSuite) TestASmallIconIsRefused() {
	writeIcon(s.T(), s.path("icon.png"), 256, 256)
	s.refused("icon", "is 256 pixels a side; it needs at least 512")
}
