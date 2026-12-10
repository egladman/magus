package std

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// osModule builds the "os" module matching Buzz's os reference:
// https://buzz-lang.dev/0.5.0/reference/std/os.html
func osModule() vm.Value {
	m := mod()
	m.MapSet("sleep", function("os.sleep", osSleep))
	m.MapSet("time", function("os.time", osTime))
	m.MapSet("env", function("os.env", osEnv))
	m.MapSet("tmpDir", function("os.tmpDir", osTempDir))
	m.MapSet("tmpFilename", function("os.tmpFilename", osTempFilename))
	m.MapSet("exit", function("os.exit", osExit))
	m.MapSet("execute", function("os.execute", osExecute))

	m.MapSet("SocketProtocol", vm.EnumDefValue("SocketProtocol", []string{"tcp", "udp", "ipc"}, nil))

	socketDef := mod()
	socketDef.MapSet("connect", function("Socket.connect", socketConnect))
	m.MapSet("Socket", socketDef)

	serverDef := mod()
	serverDef.MapSet("init", function("TcpServer.init", tcpServerInit))
	m.MapSet("TcpServer", serverDef)

	return m
}

func osSleep(ctx context.Context, args []vm.Value) (vm.Value, error) {
	if len(args) < 1 {
		return vm.Null, fmt.Errorf("os.sleep: requires a double argument (milliseconds)")
	}
	var ms float64
	switch {
	case args[0].IsFloat():
		ms = args[0].AsFloat()
	case args[0].IsInt():
		ms = float64(args[0].AsInt())
	default:
		return vm.Null, fmt.Errorf("os.sleep: argument must be double, got %s", args[0].Kind())
	}
	if ms <= 0 {
		return vm.Null, nil
	}
	timer := time.NewTimer(time.Duration(ms * float64(time.Millisecond)))
	defer timer.Stop()
	select {
	case <-timer.C:
		return vm.Null, nil
	case <-ctx.Done():
		return vm.Null, ctx.Err()
	}
}

func osTime(_ context.Context, _ []vm.Value) (vm.Value, error) {
	return vm.FloatValue(float64(time.Now().UnixMilli())), nil
}

func osEnv(_ context.Context, args []vm.Value) (vm.Value, error) {
	if len(args) < 1 || !args[0].IsString() {
		return vm.Null, fmt.Errorf("os.env: requires a str key argument")
	}
	v, ok := os.LookupEnv(args[0].AsString())
	if !ok {
		return vm.Null, nil
	}
	return vm.StringValue(v), nil
}

func osTempDir(_ context.Context, _ []vm.Value) (vm.Value, error) {
	return vm.StringValue(os.TempDir()), nil
}

func osTempFilename(_ context.Context, args []vm.Value) (vm.Value, error) {
	prefix := "buzz"
	if len(args) >= 1 && args[0].IsString() {
		prefix = args[0].AsString()
	}
	f, err := os.CreateTemp("", prefix+"*")
	if err != nil {
		return vm.Null, fmt.Errorf("os.tmpFilename: %w", err)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name) // return the name only, don't leave the file
	return vm.StringValue(name), nil
}

func osExit(_ context.Context, args []vm.Value) (vm.Value, error) {
	code := 0
	if len(args) >= 1 && args[0].IsInt() {
		n, ok := vm.GoInt(args[0].AsInt())
		if !ok {
			return vm.Null, fmt.Errorf("os.exit: code %d does not fit this build's int", args[0].AsInt())
		}
		code = n
	}
	os.Exit(code)
	return vm.Null, nil // unreachable
}

