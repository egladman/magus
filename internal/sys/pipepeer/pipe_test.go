//go:build linux || darwin

package pipepeer

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestHelperSleep is not a test: re-executed with PIPEPEER_HELPER set it is a process
// running this same executable, which is what SameExecutable has to recognize.
func TestHelperSleep(t *testing.T) {
	if os.Getenv("PIPEPEER_HELPER") == "" {
		t.Skip("helper process only")
	}
	time.Sleep(5 * time.Second)
	os.Exit(0)
}

// blockingPipe returns a pipe whose ends are plain blocking descriptors, as a shell
// hands them to a pipeline stage. Close-on-exec, so a child only holds what it is given.
func blockingPipe(t *testing.T) (r, w *os.File) {
	t.Helper()
	var p [2]int
	syscall.ForkLock.RLock()
	err := syscall.Pipe(p[:])
	if err == nil {
		syscall.CloseOnExec(p[0])
		syscall.CloseOnExec(p[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	r, w = os.NewFile(uintptr(p[0]), "r"), os.NewFile(uintptr(p[1]), "w")
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	return r, w
}

func start(t *testing.T, cmd *exec.Cmd) *exec.Cmd {
	t.Helper()
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %v: %v", cmd.Args, err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

func helper(t *testing.T, exe string) *exec.Cmd {
	cmd := exec.Command(exe, "-test.run=^TestHelperSleep$")
	cmd.Env = append(os.Environ(), "PIPEPEER_HELPER=1")
	return cmd
}

func readEnd(t *testing.T, r *os.File) Pipe {
	t.Helper()
	p, err := ReadEnd(os.Getpid(), int(r.Fd()))
	if err != nil {
		t.Fatalf("ReadEnd: %v", err)
	}
	return p
}

func TestPipeWritersFindsTheProcessWritingStdin(t *testing.T) {
	r, w := blockingPipe(t)
	cmd := exec.Command("sleep", "5")
	cmd.Stdout = w
	start(t, cmd)
	_ = w.Close()

	got, err := readEnd(t, r).Writers()
	if err != nil {
		t.Fatalf("Writers: %v", err)
	}
	if !slices.Equal(got, []int{cmd.Process.Pid}) {
		t.Fatalf("Writers() = %v, want [%d]", got, cmd.Process.Pid)
	}
}

func TestPipeWritersFindsEveryWriter(t *testing.T) {
	r, w := blockingPipe(t)
	er, ew := blockingPipe(t)
	cmd := exec.Command("sh", "-c", "sleep 5 & echo $! >&2; wait")
	cmd.Stdout, cmd.Stderr = w, ew
	start(t, cmd)
	_ = w.Close()
	_ = ew.Close()
	line, err := bufio.NewReader(er).ReadString('\n')
	if err != nil {
		t.Fatalf("read child pid: %v", err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("child pid %q: %v", line, err)
	}

	got, err := readEnd(t, r).Writers()
	if err != nil {
		t.Fatalf("Writers: %v", err)
	}
	slices.Sort(got)
	want := []int{cmd.Process.Pid, child}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("Writers() = %v, want the shell and its background child %v", got, want)
	}
}

func TestPipeWritersIgnoresReaders(t *testing.T) {
	r, w := blockingPipe(t)
	writer := exec.Command("sleep", "5")
	writer.Stdout = w
	start(t, writer)
	reader := exec.Command("sleep", "5")
	reader.Stdin = r
	start(t, reader)
	_ = w.Close()

	p := readEnd(t, r)
	got, err := p.Writers()
	if err != nil {
		t.Fatalf("Writers: %v", err)
	}
	if slices.Contains(got, reader.Process.Pid) || !slices.Contains(got, writer.Process.Pid) {
		t.Fatalf("Writers() = %v, want writer %d and never reader %d", got, writer.Process.Pid, reader.Process.Pid)
	}
	if p.WrittenBy(reader.Process.Pid) {
		t.Fatalf("WrittenBy(reader) = true")
	}
}

func TestPipeReadersFindsTheProcessReadingStdout(t *testing.T) {
	r, w := blockingPipe(t)
	reader := exec.Command("sleep", "5")
	reader.Stdin = r
	start(t, reader)
	writer := exec.Command("sleep", "5")
	writer.Stdout = w
	start(t, writer)
	_ = r.Close()

	p, err := WriteEnd(os.Getpid(), int(w.Fd()))
	if err != nil {
		t.Fatalf("WriteEnd: %v", err)
	}
	got, err := p.Readers()
	if err != nil {
		t.Fatalf("Readers: %v", err)
	}
	if !slices.Equal(got, []int{reader.Process.Pid}) {
		t.Fatalf("Readers() = %v, want only reader %d", got, reader.Process.Pid)
	}
	if p.ReadBy(writer.Process.Pid) || p.ReadBy(os.Getpid()) {
		t.Fatalf("ReadBy counted a process holding only the write end")
	}
}

func TestWriteEndRejectsNonPipes(t *testing.T) {
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer devnull.Close()
	if _, err := WriteEnd(os.Getpid(), int(devnull.Fd())); !errors.Is(err, ErrNotPipe) {
		t.Fatalf("WriteEnd(devnull) error = %v, want ErrNotPipe", err)
	}
}

// A re-exec of this test binary with its own argv, run under PIPEPEER_FORK_TWIN, stands
// in for a fork that has not exec'd yet: it sleeps before any test can run.
func init() {
	if os.Getenv("PIPEPEER_FORK_TWIN") == "1" {
		time.Sleep(5 * time.Second)
		os.Exit(0)
	}
}

func TestWriterExec(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r, w := blockingPipe(t)
	writing := func(cmd *exec.Cmd) *exec.Cmd {
		cmd.Stdout = w
		return start(t, cmd)
	}
	twin := exec.Command(exe)
	twin.Args = slices.Clone(os.Args)
	twin.Env = append(os.Environ(), "PIPEPEER_FORK_TWIN=1")
	writing(twin)
	// The same executable with other arguments has exec'd a command of its own.
	other := writing(helper(t, exe))
	// Listed as a writer but no longer holding the pipe, like a launcher that re-ran this
	// executable with its stdout on another pipe.
	notWriting := start(t, helper(t, exe))
	sleeper := writing(exec.Command("sleep", "5"))
	p := readEnd(t, r)

	for _, tc := range []struct {
		name     string
		pid      int
		want     ExecState
		wantArgv []string
	}{
		{"a fork with its parent's executable and argv", twin.Process.Pid, ExecPending, nil},
		{"this executable with its own argv", other.Process.Pid, ExecSame, other.Args},
		{"this executable without the pipe", notWriting.Process.Pid, ExecOther, nil},
		{"another executable", sleeper.Process.Pid, ExecOther, nil},
	} {
		argv, state := p.WriterExec(tc.pid)
		if state != tc.want || !slices.Equal(argv, tc.wantArgv) {
			t.Errorf("WriterExec(%s) = %q, %d; want %q, %d", tc.name, argv, state, tc.wantArgv, tc.want)
		}
	}
}

func TestReadEndRejectsNonPipes(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "plan.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devnull.Close()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	sock := os.NewFile(uintptr(fds[0]), "sock")
	defer sock.Close()
	defer syscall.Close(fds[1])

	for name, f := range map[string]*os.File{"file": file, "devnull": devnull, "socket": sock} {
		if _, err := ReadEnd(os.Getpid(), int(f.Fd())); !errors.Is(err, ErrNotPipe) {
			t.Errorf("ReadEnd(%s) error = %v, want ErrNotPipe", name, err)
		}
	}
}

func TestSameExecutable(t *testing.T) {
	if !SameExecutable(os.Getpid()) {
		t.Fatalf("SameExecutable(self) = false")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	same := start(t, helper(t, exe))
	sleeper := start(t, exec.Command("sleep", "5"))

	// A copy is the same bytes at another path: a different file, so not proof.
	copyPath := filepath.Join(t.TempDir(), "copy.test")
	src, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	dst, err := os.OpenFile(copyPath, os.O_CREATE|os.O_WRONLY, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	_ = src.Close()
	_ = dst.Close()
	copied := start(t, helper(t, copyPath))

	time.Sleep(100 * time.Millisecond)
	if !SameExecutable(same.Process.Pid) {
		t.Errorf("SameExecutable(re-exec of this binary) = false")
	}
	if SameExecutable(sleeper.Process.Pid) {
		t.Errorf("SameExecutable(sleep) = true")
	}
	if SameExecutable(copied.Process.Pid) {
		t.Errorf("SameExecutable(copy at another path) = true")
	}
}

func TestArgsAndParent(t *testing.T) {
	cmd := start(t, exec.Command("sleep", "5"))
	time.Sleep(50 * time.Millisecond)
	args, err := procArgs(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("procArgs: %v", err)
	}
	if !slices.Equal(args, []string{"sleep", "5"}) {
		t.Fatalf("procArgs() = %q, want [sleep 5]", args)
	}
	parent, err := Parent(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("Parent: %v", err)
	}
	if parent != os.Getpid() {
		t.Fatalf("Parent() = %d, want %d", parent, os.Getpid())
	}
}

// A re-exec of this test binary under PIPEPEER_SIDE_THREAD parks its main thread and does
// the named work on others. It writes a byte to stdout once that has begun.
func init() {
	work := os.Getenv("PIPEPEER_SIDE_THREAD")
	if work == "" {
		return
	}
	// init runs on the main thread, so locking it keeps every other goroutine off it.
	runtime.LockOSThread()
	go func() {
		runtime.LockOSThread()
		ready := func() { _, _ = os.Stdout.Write([]byte{0}) }
		switch work {
		case "spin":
			ready()
			for i := 0; ; i++ {
			}
		case "tick":
			ready()
			for {
				time.Sleep(time.Millisecond)
			}
		case "fork":
			cmd := exec.Command("sleep", "30")
			if cmd.Start() == nil {
				ready()
			}
			_ = cmd.Wait()
		case "churn":
			ready()
			for {
				done := make(chan struct{})
				go func() {
					// Returning while locked ends the thread.
					runtime.LockOSThread()
					close(done)
				}()
				<-done
			}
		}
	}()
	time.Sleep(30 * time.Second)
	os.Exit(0)
}

// sideThread starts a process whose main thread is parked while another does work.
func sideThread(t *testing.T, work string) (pid int) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r, w := blockingPipe(t)
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), "PIPEPEER_SIDE_THREAD="+work)
	cmd.Stdout = w
	start(t, cmd)
	_ = w.Close()
	if _, err := io.ReadFull(r, make([]byte, 1)); err != nil {
		t.Fatalf("wait for the %s thread: %v", work, err)
	}
	// The main thread may still be on its way to park.
	time.Sleep(100 * time.Millisecond)
	return cmd.Process.Pid
}

func sample(t *testing.T, pid int) Activity {
	t.Helper()
	a, err := Sample(pid)
	if err != nil {
		t.Fatalf("Sample: %v", err)
	}
	return a
}

func TestSampleSeesARunningSideThread(t *testing.T) {
	pid := sideThread(t, "spin")
	for range 20 {
		if a := sample(t, pid); !a.Runnable {
			t.Fatalf("Sample() = %+v while a thread spins, want Runnable", a)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSampleCountsASideThreadsSteps(t *testing.T) {
	pid := sideThread(t, "tick")
	first := sample(t, pid)
	time.Sleep(100 * time.Millisecond)
	if later := sample(t, pid); later.Switches == first.Switches {
		t.Fatalf("Switches stayed at %d while a thread ticked", first.Switches)
	}
}

func TestSampleSeesASideThreadsChild(t *testing.T) {
	if a := sample(t, sideThread(t, "fork")); !a.Parent {
		t.Fatalf("Sample() = %+v of a process whose second thread forked a child, want Parent", a)
	}
}

// A thread that exits while it is read does not fail the sample.
func TestSampleSurvivesThreadExitRace(t *testing.T) {
	pid := sideThread(t, "churn")
	for range 500 {
		sample(t, pid)
	}
}

func TestSampleFailsForAnExitedProcess(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if a, err := Sample(cmd.Process.Pid); err == nil {
		t.Fatalf("Sample(exited) = %+v, want an error", a)
	}
}

// TestPipeProofSurvivesWriterExitRace scans while writers exit underneath it: a vanished
// process is simply not a writer, never an error.
func TestPipeProofSurvivesWriterExitRace(t *testing.T) {
	for range 100 {
		r, w := blockingPipe(t)
		cmd := exec.Command("true")
		cmd.Stdout = w
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		_ = w.Close()
		p := readEnd(t, r)
		got, err := p.Writers()
		if err != nil {
			t.Fatalf("Writers during exit: %v", err)
		}
		_ = cmd.Wait()
		for _, pid := range got {
			if pid != cmd.Process.Pid {
				t.Fatalf("Writers() = %v names a process that never held the pipe", got)
			}
		}
		if p.WrittenBy(cmd.Process.Pid) {
			t.Fatalf("WrittenBy(exited) = true")
		}
		_ = r.Close()
	}
}
