package main

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/egladman/magus/libs/clikit/command"
	"github.com/stretchr/testify/suite"
)

const manifest = `api_version: gopherbuzz.package/v1alpha1
name: Tiny
executable: tiny
bundle_id: test.gopherbuzz.tiny
version: "1.0"
icon: icon.png
entry: app
launcher: gen/launcher
sources:
  - dir: buzz
darwin:
  minimum_system_version: "13.0"
`

type commandSuite struct {
	suite.Suite
	dir    string
	stdout bytes.Buffer
}

func TestCommandSuite(t *testing.T) { suite.Run(t, new(commandSuite)) }

// SetupTest lays out an application with no natives in a module of its own.
func (s *commandSuite) SetupTest() {
	s.stdout.Reset()
	s.dir = s.T().TempDir()
	s.write("buzzpack.yaml", manifest)
	s.write("go.mod", "module example.test/tiny\n\ngo 1.26\n")
	s.write("buzz/app.buzz", "fun main(args: [str]) > void {}\n")
	var icon bytes.Buffer
	s.Require().NoError(png.Encode(&icon, image.NewRGBA(image.Rect(0, 0, 512, 512))))
	s.write("icon.png", icon.String())
}

func (s *commandSuite) write(rel, content string) {
	file := filepath.Join(s.dir, rel)
	s.Require().NoError(os.MkdirAll(filepath.Dir(file), 0o755))
	s.Require().NoError(os.WriteFile(file, []byte(content), 0o600))
}

func (s *commandSuite) invoke(run func(context.Context, opts, io.Writer) error, argv ...string) error {
	_, err := command.Invoke(context.Background(), buzzpackCommand(run), argv,
		command.Streams{Stdin: strings.NewReader(""), Stdout: &s.stdout, Stderr: io.Discard},
		command.WithVersion("buzzpack test"))
	return err
}

// parse returns the opts argv hands to run.
func (s *commandSuite) parse(argv ...string) (opts, error) {
	var got opts
	err := s.invoke(func(_ context.Context, o opts, _ io.Writer) error {
		got = o
		return nil
	}, argv...)
	return got, err
}

func (s *commandSuite) TestWithNoFlagsTheManifestAndOutputTakeTheirDefaults() {
	got, err := s.parse()

	s.Require().NoError(err)
	s.Equal(opts{manifest: "buzzpack.yaml", outDir: "dist"}, got)
}

func (s *commandSuite) TestEveryFlagIsRead() {
	got, err := s.parse("--manifest", "app/pack.yaml", "--out", "build", "--check", "--verbose")

	s.Require().NoError(err)
	s.Equal(opts{manifest: "app/pack.yaml", outDir: "build", check: true, verbose: true}, got)
}

func (s *commandSuite) TestAnOperandIsRefused() {
	_, err := s.parse("buzzpack.yaml")

	s.Require().EqualError(err, `buzzpack takes no argument, got "buzzpack.yaml"`)
}

func (s *commandSuite) TestAMissingManifestFailsTheRun() {
	err := s.invoke(run, "--manifest", filepath.Join(s.dir, "absent.yaml"))

	s.Require().ErrorContains(err, "absent.yaml")
}

func (s *commandSuite) TestCheckOfASoundAppSaysSoAndWritesNothing() {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		s.T().Skip("buzzpack packages for darwin and linux")
	}

	err := s.invoke(run, "--manifest", filepath.Join(s.dir, "buzzpack.yaml"), "--check")

	s.Require().NoError(err)
	s.Equal("Tiny 1.0: nothing to refuse\n", s.stdout.String())
	s.NoDirExists(filepath.Join(s.dir, "gen"))
	s.NoDirExists(filepath.Join(s.dir, "dist"))
}

func (s *commandSuite) TestCheckReportsEachRefusal() {
	s.write("buzzpack.yaml", strings.Replace(manifest, "entry: app", "entry: start", 1))
	s.Require().NoError(os.Remove(filepath.Join(s.dir, "icon.png")))

	err := s.invoke(run, "--manifest", filepath.Join(s.dir, "buzzpack.yaml"), "--check")

	s.Require().ErrorContains(err, `buzzpack: entry: no source has the import path "start"`)
	s.ErrorContains(err, "buzzpack: icon: no such file or directory")
	s.Empty(s.stdout.String())
}

func (s *commandSuite) TestABuildRefusalReachesTheCaller() {
	s.write("buzzpack.yaml", strings.Replace(manifest, "version: \"1.0\"", "version: one", 1))

	err := s.invoke(run, "--manifest", filepath.Join(s.dir, "buzzpack.yaml"), "--out", filepath.Join(s.dir, "dist"))

	s.Require().ErrorContains(err, `buzzpack: version: "one" is not one to three numbers joined by dots`)
	s.NoDirExists(filepath.Join(s.dir, "dist"))
}
