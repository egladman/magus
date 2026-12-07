package pack

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

const wantInfoPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleIdentifier</key>
	<string>test.gopherbuzz.hello</string>
	<key>CFBundleName</key>
	<string>Hello</string>
	<key>CFBundleDisplayName</key>
	<string>Hello</string>
	<key>CFBundleExecutable</key>
	<string>hello</string>
	<key>CFBundleIconFile</key>
	<string>hello</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>CFBundleInfoDictionaryVersion</key>
	<string>6.0</string>
	<key>CFBundleShortVersionString</key>
	<string>1.2.3</string>
	<key>CFBundleVersion</key>
	<string>1.2.3</string>
	<key>LSMinimumSystemVersion</key>
	<string>13.0</string>
	<key>NSHighResolutionCapable</key>
	<true/>
	<key>LSApplicationCategoryType</key>
	<string>public.app-category.utilities</string>
	<key>NSSupportsAutomaticTermination</key>
	<false/>
</dict>
</plist>
`

type infoPlistSuite struct {
	suite.Suite
	app *App
}

func TestInfoPlistSuite(t *testing.T) { suite.Run(t, new(infoPlistSuite)) }

func (s *infoPlistSuite) SetupTest() {
	app, err := Load("testdata/hello/" + ManifestName)
	s.Require().NoError(err)
	s.app = app
}

func (s *infoPlistSuite) TestTheExampleRendersEveryKey() {
	got, err := s.app.InfoPlist()

	s.Require().NoError(err)
	s.Equal(wantInfoPlist, string(got))
}

func (s *infoPlistSuite) TestWithNoExtraInfoTheDictEndsAtBuzzpacksKeys() {
	s.app.Darwin.Info = nil

	got, err := s.app.InfoPlist()

	s.Require().NoError(err)
	s.Contains(string(got), "<key>NSHighResolutionCapable</key>\n\t<true/>\n</dict>")
}

func (s *infoPlistSuite) TestMarkupInAValueIsEscaped() {
	s.app.Name = "Salt & <Pepper>"
	s.app.Darwin.Info = map[string]any{"NSLocalNetworkUsageDescription": `"phones" & more`}

	got, err := s.app.InfoPlist()

	s.Require().NoError(err)
	s.Contains(string(got), "<string>Salt &amp; &lt;Pepper&gt;</string>")
	s.Contains(string(got), "<string>&#34;phones&#34; &amp; more</string>")
}

func (s *infoPlistSuite) TestAnInfoValueThatIsANumberIsRefused() {
	s.app.Darwin.Info = map[string]any{"LSUIElement": 1}

	_, err := s.app.InfoPlist()

	requireRefusal(s.T(), err, "darwin.info.LSUIElement", "is neither a string nor a bool")
}