// probeBins are shell utilities whose entire job is to answer a question the fs module
// answers with a syscall. Spawning one costs a fork and an exec (on the order of a
// thousand times a stat), and the cost is invisible in a profile of the CALLER, because
// process creation is kernel time, not user time.
//
// This is not hypothetical. The magus documentation site used os.execute(["test", "-f",
// ...]) as its file-existence check, and its link-integrity gate ran it for every href on
// every page: about 113,000 forks per build, which was roughly three of the build's three
// minutes forty. Swapping in fs.isFile took it to thirteen seconds.
var probeBins = map[string]string{
	"test":     "fs.exists / fs.isFile / fs.isDir",
	"[":        "fs.exists / fs.isFile / fs.isDir",
	"true":     "a bool literal",
	"false":    "a bool literal",
	"pwd":      "fs.cwd",
	"basename": "fs.basename",
	"dirname":  "fs.dirname",
}

var probeWarnOnce sync.Once

// warnIfProbeBin emits a one-shot warning when os.execute spawns a process to compute
// something the standard library already returns. It never blocks the call: the shell-out
// is valid Buzz, upstream accepts it, and a script may have a reason. One line on stderr
// is enough to make the cost visible without changing what the program does.
func warnIfProbeBin(argv []string) {
	if len(argv) == 0 {
		return
	}
	instead, ok := probeBins[filepath.Base(argv[0])]
	if !ok {
		return
	}
	probeWarnOnce.Do(func() {
		fmt.Fprintf(os.Stderr,
			"buzz: os.execute spawns a process to run %q; use %s instead. "+
				"A fork+exec costs ~1000x a syscall, and it shows up as kernel time, "+
				"so it stays invisible in a profile of your own code.\n",
			argv[0], instead)
	})
}

// Buzz signature: fun execute([str] command) > int !> FileSystemError, UnexpectedError
func osExecute(ctx context.Context, args []vm.Value) (vm.Value, error) {
	if len(args) < 1 || !args[0].IsList() {
		return vm.Null, fmt.Errorf("os.execute: requires a [str] command argument")
	}
	items := args[0].ListItems()
	if len(items) == 0 {
		return vm.Null, fmt.Errorf("os.execute: command list is empty")
	}
	argv := make([]string, len(items))
	for i, it := range items {
		if !it.IsString() {
			return vm.Null, fmt.Errorf("os.execute: command argument %d must be str, got %s", i, it.Kind())
		}
		argv[i] = it.AsString()
	}
	warnIfProbeBin(argv)
	//nolint:gosec -- argv is supplied by the Buzz script; the caller controls what it executes
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = currentWorkingDirectoryFromContext(ctx) // run in the embedder-set cwd ("" inherits the process cwd)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return vm.IntValue(int64(ee.ExitCode())), nil
		}
		return vm.Null, fmt.Errorf("os.execute: %w", err)
	}
	return vm.IntValue(0), nil
}

// For ipc the host is treated as the Unix socket path; port is ignored.
// Buzz signature: static fun connect(SocketProtocol protocol, str host, int port) > Socket
func socketConnect(ctx context.Context, args []vm.Value) (vm.Value, error) {
	if len(args) < 3 {
		return vm.Null, fmt.Errorf("Socket.connect: requires (SocketProtocol, str host, int port)")
	}
	if args[0].Kind() != "enum" {
		return vm.Null, fmt.Errorf("Socket.connect: first argument must be a SocketProtocol enum value")
	}
	if !args[1].IsString() {
		return vm.Null, fmt.Errorf("Socket.connect: host must be str")
	}
	if !args[2].IsInt() {
		return vm.Null, fmt.Errorf("Socket.connect: port must be int")
	}

	protoFull := args[0].String()
	proto := protoFull[strings.LastIndex(protoFull, ".")+1:]
	host := args[1].AsString()
	port := args[2].AsInt()

	if port < 0 || port > 65535 {
		return vm.Null, fmt.Errorf("Socket.connect: port %d out of range [0, 65535]", port)
	}

	var network, address string
	switch proto {
	case "ipc":
		network = "unix"
		address = host // host = socket file path for IPC
	case "udp":
		network = "udp"
		address = fmt.Sprintf("%s:%d", host, port)
	default: // tcp
		network = "tcp"
		address = fmt.Sprintf("%s:%d", host, port)
	}

	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return vm.Null, fmt.Errorf("Socket.connect: %w", err)
	}
	return makeSocketValue(conn), nil
}

