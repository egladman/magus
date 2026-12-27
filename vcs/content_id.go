package vcs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// EditedPath is a path the working tree holds unlike a revision. ID is the content id
// the driver's object store would give the tree's bytes, "" when Present is false. Known
// is false for an entry the driver cannot name by content, such as a symlink.
type EditedPath struct {
	Path           string
	ID             string
	Present, Known bool
}

// ContentIdentifier is a driver that names file content by its object id. Two reads of
// the same bytes then compare by id, and no caller reads a body to compare them. Drivers
// without it answer no content ids, and a run over uncommitted edits verifies nothing.
type ContentIdentifier interface {
	// RevisionContentIDs is the object id of each of paths, repository-relative, as rev holds
	// it. A path rev lacks, or holds as a directory, is absent from the map.
	RevisionContentIDs(ctx context.Context, root, rev string, paths []string) (map[string]string, error)
	// EditedContentIDs lists every path the working tree under root holds unlike rev,
	// untracked files included and ignored ones left out.
	EditedContentIDs(ctx context.Context, root, rev string) ([]EditedPath, error)
}

// lsTreeChunk bounds one ls-tree call's argv.
const lsTreeChunk = 512

// RevisionContentIDs implements ContentIdentifier with one ls-tree per lsTreeChunk paths.
func (gitVCS) RevisionContentIDs(ctx context.Context, root, rev string, paths []string) (map[string]string, error) {
	if err := checkRequiredRev(rev); err != nil {
		return nil, err
	}
	ids := make(map[string]string, len(paths))
	for start := 0; start < len(paths); start += lsTreeChunk {
		args := append([]string{"ls-tree", "-z", "--full-tree", rev, "--"}, paths[start:min(start+lsTreeChunk, len(paths))]...)
		out, err := gitExec(ctx, root, gitOpts{Literal: true}, args...).Output()
		if err != nil {
			return nil, fmt.Errorf("git ls-tree %s: %w", rev, gitStderr(err))
		}
		for _, entry := range bytes.Split(out, []byte{0}) {
			meta, path, ok := bytes.Cut(entry, []byte{'\t'})
			if !ok {
				continue
			}
			fields := strings.Fields(string(meta))
			if len(fields) == 3 && fields[1] == "blob" {
				ids[string(path)] = fields[2]
			}
		}
	}
	return ids, nil
}

// EditedContentIDs implements ContentIdentifier. The ids come from hash-object, which
// applies the checkout's clean filters, so a file names the id `git add` would store.
func (gitVCS) EditedContentIDs(ctx context.Context, root, rev string) ([]EditedPath, error) {
	if err := checkRequiredRev(rev); err != nil {
		return nil, err
	}
	tracked, err := gitExec(ctx, root, gitOpts{}, "diff", "--name-only", "-z", "--no-renames", rev, "--").Output()
	if err != nil {
		return nil, fmt.Errorf("git diff %s: %w", rev, gitStderr(err))
	}
	untracked, err := gitExec(ctx, root, gitOpts{}, "ls-files", "-z", "--others", "--exclude-standard").Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", gitStderr(err))
	}
	var edited []EditedPath
	var hashed []int
	var stdin bytes.Buffer
	for _, raw := range bytes.Split(append(tracked, untracked...), []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		e := EditedPath{Path: string(raw)}
		info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(e.Path)))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			e.Known = true
		case err != nil:
			return nil, err
		case info.Mode().IsRegular() && !strings.ContainsAny(e.Path, "\n\r"):
			e.Present = true
			hashed = append(hashed, len(edited))
			stdin.WriteString(e.Path + "\n")
		default:
			e.Present = true
		}
		edited = append(edited, e)
	}
	if len(hashed) == 0 {
		return edited, nil
	}
	out, err := gitOutput(ctx, root, gitOpts{Stdin: stdin.Bytes()}, "hash-object", "--stdin-paths")
	if err != nil {
		return nil, fmt.Errorf("git hash-object: %w", err)
	}
	ids := strings.Split(out, "\n")
	if len(ids) != len(hashed) {
		return nil, fmt.Errorf("git hash-object named %d ids for %d paths", len(ids), len(hashed))
	}
	for i, at := range hashed {
		edited[at].ID, edited[at].Known = ids[i], true
	}
	return edited, nil
}
