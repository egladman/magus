package main

import (
	"bytes"
	"context"
	"encoding/json"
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

	"github.com/egladman/magus/libs/clikit/command"
	"github.com/egladman/magus/libs/scry/read"
	"github.com/egladman/magus/libs/scry/record"
	"github.com/stretchr/testify/require"
)

type sample struct {
	read.Reader
}

func (sample) Processes(_ context.Context, filter read.Filter) (record.Listing, error) {
	list := record.Listing{Group: record.ListingGroup}
	for n := 1; n <= 9; n++ {
		id := record.ID{PID: n}
		if filter == nil || filter(id) {
			list.Rows = append(list.Rows, record.Process{
				ID: id, Name: "worker", Command: "worker",
				Memory: []record.Memory{{Measure: "footprint", Bytes: uint64(n)}},
			})
		}
	}
	return list, nil
}

func TestViews(t *testing.T) {
	run := func(args ...string) (string, error) {
		var buf bytes.Buffer
		root := commands(func() (read.Reader, error) { return sample{}, nil })
		_, err := command.Invoke(t.Context(), root, args, command.Streams{Stdout: &buf, Stderr: io.Discard})
		return buf.String(), err
	}
	for _, args := range [][]string{{"7"}, {"show", "7"}} {
		got, err := run(args...)
		require.NoError(t, err)
		require.Equal(t, "7  footprint 7 bytes  resident ?  \"worker\"  \"worker\"\nparent 0  started 0001-01-01T00:00:00Z\nnext scry explain footprint\n", got)
	}
	got, err := run("-o", "json", "show", "7")
	require.NoError(t, err)
	var obj map[string]any
	require.NoError(t, json.Unmarshal([]byte(got), &obj))
	require.NotEmpty(t, obj["at"])
	require.NotEmpty(t, obj["platform"])
	delete(obj, "at")
	delete(obj, "platform")
	raw, err := json.Marshal(obj)
	require.NoError(t, err)
	require.JSONEq(t, `{
		"api_version":"scry.answer/v1alpha1","kind":"show","error":null,
		"unread":[],"next":"scry explain footprint",
		"data":{"group":"","id":{"pid":7,"started":"0001-01-01T00:00:00Z"},
		"ppid":0,"name":"worker","command":"worker","args_masked":false,
		"memory":[{"measure":"footprint","bytes":7,"source":""}]}
	}`, string(raw))
	got, err = run("ps", "-o", "name", "--all")
	require.NoError(t, err)
	require.Equal(t, "9\n8\n7\n6\n5\n4\n3\n2\n1\n", got)
	got, err = run("ps")
	require.NoError(t, err)
	require.Contains(t, got, "showing 8 of 9\nnext scry ps --all")
	got, err = run("show", "-o", "jsonl", "42")
	require.Error(t, err)
	require.True(t, json.Valid([]byte(got)))
	require.Contains(t, got, `"data":null`)
	got, err = run("ps", "-o", "template={{.kind}}")
	require.NoError(t, err)
	require.Equal(t, "ps", strings.TrimSpace(got))
}

// Reject process execution entirely in production. The CLI needs only kernel reads.
func TestIndependence(t *testing.T) {
	const root = "github.com/egladman/magus"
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
			if name == "os/exec" || name == root || (strings.HasPrefix(name, root+"/") && !strings.HasPrefix(name, root+"/libs/")) {
				t.Errorf("%s imports %s", path, name)
			}
		}
		return nil
	})
	require.NoError(t, err)
}

func TestStandalone(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no reader for this platform")
	}
	tmp := t.TempDir()
	for _, lib := range []string{"scry", "clikit", "reagent"} {
		require.NoError(t, os.CopyFS(filepath.Join(tmp, lib), os.DirFS(filepath.Join("../../..", lib))))
	}
	bin := t.TempDir()
	path := filepath.Join(bin, "scry")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", path, "./cmd/scry")
	build.Dir = filepath.Join(tmp, "scry")
	build.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off")
	log, err := build.CombinedOutput()
	require.NoError(t, err, "%s", log)
	pid := strconv.Itoa(os.Getpid())
	for _, args := range [][]string{{}, {"ps"}, {pid}, {"show", pid}, {"explain", "footprint"}, {"doctor"}} {
		cmd := exec.CommandContext(t.Context(), path, append([]string{"-o", "json"}, args...)...)
		cmd.Dir = t.TempDir()
		cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + bin}
		got, err := cmd.Output()
		require.NoError(t, err, "scry %v", args)
		require.True(t, json.Valid(got), "scry %v", args)
	}
}
