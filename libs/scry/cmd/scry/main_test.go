package main

import (
	"bytes"
	"context"
	"errors"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/clikit/command"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/scry/read"
	"github.com/egladman/magus/libs/scry/record"
)

type sample struct {
	read.Source
}

func (sample) Processes(_ context.Context, filter read.Filter) (record.Listing, error) {
	list := record.Listing{Version: record.ListingVersion}
	for n := 1; n <= 9; n++ {
		id := record.ID{PID: n}
		if filter == nil || filter(id) {
			list.Rows = append(list.Rows, record.Process{
				ID: id, Name: "worker", Args: []string{"worker"},
				Memory: []record.Memory{{Measure: record.MeasureFootprint, Bytes: uint64(n)}},
			})
		}
	}
	return list, nil
}

func (sample) Rights(context.Context) record.Rights {
	return record.Rights{Version: record.RightsVersion, Machine: true, Processes: true}
}

type ViewsSuite struct {
	suite.Suite
	dockerHost string
}

func TestViews(t *testing.T) {
	suite.Run(t, new(ViewsSuite))
}

func (s *ViewsSuite) SetupTest() {
	s.dockerHost = ""
}

func (s *ViewsSuite) run(args ...string) (string, error) {
	var buf bytes.Buffer
	open := func() (read.Source, error) { return sample{}, nil }
	getenv := func(key string) string {
		if key == "DOCKER_HOST" {
			return s.dockerHost
		}
		return ""
	}
	_, err := command.Invoke(s.T().Context(), commands(open, getenv), args, command.Streams{Stdout: &buf, Stderr: io.Discard})
	return buf.String(), err
}

const showText = "7  footprint 7 bytes  resident ?  \"worker\"  \"worker\"\nparent 0  started 0001-01-01T00:00:00Z\nnext scry explain footprint\n"

func (s *ViewsSuite) TestBarePIDShows() {
	got, err := s.run("7")
	s.Require().NoError(err)
	s.Equal(showText, got)
}

func (s *ViewsSuite) TestShow() {
	got, err := s.run("show", "7")
	s.Require().NoError(err)
	s.Equal(showText, got)
}

func (s *ViewsSuite) TestShowJSON() {
	got, err := s.run("-o", "json", "show", "7")
	s.Require().NoError(err)
	var obj map[string]any
	s.Require().NoError(json.Unmarshal([]byte(got), &obj))
	s.NotEmpty(obj["at"])
	s.NotEmpty(obj["platform"])
	delete(obj, "at")
	delete(obj, "platform")
	raw, err := json.Marshal(obj)
	s.Require().NoError(err)
	s.JSONEq(`{
		"api_version":"scry.answer/v1alpha1","kind":"show","error":null,
		"unread":[],"next":[{"command":"scry explain footprint"}],
		"data":{"api_version":"","id":{"pid":7,"started":"0001-01-01T00:00:00Z"},
		"ppid":0,"name":"worker","args":["worker"],"args_masked":false,
		"memory":[{"measure":"footprint","bytes":7,"source":""}]}
	}`, string(raw))
}

func (s *ViewsSuite) TestPsNamesEveryRow() {
	got, err := s.run("ps", "-o", "name", "--all")
	s.Require().NoError(err)
	s.Equal("9\n8\n7\n6\n5\n4\n3\n2\n1\n", got)
}

func (s *ViewsSuite) TestPsElides() {
	got, err := s.run("ps")
	s.Require().NoError(err)
	s.Contains(got, "showing 8 of 9\nnext scry ps --all")
}

func (s *ViewsSuite) TestMissingProcessWritesJSONL() {
	got, err := s.run("show", "-o", "jsonl", "42")
	s.Require().Error(err)
	s.True(json.Valid([]byte(got)))
	s.Contains(got, `"data":null`)
	s.Contains(got, `"message":"process 42 absent or unreadable"`)
}

func (s *ViewsSuite) TestTemplate() {
	got, err := s.run("ps", "-o", "template={{.kind}}")
	s.Require().NoError(err)
	s.Equal("ps", strings.TrimSpace(got))
}

