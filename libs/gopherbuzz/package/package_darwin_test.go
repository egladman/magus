//go:build darwin

package pack

import (
	"os"
	"os/exec"
	"path/filepath"
)

func (s *buildSuite) codesign(args ...string) (string, error) {
	out, err := exec.Command("codesign", args...).CombinedOutput()
	return string(out), err
}

func (s *buildSuite) TestTheResultNamesTheBundleAndWhatLiesInIt() {
	bundle := filepath.Join(s.outDir, "Hello.app")

	s.Equal(Result{
		Bundle:     bundle,
		Executable: filepath.Join(bundle, "Contents", "MacOS", "hello"),
		Icon:       filepath.Join(bundle, "Contents", "Resources", "hello.icns"),
	}, s.result)
}

func (s *buildSuite) TestTheBundleHoldsOnlyItsFourEntries() {
	var got []string
	err := filepath.WalkDir(s.result.Bundle, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(s.result.Bundle, path)
			got = append(got, rel)
		}
		return err
	})

	s.Require().NoError(err)
	s.ElementsMatch([]string{
		"Contents/Info.plist",
		"Contents/MacOS/hello",
		"Contents/Resources/hello.icns",
		"Contents/_CodeSignature/CodeResources",
	}, got)
}

func (s *buildSuite) TestTheInfoPlistIsTheRenderedOneAndLints() {
	file := filepath.Join(s.result.Bundle, "Contents", "Info.plist")
	got, err := os.ReadFile(file)
	s.Require().NoError(err)

	s.Equal(wantInfoPlist, string(got))
	out, err := exec.Command("plutil", "-lint", file).CombinedOutput()
	s.Require().NoError(err, string(out))
}

func (s *buildSuite) TestTheExecutableIsExecutable() {
	info, err := os.Stat(s.result.Executable)

	s.Require().NoError(err)
	s.Equal(os.FileMode(0o755), info.Mode().Perm())
}

func (s *buildSuite) TestTheIconIsAnIcns() {
	data, err := os.ReadFile(s.result.Icon)

	s.Require().NoError(err)
	s.Equal("icns", string(data[:4]))
}

func (s *buildSuite) TestTheBundleIsSignedAdHocUnderItsBundleID() {
	out, err := s.codesign("--verify", "--deep", "--strict", "--verbose=2", s.result.Bundle)
	s.Require().NoError(err, out)

	out, err = s.codesign("--display", "--verbose=2", s.result.Bundle)

	s.Require().NoError(err, out)
	s.Contains(out, "Identifier=test.gopherbuzz.hello\n")
	s.Contains(out, "Signature=adhoc\n")
	s.Contains(out, "Info.plist entries=13\n")
}

func (s *buildSuite) TestAChangedBundleNoLongerVerifies() {
	changed := filepath.Join(s.T().TempDir(), "Hello.app")
	s.Require().NoError(os.CopyFS(changed, os.DirFS(s.result.Bundle)))
	out, err := s.codesign("--verify", "--deep", "--strict", changed)
	s.Require().NoError(err, out)
	plist := filepath.Join(changed, "Contents", "Info.plist")
	s.Require().NoError(os.WriteFile(plist, []byte(wantInfoPlist+"\n"), 0o644))

	out, err = s.codesign("--verify", "--deep", "--strict", changed)

	s.Require().Error(err)
	s.Contains(out, "invalid Info.plist")
}

func (s *buildSuite) TestASecondBuildReplacesTheBundle() {
	stray := filepath.Join(s.result.Bundle, "Contents", "Resources", "stray.txt")
	s.Require().NoError(os.WriteFile(stray, []byte("left over"), 0o644))

	res, err := Build(s.T().Context(), s.app, Options{OutDir: s.outDir, Env: buildEnv})

	s.Require().NoError(err)
	s.Equal(s.result, res)
	s.NoFileExists(stray)
	out, err := s.codesign("--verify", "--deep", "--strict", s.result.Bundle)
	s.Require().NoError(err, out)
}
