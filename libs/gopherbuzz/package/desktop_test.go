package pack

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type desktopEntrySuite struct {
	suite.Suite
	app *App
}

func TestDesktopEntrySuite(t *testing.T) { suite.Run(t, new(desktopEntrySuite)) }

func (s *desktopEntrySuite) SetupTest() {
	app, err := Load("testdata/hello/" + ManifestName)
	s.Require().NoError(err)
	s.app = app
}

func (s *desktopEntrySuite) TestTheExampleRendersEveryKey() {
	s.Equal(`[Desktop Entry]
Type=Application
Version=1.0
Name=Hello
Comment=Greets whoever it is told to
Exec=hello
Icon=test.gopherbuzz.hello
Terminal=false
Categories=Utility;
X-AppVersion=1.2.3
`, string(s.app.DesktopEntry()))
}

func (s *desktopEntrySuite) TestWithNoCommentOrCategoriesTheirKeysAreLeftOut() {
	s.app.Linux = Linux{}

	got := string(s.app.DesktopEntry())

	s.NotContains(got, "Comment=")
	s.NotContains(got, "Categories=")
}

func (s *desktopEntrySuite) TestSeveralCategoriesEachEndInASemicolon() {
	s.app.Linux.Categories = []string{"Office", "Finance"}

	s.Contains(string(s.app.DesktopEntry()), "Categories=Office;Finance;\n")
}

func (s *desktopEntrySuite) TestABackslashInTheNameIsEscaped() {
	s.app.Name = `Salt\Pepper`

	s.Contains(string(s.app.DesktopEntry()), `Name=Salt\\Pepper`+"\n")
}
