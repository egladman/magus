package vcstest

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Run runs a backend's command in dir and fails t when it does.
func Run(t testing.TB, dir, bin string, args ...string) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v\n%s", bin, args, err, out)
	}
}

// Write writes body to name under dir, making its parents.
func Write(t testing.TB, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Init creates a repository of backend ("git", "hg", "sl" or "jj") in dir with
// one commit holding files, and leaves a clean working copy.
func Init(t testing.TB, backend, dir string, files map[string]string) {
	t.Helper()
	if _, err := exec.LookPath(backend); err != nil {
		t.Skipf("%s not available", backend)
	}
	switch backend {
	case "git":
		Run(t, dir, "git", "init", "-q")
		for _, kv := range [][2]string{{"user.name", "test"}, {"user.email", "test@example.com"}, {"gc.auto", "0"}, {"maintenance.auto", "false"}} {
			Run(t, dir, "git", "config", kv[0], kv[1])
		}
	case "jj":
		Run(t, dir, "jj", "git", "init")
	default:
		Run(t, dir, backend, "init")
	}
	for name, body := range files {
		Write(t, dir, name, body)
	}
	Commit(t, backend, dir, "init")
}

// Commit records everything in dir's working copy, new files included, and
// leaves it clean.
func Commit(t testing.TB, backend, dir, message string) {
	t.Helper()
	switch backend {
	case "git":
		Run(t, dir, "git", "add", "-A")
		Run(t, dir, "git", "commit", "-q", "-m", message)
	case "hg":
		Run(t, dir, "hg", "commit", "--addremove", "-m", message, "-u", "test")
	case "sl":
		Run(t, dir, "sl", "commit", "--addremove", "-m", message, "-u", "test")
	case "jj":
		// The working copy is itself a commit, so closing it is what cleans it.
		Run(t, dir, "jj", "commit", "-m", message)
	default:
		t.Fatalf("unknown backend %q", backend)
	}
}

// AddCheckout makes dir a second checkout of the repository at root: a git
// worktree, an hg share or a jj workspace. Sapling has none.
func AddCheckout(t testing.TB, backend, root, dir string) {
	t.Helper()
	switch backend {
	case "git":
		Run(t, root, "git", "worktree", "add", "-q", "-b", filepath.Base(dir), dir)
	case "hg":
		Run(t, root, "hg", "--config", "extensions.share=", "share", root, dir)
	case "jj":
		Run(t, root, "jj", "workspace", "add", dir)
	default:
		t.Fatalf("%s has no second checkout", backend)
	}
}
