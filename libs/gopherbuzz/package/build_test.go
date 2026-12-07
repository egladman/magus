package pack

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

// buildSuite packages the example once and asserts on what the build left.
type buildSuite struct {
	suite.Suite
	app    *App
	outDir string
	result Result
	log    bytes.Buffer
}

func TestBuildSuite(t *testing.T) { suite.Run(t, new(buildSuite)) }

func (s *buildSuite) SetupSuite() {
	s.app = example(s.T())
	s.outDir = filepath.Join(s.app.Dir, "dist")
	res, err := Build(context.Background(), s.app, Options{OutDir: s.outDir, Env: buildEnv, Log: &s.log})
	s.Require().NoError(err)
	s.result = res
}

// run executes the packaged application away from its sources.
func (s *buildSuite) run(args ...string) (stdout, stderr string, err error) {
	cmd := exec.Command(s.result.Executable, args...)
	cmd.Dir = s.T().TempDir()
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

func (s *buildSuite) TestTheExecutableRunsItsEntryModule() {
	stdout, stderr, err := s.run()

	s.Require().NoError(err, stderr)
	s.Equal("hello, world! (Hello 1.2.3)\nfrom an asset\n", stdout)
	s.Empty(stderr)
}

func (s *buildSuite) TestTheExecutablePassesItsArgumentsToMain() {
	stdout, stderr, err := s.run("world")

	s.Require().NoError(err, stderr)
	s.Equal("hello, world! (Hello 1.2.3)\nfrom an asset\n", stdout)
}

func (s *buildSuite) TestTheExecutableRunsWithItsSourcesGone() {
	moved := s.T().TempDir()
	exe := filepath.Join(moved, "hello")
	data, err := os.ReadFile(s.result.Executable)
	s.Require().NoError(err)
	s.Require().NoError(os.WriteFile(exe, data, 0o755))
	cmd := exec.Command(exe, "alone")
	cmd.Dir = moved

	stdout, err := cmd.Output()

	s.Require().NoError(err)
	s.Equal("hello, alone! (Hello 1.2.3)\nfrom an asset\n", string(stdout))
}

func (s *buildSuite) TestTheStageHoldsTheGeneratedHost() {
	src, err := os.ReadFile(filepath.Join(s.app.Dir, "gen", "buzzpack", "hello", "main.go"))

	s.Require().NoError(err)
	s.Equal(wantHostSource, string(src))
}

func (s *buildSuite) TestTheStageHoldsAChunkForEverySource() {
	dir := filepath.Join(s.app.Dir, "gen", "buzzpack", "hello", "bundle", "bytecode")

	entries, err := os.ReadDir(dir)

	s.Require().NoError(err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	s.Contains(names, "FORMAT")
	s.Contains(names, "SOURCES")
	s.Len(names, 5)
}

func (s *buildSuite) TestTheExecutableCompilesNothingAtLaunch() {
	_, stderr, err := s.run()

	s.Require().NoError(err)
	s.NotContains(stderr, "precompiled chunk")
}

func (s *buildSuite) TestTheLogNamesThePrecompileBeforeTheBuild() {
	run := strings.Index(s.log.String(), "go run ./gen/buzzpack/hello/precompile ")
	build := strings.Index(s.log.String(), "go build -trimpath -o ")

	s.GreaterOrEqual(run, 0)
	s.Greater(build, run)
}

func (s *buildSuite) TestTheLogNamesTheGoBuild() {
	s.Contains(s.log.String(), "go build -trimpath -o ")
	s.Contains(s.log.String(), " ./gen/buzzpack/hello\n")
}

func (s *buildSuite) TestNoIntermediateFileIsLeftInTheOutputDirectory() {
	s.NoFileExists(filepath.Join(s.outDir, ".hello.buzzpack"))
}

type buildRefusalSuite struct {
	suite.Suite
	app *App
}

func TestBuildRefusalSuite(t *testing.T) { suite.Run(t, new(buildRefusalSuite)) }

func (s *buildRefusalSuite) SetupTest() { s.app = example(s.T()) }

func (s *buildRefusalSuite) build(outDir string, env ...string) error {
	_, err := Build(context.Background(), s.app, Options{OutDir: outDir, Env: append(buildEnv, env...)})
	return err
}

func (s *buildRefusalSuite) TestAnAppThatFailsItsCheckWritesNoStage() {
	s.app.Entry = "start"

	err := s.build(filepath.Join(s.app.Dir, "dist"))

	requireRefusal(s.T(), err, "entry", `no source has the import path "start"`)
	s.NoDirExists(filepath.Join(s.app.Dir, "gen", "buzzpack"))
	s.NoDirExists(filepath.Join(s.app.Dir, "dist"))
}

func (s *buildRefusalSuite) TestAnEmptyOutputDirectoryIsRefused() {
	requireRefusal(s.T(), s.build(""), "out", "is empty")
}

func (s *buildRefusalSuite) TestAnOutputDirectoryInsideTheStageIsRefused() {
	err := s.build(filepath.Join(s.app.Dir, "gen", "buzzpack", "hello", "dist"))

	requireRefusal(s.T(), err, "out", "lies inside the host's stage")
}

func (s *buildRefusalSuite) TestWithNoGoOnPathTheBuildIsRefused() {
	s.T().Setenv("PATH", s.T().TempDir())

	requireRefusal(s.T(), s.build(filepath.Join(s.app.Dir, "dist")), "go", "is not on PATH")
}

func (s *buildRefusalSuite) TestANativeTheModuleLacksFailsWithGosOutput() {
	s.app.Natives[0].Func = "Absent"

	err := s.build(filepath.Join(s.app.Dir, "dist"))

	s.Require().ErrorContains(err, "buzzpack: go run")
	s.ErrorContains(err, "undefined: native0.Absent")
	s.Empty(Refusals(err))
}

func (s *buildRefusalSuite) TestASourceThatDoesNotTypeCheckFailsThePrecompile() {
	write(s.T(), filepath.Join(s.app.Dir, "gen", "domain", "greeting.buzz"), "namespace greeting;\n\nexport fun subject(args: [str]) > str {\n    return 1;\n}\n")

	err := s.build(filepath.Join(s.app.Dir, "dist"))

	s.Require().ErrorContains(err, "buzzpack: go run")
	s.ErrorContains(err, `import "domain/greeting"`)
	s.NoDirExists(filepath.Join(s.app.Dir, "dist", "hello"))
}

func (s *buildRefusalSuite) TestANativeOfTheWrongTypeFailsTheGoBuild() {
	write(s.T(), filepath.Join(s.app.Dir, "natives", "wrong.go"), "package natives\n\nfunc Wrong() string { return \"\" }\n")
	s.app.Natives[0].Func = "Wrong"

	err := s.build(filepath.Join(s.app.Dir, "dist"))

	s.Require().ErrorContains(err, "cannot use native0.Wrong")
}
