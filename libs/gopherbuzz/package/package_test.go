package pack

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// modulePath is the Go module the example application is copied into.
const modulePath = "example.test/hello"

// buildEnv has go resolve the example's module from the module cache alone.
var buildEnv = []string{"GOFLAGS=-mod=mod", "GOWORK=off", "GOPROXY=off", "GOSUMDB=off"}

// example copies testdata/hello into a new Go module that requires this
// checkout's gopherbuzz, and loads its manifest.
func example(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "hello"))))
	writeIcon(t, filepath.Join(dir, "icon.png"), minIconSide, minIconSide)
	writeModule(t, dir)
	app, err := Load(filepath.Join(dir, ManifestName))
	require.NoError(t, err)
	return app
}

func writeIcon(t *testing.T, file string, width, height int) {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, width, height))))
	require.NoError(t, os.WriteFile(file, buf.Bytes(), 0o600))
}

// writeModule writes a go.mod that points at this checkout's gopherbuzz, with
// the replacements gopherbuzz's own go.mod makes, and its go.sum.
func writeModule(t *testing.T, dir string) {
	t.Helper()
	lib, err := filepath.Abs("..")
	require.NoError(t, err)
	own, err := os.ReadFile(filepath.Join(lib, "go.mod"))
	require.NoError(t, err)
	var mod strings.Builder
	fmt.Fprintf(&mod, "module %s\n\ngo 1.26\n\n", modulePath)
	fmt.Fprintf(&mod, "require github.com/egladman/magus/libs/gopherbuzz v0.0.0\n\n")
	fmt.Fprintf(&mod, "replace github.com/egladman/magus/libs/gopherbuzz => %s\n", lib)
	for _, line := range strings.Split(string(own), "\n") {
		name, target, ok := strings.Cut(strings.TrimPrefix(line, "replace "), " => ")
		if !ok || !strings.HasPrefix(line, "replace ") {
			continue
		}
		fmt.Fprintf(&mod, "replace %s => %s\n", name, filepath.Join(lib, target))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod.String()), 0o600))
	sum, err := os.ReadFile(filepath.Join(lib, "go.sum"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.sum"), sum, 0o600))
}

func write(t *testing.T, file, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
}

// requireRefusal fails unless err carries a Refusal for field whose reason
// contains reason.
func requireRefusal(t *testing.T, err error, field, reason string) {
	t.Helper()
	require.Error(t, err)
	for _, r := range Refusals(err) {
		if r.Field == field && strings.Contains(r.Reason, reason) {
			return
		}
	}
	require.Failf(t, "refusal not found", "want %s: ...%s...\ngot  %v", field, reason, err)
}

type validateSuite struct {
	suite.Suite
	app *App
}

func TestValidateSuite(t *testing.T) { suite.Run(t, new(validateSuite)) }

func (s *validateSuite) SetupTest() {
	s.app = &App{
		APIVersion: APIVersion,
		Name:       "Hello",
		Executable: "hello",
		BundleID:   "test.gopherbuzz.hello",
		Version:    "1.2.3",
		Icon:       "icon.png",
		Entry:      "app",
		Launcher:   "gen/launcher",
		Sources:    []Tree{{Dir: "buzz"}, {Dir: "gen/domain", Prefix: "domain"}},
		Natives:    []Native{{Package: "example.test/hello/natives", Func: "Modules"}},
		Assets:     []Tree{{Dir: "assets"}},
		Tags:       []string{"netgo"},
		Darwin: Darwin{
			MinimumSystemVersion: "13.0",
			Info:                 map[string]any{"LSUIElement": true, "NSHumanReadableCopyright": "none"},
		},
		Linux: Linux{Categories: []string{"Utility"}, Comment: "Greets"},
	}
}

func (s *validateSuite) refused(goos, field, reason string) {
	requireRefusal(s.T(), s.app.Validate(goos), field, reason)
}

func (s *validateSuite) TestACompleteAppPassesOnDarwin() {
	s.Require().NoError(s.app.Validate("darwin"))
}

func (s *validateSuite) TestACompleteAppPassesOnLinux() {
	s.Require().NoError(s.app.Validate("linux"))
}

func (s *validateSuite) TestAnotherPlatformIsRefused() {
	s.refused("windows", "target", "not windows")
}

func (s *validateSuite) TestAnUnknownAPIVersionIsRefused() {
	s.app.APIVersion = "gopherbuzz.package/v9"
	s.refused("linux", "api_version", `this buzzpack reads "gopherbuzz.package/v1alpha1"`)
}

func (s *validateSuite) TestAnEmptyNameIsRefused() {
	s.app.Name = " "
	s.refused("linux", "name", "is empty")
}

func (s *validateSuite) TestANameWithASeparatorIsRefused() {
	s.app.Name = "He/llo"
	s.refused("linux", "name", "cannot name a file")
}

func (s *validateSuite) TestAnExecutableWithASpaceIsRefused() {
	s.app.Executable = "hello world"
	s.refused("linux", "executable", "is not a file name")
}

func (s *validateSuite) TestABundleIDOfOneLabelIsRefused() {
	s.app.BundleID = "hello"
	s.refused("linux", "bundle_id", "reverse-DNS")
}

func (s *validateSuite) TestAPrereleaseVersionIsRefused() {
	s.app.Version = "1.2.3-rc1"
	s.refused("linux", "version", "one to three numbers")
}

func (s *validateSuite) TestAnEmptyIconIsRefused() {
	s.app.Icon = ""
	s.refused("linux", "icon", "name a square PNG")
}

func (s *validateSuite) TestAnIconOutsideTheManifestDirectoryIsRefused() {
	s.app.Icon = "../icon.png"
	s.refused("linux", "icon", "leaves the manifest's directory")
}

func (s *validateSuite) TestAnEmptyLauncherIsRefused() {
	s.app.Launcher = ""
	s.refused("linux", "launcher", "name the directory buzzpack writes the launcher to")
}

func (s *validateSuite) TestALauncherOutsideTheManifestDirectoryIsRefused() {
	s.app.Launcher = "../launcher"
	s.refused("linux", "launcher", "leaves the manifest's directory")
}

func (s *validateSuite) TestTheManifestDirectoryAsTheLauncherIsRefused() {
	s.app.Launcher = "./"
	s.refused("linux", "launcher", "is the manifest's directory")
}

func (s *validateSuite) TestAnIconThatIsNotAPNGIsRefused() {
	s.app.Icon = "icon.icns"
	s.refused("linux", "icon", "is not a .png")
}

func (s *validateSuite) TestAnEntryWithAnExtensionIsRefused() {
	s.app.Entry = "app.buzz"
	s.refused("linux", "entry", "is not an import path")
}

func (s *validateSuite) TestNoSourcesAreRefused() {
	s.app.Sources = nil
	s.refused("linux", "sources", "is empty")
}

func (s *validateSuite) TestASourceTreeWithNoDirectoryIsRefused() {
	s.app.Sources[0].Dir = ""
	s.refused("linux", "sources[0].dir", "is empty")
}

func (s *validateSuite) TestAnAbsoluteSourceDirectoryIsRefused() {
	s.app.Sources[1].Dir = filepath.Join(s.T().TempDir(), "buzz")
	s.refused("linux", "sources[1].dir", "leaves the manifest's directory")
}

func (s *validateSuite) TestASourceDirectoryListedTwiceIsRefused() {
	s.app.Sources[1].Dir = "./buzz"
	s.refused("linux", "sources[1].dir", "is listed twice")
}

func (s *validateSuite) TestASourcePrefixThatIsNoImportPathIsRefused() {
	s.app.Sources[1].Prefix = "my-domain"
	s.refused("linux", "sources[1].prefix", "is not an import path")
}

func (s *validateSuite) TestANativePackageWithASpaceIsRefused() {
	s.app.Natives[0].Package = "example.test/hello natives"
	s.refused("linux", "natives[0].package", "is not a Go import path")
}

func (s *validateSuite) TestAnUnexportedNativeFuncIsRefused() {
	s.app.Natives[0].Func = "modules"
	s.refused("linux", "natives[0].func", "is not an exported Go function name")
}

func (s *validateSuite) TestANativeListedTwiceIsRefused() {
	s.app.Natives = append(s.app.Natives, s.app.Natives[0])
	s.refused("linux", "natives[1]", "is listed twice")
}

func (s *validateSuite) TestAnAssetDirectoryOutsideTheManifestDirectoryIsRefused() {
	s.app.Assets[0].Dir = "../assets"
	s.refused("linux", "assets[0].dir", "leaves the manifest's directory")
}

func (s *validateSuite) TestAnAssetPrefixThatClimbsIsRefused() {
	s.app.Assets[0].Prefix = "../up"
	s.refused("linux", "assets[0].prefix", "is not a clean relative path")
}

func (s *validateSuite) TestABuildTagWithACommaIsRefused() {
	s.app.Tags = []string{"a,b"}
	s.refused("linux", "tags[0]", "is not a Go build tag")
}

func (s *validateSuite) TestDarwinNeedsAMinimumSystemVersion() {
	s.app.Darwin.MinimumSystemVersion = ""
	s.refused("darwin", "darwin.minimum_system_version", "is not a macOS version")
}

func (s *validateSuite) TestLinuxNeedsNoMinimumSystemVersion() {
	s.app.Darwin = Darwin{}
	s.Require().NoError(s.app.Validate("linux"))
}

func (s *validateSuite) TestASignIdentityWithALineBreakIsRefused() {
	s.app.Darwin.SignIdentity = "Developer ID\n"
	s.refused("darwin", "darwin.sign_identity", "holds a line break")
}

func (s *validateSuite) TestAnInfoKeyBuzzpackWritesIsRefused() {
	s.app.Darwin.Info["CFBundleIdentifier"] = "other"
	s.refused("darwin", "darwin.info.CFBundleIdentifier", "buzzpack writes this key itself")
}

func (s *validateSuite) TestAnInfoValueThatIsANumberIsRefused() {
	s.app.Darwin.Info["LSUIElement"] = 1
	s.refused("darwin", "darwin.info.LSUIElement", "is neither a string nor a bool")
}

func (s *validateSuite) TestACategoryWithASemicolonIsRefused() {
	s.app.Linux.Categories = []string{"Office;Finance"}
	s.refused("linux", "linux.categories[0]", "is not a desktop menu category")
}

func (s *validateSuite) TestACommentWithALineBreakIsRefused() {
	s.app.Linux.Comment = "one\ntwo"
	s.refused("linux", "linux.comment", "holds a line break")
}

func (s *validateSuite) TestEveryRefusalIsReportedAtOnce() {
	s.app.Name = ""
	s.app.Entry = ""
	s.app.Version = "x"

	got := Refusals(s.app.Validate("linux"))

	s.Equal([]string{"name", "version", "entry"}, []string{got[0].Field, got[1].Field, got[2].Field})
	s.Len(got, 3)
}

type loadSuite struct {
	suite.Suite
	dir string
}

func TestLoadSuite(t *testing.T) { suite.Run(t, new(loadSuite)) }

func (s *loadSuite) SetupTest() { s.dir = s.T().TempDir() }

func (s *loadSuite) manifest(content string) string {
	file := filepath.Join(s.dir, ManifestName)
	write(s.T(), file, content)
	return file
}

func (s *loadSuite) TestTheExampleManifestLoadsWithItsDirectory() {
	app, err := Load(filepath.Join("testdata", "hello", ManifestName))

	s.Require().NoError(err)
	abs, err := filepath.Abs(filepath.Join("testdata", "hello"))
	s.Require().NoError(err)
	s.Equal(abs, app.Dir)
	s.Equal("Hello", app.Name)
	s.Equal("hello", app.Executable)
	s.Equal([]Tree{{Dir: "buzz"}, {Dir: "gen/domain", Prefix: "domain"}}, app.Sources)
	s.Equal([]Native{{Package: "example.test/hello/natives", Func: "Modules"}}, app.Natives)
	s.Equal("13.0", app.Darwin.MinimumSystemVersion)
	s.Equal(map[string]any{
		"LSApplicationCategoryType":      "public.app-category.utilities",
		"NSSupportsAutomaticTermination": false,
	}, app.Darwin.Info)
	s.Equal([]string{"Utility"}, app.Linux.Categories)
	s.Require().NoError(app.Validate("darwin"))
	s.Require().NoError(app.Validate("linux"))
}

func (s *loadSuite) TestAMissingManifestIsAnError() {
	_, err := Load(filepath.Join(s.dir, "absent.yaml"))

	s.Require().ErrorContains(err, "absent.yaml")
}

func (s *loadSuite) TestAnUnknownKeyIsRefused() {
	file := s.manifest("api_version: gopherbuzz.package/v1alpha1\nidentifier: x\n")

	_, err := Load(file)

	requireRefusal(s.T(), err, file, "field identifier not found")
}

func (s *loadSuite) TestAKeyOfTheWrongTypeIsRefused() {
	file := s.manifest("sources: buzz\n")

	_, err := Load(file)

	requireRefusal(s.T(), err, file, "cannot unmarshal")
}
