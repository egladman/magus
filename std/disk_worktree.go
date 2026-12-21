//go:build !wasm

package std

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/egladman/magus/internal/disk"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/types"
)

func diskRoot(ctx context.Context) (string, error) {
	if err := CheckRead(ctx, "."); err != nil {
		return "", err
	}
	name, err := VCSName(ctx)
	if err != nil {
		return "", err
	}
	if name != "git" {
		return "", errors.New("disk: worktree inspection requires Git")
	}
	root, err := VCSRoot(ctx)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(root) {
		return "", errors.New("disk: missing checkout root")
	}
	return root, checkRead(ctx, root)
}

func diskReclaimerFor(ctx context.Context, base string) (*disk.Reclaimer, error) {
	if _, err := diskReclaimerFromContext(ctx, "diskReclaim"); err != nil {
		return nil, err
	}
	if jobs.HasSnapshot(ctx) {
		return nil, errors.New("disk: cannot verify live holders from a pinned job snapshot")
	}
	root, err := diskRoot(ctx)
	if err != nil {
		return nil, err
	}
	if root != types.WorkspaceFromContext(ctx).Root() {
		return nil, errors.New("disk: Git checkout differs from the active workspace")
	}
	cache, err := xdg.CacheDir()
	if err != nil {
		return nil, err
	}
	return &disk.Reclaimer{
		Root: root, Base: base, CacheHome: cache,
		Git: diskGit, Processes: diskProcesses, Usage: diskUsageKiB,
		Stat: diskStat, ReadFile: FsReadFile, Guard: diskGuard,
		Jobs: func(ctx context.Context) (types.JobList, error) {
			return MagusWorkspaceJobs(ctx, types.MagusWorkspace{Root: root})
		},
	}, nil
}

// Keep every invocation on the same sandbox and lease path as vcs.cmd.
// Also grade the worktree or reference a mutation can remove.
func diskGit(ctx context.Context, dir string, args []string) (string, int, error) {
	if err := checkRead(ctx, dir); err != nil {
		return "", 0, err
	}
	if len(args) >= 3 && args[0] == "worktree" && args[1] == "remove" {
		if err := CheckWrite(ctx, args[2]); err != nil {
			return "", 0, err
		}
	}
	if len(args) >= 4 && args[0] == "update-ref" {
		// A linked checkout's .git is a file. Ask the same Git driver
		// where it would write the ref shared by every checkout.
		where, err := VCSCommand(ctx, []string{"rev-parse", "--path-format=absolute", "--git-path", args[3]}, types.VCSCommandOptions{Dir: dir, Quiet: true})
		if err != nil {
			return "", 0, err
		}
		if !filepath.IsAbs(where.Stdout) {
			return "", 0, errors.New("disk: cannot locate the shared branch reference")
		}
		if err := CheckWrite(ctx, where.Stdout); err != nil {
			return "", 0, err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	got, err := VCSCommand(ctx, args, types.VCSCommandOptions{Dir: dir, Quiet: true, AllowFailure: true})
	return got.Stdout, got.Code, err
}

func diskStat(ctx context.Context, path string) (os.FileInfo, error) {
	if err := checkRead(ctx, path); err != nil {
		return nil, err
	}
	return os.Lstat(path)
}

func diskProcesses(ctx context.Context) (string, error) {
	got, err := ProcExec(ctx, "lsof", []string{"-d", "cwd", "-Fpn", "-w"}, "", types.ExecOptions{Quiet: true})
	return got.Stdout, err
}

func diskUsageKiB(ctx context.Context, path string) (int64, error) {
	if err := checkRead(ctx, path); err != nil {
		return 0, err
	}
	got, err := ProcExec(ctx, "du", []string{"-sk", path}, "", types.ExecOptions{Quiet: true})
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(got.Stdout)
	if len(fields) == 0 {
		return 0, fmt.Errorf("disk: du reported no size for %q", path)
	}
	return strconv.ParseInt(fields[0], 10, 64)
}

func diskGuard(ctx context.Context, root, line string) error {
	_, err := runMagusSub(ctx, "shell", []string{line}, types.MagusCommandOptions{Dir: root, Quiet: true})
	return err
}