// maxSocketReceiveSize bounds a single Socket.receive call's allocation. n is
// script-controlled; 64 MiB is generous for a read buffer while still capping
// a huge or malicious n to one fixed, sane allocation instead of an unchecked one.
const maxSocketReceiveSize = 64 << 20 // 64 MiB

func socketReceive(conn net.Conn, args []vm.Value) (vm.Value, error) {
	n := 1024
	if len(args) >= 1 && args[0].IsInt() {
		v := args[0].AsInt()
		if v < 0 {
			return vm.Null, fmt.Errorf("Socket.receive: n must be >= 0, got %d", v)
		}
		if v > maxSocketReceiveSize {
			return vm.Null, fmt.Errorf("Socket.receive: n must be <= %d, got %d", maxSocketReceiveSize, v)
		}
		n = int(v)
	}
	buf := make([]byte, n)
	count, err := conn.Read(buf)
	if err != nil {
		return vm.Null, fmt.Errorf("Socket.receive: %w", err)
	}
	items := make([]vm.Value, count)
	for i, b := range buf[:count] {
		items[i] = vm.IntValue(int64(b))
	}
	return vm.ListValue(items), nil
}

func makeSocketValue(conn net.Conn) vm.Value {
	m := mod()

	m.MapSet("send", function("Socket.send", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) < 1 || !args[0].IsList() {
			return vm.Null, fmt.Errorf("Socket.send: requires a [int] bytes argument")
		}
		items := args[0].ListItems()
		data := make([]byte, len(items))
		for i, item := range items {
			if !item.IsInt() {
				return vm.Null, fmt.Errorf("Socket.send: list must contain int values")
			}
			data[i] = byte(item.AsInt())
		}
		_, err := conn.Write(data)
		return vm.Null, err
	}))

	m.MapSet("receive", function("Socket.receive", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		return socketReceive(conn, args)
	}))

	m.MapSet("close", function("Socket.close", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.Null, conn.Close()
	}))

	m.MapSet("collect", function("Socket.collect", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.Null, conn.Close()
	}))

	return m
}

// Buzz signature: static fun init(int port, SocketProtocol protocol) > TcpServer
func tcpServerInit(ctx context.Context, args []vm.Value) (vm.Value, error) {
	if len(args) < 2 {
		return vm.Null, fmt.Errorf("TcpServer.init: requires (int port, SocketProtocol protocol)")
	}
	if !args[0].IsInt() {
		return vm.Null, fmt.Errorf("TcpServer.init: port must be int")
	}
	if args[1].Kind() != "enum" {
		return vm.Null, fmt.Errorf("TcpServer.init: second argument must be a SocketProtocol enum value")
	}

	port := args[0].AsInt()
	if port < 0 || port > 65535 {
		return vm.Null, fmt.Errorf("TcpServer.init: port %d out of range [0, 65535]", port)
	}

	protoFull := args[1].String()
	proto := protoFull[strings.LastIndex(protoFull, ".")+1:]

	network := "tcp"
	if proto == "udp" {
		network = "udp"
	}

	ln, err := (&net.ListenConfig{}).Listen(ctx, network, fmt.Sprintf(":%d", port))
	if err != nil {
		return vm.Null, fmt.Errorf("TcpServer.init: %w", err)
	}
	return makeTCPServerValue(ln), nil
}

func makeTCPServerValue(ln net.Listener) vm.Value {
	m := mod()

	m.MapSet("accept", function("TcpServer.accept", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		conn, err := ln.Accept()
		if err != nil {
			return vm.Null, fmt.Errorf("TcpServer.accept: %w", err)
		}
		return makeSocketValue(conn), nil
	}))

	m.MapSet("close", function("TcpServer.close", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.Null, ln.Close()
	}))

	m.MapSet("collect", function("TcpServer.collect", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.Null, ln.Close()
	}))

	return m
}
