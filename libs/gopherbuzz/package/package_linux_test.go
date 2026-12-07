//go:build linux

package pack

import (
	"os"
	"path/filepath"
)

func (s *buildSuite) TestTheResultNamesTheExecutableAndItsDesktopFiles() {
	s.Equal(Result{
		Executable: filepath.Join(s.outDir, "hello"),
		Desktop:    filepath.Join(s.outDir, "test.gopherbuzz.hello.desktop"),
		Icon:       filepath.Join(s.outDir, "test.gopherbuzz.hello.png"),
	}, s.result)
}

func (s *buildSuite) TestTheOutputDirectoryHoldsOnlyItsThreeFiles() {
	entries, err := os.ReadDir(s.outDir)
	s.Require().NoError(err)
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}

	s.Equal([]string{"hello", "test.gopherbuzz.hello.desktop", "test.gopherbuzz.hello.png"}, got)
}

func (s *buildSuite) TestTheExecutableIsExecutable() {
	info, err := os.Stat(s.result.Executable)

	s.Require().NoError(err)
	s.Equal(os.FileMode(0o755), info.Mode().Perm())
}

func (s *buildSuite) TestTheDesktopEntryIsTheRenderedOne() {
	got, err := os.ReadFile(s.result.Desktop)

	s.Require().NoError(err)
	s.Equal(string(s.app.DesktopEntry()), string(got))
}

func (s *buildSuite) TestTheIconIsTheManifestsPNG() {
	want, err := os.ReadFile(filepath.Join(s.app.Dir, "icon.png"))
	s.Require().NoError(err)

	got, err := os.ReadFile(s.result.Icon)

	s.Require().NoError(err)
	s.Equal(want, got)
}