func (s *ViewsSuite) TestDoctorNamesDefaultSocket() {
	got, err := s.run("doctor")
	s.Require().NoError(err)
	s.Contains(got, "unread engine (containers are not read in this build: the selected socket is /var/run/docker.sock, from default)")
}

func (s *ViewsSuite) TestDoctorNamesDockerHostSocket() {
	s.dockerHost = "unix:///run/engine.sock"
	got, err := s.run("doctor")
	s.Require().NoError(err)
	s.Contains(got, "the selected socket is /run/engine.sock, from DOCKER_HOST")
}

func (s *ViewsSuite) TestDoctorReportsRefusedDockerHost() {
	s.dockerHost = "tcp://127.0.0.1:2375"
	got, err := s.run("doctor")
	s.Require().NoError(err)
	s.Contains(got, "unread engine (DOCKER_HOST scheme tcp:// is not read")
}

type NoProcessExecutionSuite struct{ suite.Suite }

// Scry needs only kernel reads, so no production file may start a process.
func TestNoProcessExecution(t *testing.T) {
	suite.Run(t, new(NoProcessExecutionSuite))
}

func (s *NoProcessExecutionSuite) TestNoFileImportsOSExec() {
	err := filepath.WalkDir("../..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			name, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			s.NotEqual("os/exec", name, "%s imports os/exec", path)
		}
		return nil
	})
	s.Require().NoError(err)
}

// StandaloneSuite builds scry from a bare copy of the modules its go.mod
// names. A missing require or replace fails the build here.
type StandaloneSuite struct {
	suite.Suite
	bin string
}

func TestStandalone(t *testing.T) {
	suite.Run(t, new(StandaloneSuite))
}

func (s *StandaloneSuite) SetupSuite() {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		s.T().Skip("no reader for this platform")
	}
	tmp := s.T().TempDir()
	for _, lib := range []string{"scry", "clikit", "reagent", "codec"} {
		s.Require().NoError(os.CopyFS(filepath.Join(tmp, lib), os.DirFS(filepath.Join("../../..", lib))))
	}
	dir := s.T().TempDir()
	s.bin = filepath.Join(dir, "scry")
	build := exec.CommandContext(s.T().Context(), "go", "build", "-o", s.bin, "./cmd/scry")
	build.Dir = filepath.Join(tmp, "scry")
	build.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off")
	log, err := build.CombinedOutput()
	s.Require().NoError(err, "%s", log)
}

// runJSON runs scry with an empty home, so no state outside the copy is read.
func (s *StandaloneSuite) runJSON(args ...string) {
	cmd := exec.CommandContext(s.T().Context(), s.bin, append([]string{"-o", "json"}, args...)...)
	cmd.Dir = s.T().TempDir()
	cmd.Env = []string{"HOME=" + s.T().TempDir(), "PATH=" + filepath.Dir(s.bin)}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	got, err := cmd.Output()
	// A sandbox that grants only named /proc files denies the listing; the
	// process views must then say so instead of answering.
	if _, listErr := os.ReadDir("/proc"); errors.Is(listErr, fs.ErrPermission) && readsProcesses(args) {
		s.Require().Error(err, "scry %v\n%s", args, got)
		s.Contains(string(got), "/proc", "scry %v\n%s", args, stderr.String())
		return
	}
	s.Require().NoError(err, "scry %v\nstderr: %s\nstdout: %s", args, stderr.String(), got)
	s.True(json.Valid(got), "scry %v", args)
}

// readsProcesses reports whether args name a view that lists the process table.
func readsProcesses(args []string) bool {
	if len(args) == 0 {
		return false
	}
	_, err := strconv.Atoi(args[0])
	return err == nil || args[0] == "ps" || args[0] == "show"
}

func (s *StandaloneSuite) TestMachine() { s.runJSON() }

func (s *StandaloneSuite) TestPs() { s.runJSON("ps") }

func (s *StandaloneSuite) TestBarePID() { s.runJSON(strconv.Itoa(os.Getpid())) }

func (s *StandaloneSuite) TestShow() { s.runJSON("show", strconv.Itoa(os.Getpid())) }

func (s *StandaloneSuite) TestExplain() { s.runJSON("explain", "footprint") }

func (s *StandaloneSuite) TestDoctor() { s.runJSON("doctor") }
