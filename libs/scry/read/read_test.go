//go:build darwin || linux

package read

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/scry/record"
)

type readerSuite struct {
	suite.Suite
	reader Source
}

func TestReader(t *testing.T) {
	suite.Run(t, new(readerSuite))
}

func (s *readerSuite) SetupTest() {
	r, err := Open()
	s.Require().NoError(err)
	s.reader = r
}

func (s *readerSuite) find(process *os.Process) record.Process {
	rows, err := s.reader.Processes(s.T().Context(), func(id record.ID) bool { return id.PID == process.Pid })
	s.Require().NoError(err)
	s.Require().Len(rows.Rows, 1, "%v", rows.Unread)
	return rows.Rows[0]
}

func (s *readerSuite) footprint(p record.Process) uint64 {
	for _, m := range p.Memory {
		if m.Measure == record.MeasureFootprint {
			s.Require().NotZero(m.Bytes)
			return m.Bytes
		}
	}
	s.FailNow("footprint unread", "%v", p.Unread)
	return 0
}

// processTableDenied reports whether this caller may not list the process
// table, as under a sandbox that grants only named /proc files. It asserts the
// reader says so rather than answering an empty listing.
func (s *readerSuite) processTableDenied() bool {
	if _, err := os.ReadDir("/proc"); !errors.Is(err, fs.ErrPermission) {
		return false
	}
	_, err := s.reader.Processes(s.T().Context(), nil)
	s.ErrorIs(err, fs.ErrPermission)
	rights := s.reader.Rights(s.T().Context())
	s.False(rights.Processes)
	s.NotEmpty(rights.Unread)
	return true
}

func (s *readerSuite) TestSelf() {
	if s.processTableDenied() {
		return
	}
	self, err := os.FindProcess(os.Getpid())
	s.Require().NoError(err)
	defer self.Release()
	p := s.find(self)
	s.Equal(os.Getppid(), p.PPID)
	s.WithinDuration(time.Now(), p.ID.Started, time.Minute)
	s.footprint(p)
	stale := p.ID
	stale.Started = stale.Started.Add(-time.Second)
	_, err = s.reader.Process(s.T().Context(), stale)
	s.Error(err)
}

func (s *readerSuite) TestRootRefused() {
	_, err := Open(WithRoot(s.T().TempDir()))
	s.ErrorContains(err, "reader over a root")
}

func (s *readerSuite) TestMachine() {
	m, err := s.reader.Machine(s.T().Context())
	s.Require().NoError(err)
	s.Require().NotEmpty(m.Memory)
	s.Equal(record.MeasureTotal, m.Memory[0].Measure)
	s.Positive(m.Memory[0].Bytes)
	rights := s.reader.Rights(s.T().Context())
	s.True(rights.Machine)
	if !s.processTableDenied() {
		s.True(rights.Processes)
	}
}

const allocation = 200 << 20

func (s *readerSuite) TestGrowth() {
	if os.Args[len(os.Args)-1] == "allocate" {
		s.allocate()
		return
	}
	if s.processTableDenied() {
		return
	}
	exe, err := os.Executable()
	s.Require().NoError(err)
	cmd := exec.Command(exe, "-test.run=^TestReader$/^TestGrowth$", "--", "--token", "fixture", "allocate")
	input, err := cmd.StdinPipe()
	s.Require().NoError(err)
	output, err := cmd.StdoutPipe()
	s.Require().NoError(err)
	s.Require().NoError(cmd.Start())
	defer func() {
		s.NoError(input.Close())
		s.NoError(cmd.Wait())
	}()
	var ready [1]byte
	_, err = io.ReadFull(output, ready[:])
	s.Require().NoError(err)
	child := s.find(cmd.Process)
	s.Equal(os.Getpid(), child.PPID)
	s.True(child.ArgsMasked, "%v", child.Unread)
	args := strings.Join(child.Args, " ")
	s.Contains(args, "--token <masked 7 chars> allocate")
	s.NotContains(args, "--token fixture")
	before := s.footprint(child)
	_, err = input.Write(ready[:])
	s.Require().NoError(err)
	_, err = io.ReadFull(output, ready[:])
	s.Require().NoError(err)
	after, err := s.reader.Process(s.T().Context(), child.ID)
	s.Require().NoError(err)
	s.InDelta(allocation, float64(s.footprint(after))-float64(before), allocation/10)
}

func (s *readerSuite) allocate() {
	var ready [1]byte
	_, err := os.Stdout.Write(ready[:])
	s.Require().NoError(err)
	_, err = io.ReadFull(os.Stdin, ready[:])
	s.Require().NoError(err)
	data := make([]byte, allocation)
	for i := 0; i < len(data); i += os.Getpagesize() {
		data[i] = 1
	}
	_, err = os.Stdout.Write(ready[:])
	s.Require().NoError(err)
	_, err = io.ReadFull(os.Stdin, ready[:])
	runtime.KeepAlive(data)
	s.ErrorIs(err, io.EOF)
}

func BenchmarkProcesses(b *testing.B) {
	r, err := Open()
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := r.Processes(b.Context(), nil); err != nil {
			b.Fatal(err)
		}
	}
}
