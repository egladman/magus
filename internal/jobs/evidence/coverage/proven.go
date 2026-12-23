package coverage

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// provenFile is the proof store's file under the store directory, beside the coverage
// store.
const provenFile = "proven.jsonl"

// provenAge is how long a proof stays live, as long as the runs it was weighed from.
const provenAge = 14 * 24 * time.Hour

// maxProofsTried bounds the ancestry questions one read asks of the version control.
const maxProofsTried = 8

// verdict is a read that found every file Revision changed verified. A later read of a
// descendant weighs only what changed since. A read that was unknown or left a file
// unverified is never a verdict.
type verdict struct {
	// Workspace is the workspace root relative to its checkout's top level, so every
	// checkout of the repository finds the proof.
	Workspace string `json:"workspace"`
	Revision  string `json:"revision"`
	// Base is the merge base commit the read measured Revision's changes from.
	Base string `json:"base"`
	// Claims is the digest of the declarations that decided which targets claim a file.
	Claims      string `json:"claims"`
	TimestampMs int64  `json:"timestamp_ms"`
}

func (p verdict) storeKey() string { return fmt.Sprintf("%s\x01%s", p.Workspace, p.Revision) }

// claimsDigest names the declarations that decide which targets claim a file. A proof
// holds only while the same digest holds.
func claimsDigest(declared types.TargetPolicyIndex) (string, error) {
	b, err := json.Marshal(declared.Declared)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func provenStore(storeDir string) (lines.Store[verdict], error) {
	return cache.AgedStore(storeDir, provenFile, verdict.storeKey, func(p verdict) time.Time { return time.UnixMilli(p.TimestampMs) }, provenAge)
}

// readProven is every live proof under storeDir, oldest first, none when it holds no store
// yet.
func readProven(storeDir string) ([]verdict, error) {
	store, err := provenStore(storeDir)
	if err != nil {
		return nil, err
	}
	return store.Load()
}

// rememberProof appends p unless the store already holds it.
func rememberProof(ctx context.Context, storeDir string, p verdict) error {
	store, err := provenStore(storeDir)
	if err != nil {
		return err
	}
	return store.Update(ctx, func(held []verdict) []verdict {
		if slices.ContainsFunc(held, func(h verdict) bool { return h.storeKey() == p.storeKey() && h.Base == p.Base }) {
			return nil
		}
		return []verdict{p}
	})
}

// answerFile is the store of finished revision comparisons, beside the coverage store.
const answerFile = "revisions.jsonl"

// answerAge is how long a comparison stays kept. A retry follows within minutes.
const answerAge = 24 * time.Hour

// batchRevisions is how many revisions one git call compares. A call that the deadline
// cuts loses its batch only, and the batches before it are kept.
const batchRevisions = 16

// answer is one finished comparison of Revision with Head over the files Asked digests.
// Paths are those that differ, or with Same those that do not, whichever list is shorter.
type answer struct {
	Revision    string   `json:"revision"`
	Head        string   `json:"head"`
	Asked       string   `json:"asked"`
	Paths       []string `json:"paths,omitempty"`
	Same        bool     `json:"same,omitempty"`
	TimestampMs int64    `json:"timestamp_ms"`
}

func (a answer) storeKey() string { return fmt.Sprintf("%s\x01%s\x01%s", a.Head, a.Revision, a.Asked) }

func answerStore(storeDir string) (lines.Store[answer], error) {
	return cache.AgedStore(storeDir, answerFile, answer.storeKey, func(a answer) time.Time { return time.UnixMilli(a.TimestampMs) }, answerAge)
}

func readAnswers(storeDir string) ([]answer, error) {
	store, err := answerStore(storeDir)
	if err != nil {
		return nil, err
	}
	return store.Load()
}

func keepAnswers(ctx context.Context, storeDir string, fresh []answer) error {
	store, err := answerStore(storeDir)
	if err != nil {
		return err
	}
	return store.Update(ctx, func([]answer) []answer { return fresh })
}

// askedDigest names the files a comparison was made over.
func askedDigest(files []string) string {
	sum := sha256.Sum256([]byte(strings.Join(files, "\x00")))
	return hex.EncodeToString(sum[:])
}

// newAnswer is the answer to comparing revision with head over files, differing being
// the files that differ.
func newAnswer(revision, head string, files, differing []string) answer {
	a := answer{Revision: revision, Head: head, Asked: askedDigest(files), Paths: differing, TimestampMs: time.Now().UnixMilli()}
	if len(differing) > len(files)-len(differing) {
		differ := make(map[string]bool, len(differing))
		for _, f := range differing {
			differ[f] = true
		}
		a.Paths, a.Same = nil, true
		for _, f := range files {
			if !differ[f] {
				a.Paths = append(a.Paths, f)
			}
		}
	}
	return a
}

// differs is the files among asked that the answer says differ.
func (a answer) differs(asked []string) map[string]bool {
	listed := make(map[string]bool, len(a.Paths))
	for _, f := range a.Paths {
		listed[f] = true
	}
	out := make(map[string]bool, len(asked))
	for _, f := range asked {
		if listed[f] != a.Same {
			out[f] = true
		}
	}
	return out
}

// compareRevisions fills ev.differing from kept answers, then from git in batches, widest
// first, keeping each as it finishes. It stops once every file is covered.
func (ev *evidence) compareRevisions(ctx context.Context, compared map[string][]string, files []string) error {
	ev.differing = make(map[string]map[string]bool, len(compared))
	var kept []answer
	if ev.recall != nil {
		var err error
		if kept, err = ev.recall(); err != nil {
			return err
		}
	}
	var pending []string
	for rev, asked := range compared {
		if rev == ev.commit {
			ev.differing[rev] = map[string]bool{}
			continue
		}
		digest := askedDigest(asked)
		if i := slices.IndexFunc(kept, func(a answer) bool { return a.Head == ev.commit && a.Revision == rev && a.Asked == digest }); i >= 0 {
			ev.differing[rev] = kept[i].differs(asked)
			continue
		}
		pending = append(pending, rev)
	}
	slices.SortFunc(pending, func(a, b string) int {
		return cmp.Or(cmp.Compare(len(compared[b]), len(compared[a])), cmp.Compare(a, b))
	})
	todo := make(map[string]bool, len(files))
	for _, f := range files {
		todo[f] = true
	}
	settle := func(settled []string) {
		for _, f := range settled {
			if ctx.Err() != nil {
				return
			}
			if todo[f] && ev.covered(f) {
				delete(todo, f)
			}
		}
	}
	settle(files)
	for len(pending) > 0 && len(todo) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch := pending[:min(len(pending), batchRevisions)]
		pending = pending[len(batch):]
		asked := make(map[string][]string, len(batch))
		for _, rev := range batch {
			asked[rev] = compared[rev]
		}
		got, err := vcs.DifferingPathsByRevision(ctx, ev.driver, ev.root, ev.commit, asked)
		if err != nil {
			return err
		}
		var fresh []answer
		for rev, differing := range got {
			ev.differing[rev] = make(map[string]bool, len(differing))
			for _, p := range differing {
				ev.differing[rev][p] = true
			}
			fresh = append(fresh, newAnswer(rev, ev.commit, compared[rev], differing))
			settle(compared[rev])
		}
		if ev.keep != nil && len(fresh) > 0 {
			if err := ev.keep(ctx, fresh); err != nil {
				slog.WarnContext(ctx, "the finished comparisons were not kept", slog.Any("error", err))
			}
		}
	}
	return nil
}

// workspaceKey is workspace's path from root, as a verdict names it.
func workspaceKey(root, workspace string) string {
	rel, err := filepath.Rel(realPath(root), realPath(workspace))
	if err != nil {
		return filepath.ToSlash(workspace)
	}
	return filepath.ToSlash(rel)
}

// narrowing is which changed files a read still weighs.
type narrowing struct {
	files []string
	// mergeBase is the commit Revision's changes are measured from, empty when the driver
	// names none. Nothing is then proven or kept.
	mergeBase string
}

// narrow drops from changed the files a proven ancestor covers. Every other file is as
// that ancestor held it.
func (in readInput) narrow(ctx context.Context, changed []string, claims string) (narrowing, error) {
	whole := narrowing{files: changed}
	merger, canMerge := in.Driver.(types.TreeMerger)
	if (in.Proven == nil && in.Remember == nil) || !canMerge {
		return whole, nil
	}
	defer jobs.TimeCall(ctx, callverdict)()
	base, ok, err := merger.MergeBase(ctx, in.Root, in.Base, in.Revision)
	if err != nil || !ok {
		return whole, err
	}
	whole.mergeBase = base
	ancestry, canAsk := in.Driver.(types.AncestryReporter)
	if in.Proven == nil || !canAsk {
		return whole, nil
	}
	proofs, err := in.Proven()
	if err != nil {
		return whole, err
	}
	workspace := workspaceKey(in.Root, in.Workspace)
	tried := 0
	for _, p := range slices.Backward(proofs) {
		if p.Workspace != workspace {
			continue
		}
		if p.Claims != claims {
			slog.WarnContext(ctx, "a proof was weighed under other declarations, so every file is weighed", slog.String("revision", p.Revision))
			continue
		}
		if tried++; tried > maxProofsTried {
			break
		}
		files, usable := in.weighedSince(ctx, ancestry, p, base, changed)
		if err := ctx.Err(); err != nil {
			return whole, err
		}
		if usable {
			whole.files = files
			return whole, nil
		}
	}
	return whole, nil
}

// weighedSince is the files of changed that p leaves to weigh. It is false when p proves
// nothing here, and the read then weighs every file.
func (in readInput) weighedSince(ctx context.Context, ancestry types.AncestryReporter, p verdict, base string, changed []string) ([]string, bool) {
	unusable := func(err error) ([]string, bool) {
		slog.WarnContext(ctx, "a proof could not be used", slog.String("revision", p.Revision), slog.Any("error", err))
		return nil, false
	}
	held, err := ancestry.IsAncestor(ctx, in.Root, p.Revision, in.Revision)
	if err != nil {
		return unusable(err)
	}
	if !held {
		return nil, false
	}
	moved, err := in.Driver.RangeFiles(ctx, in.Root, p.Revision, in.Revision, nil)
	if err != nil {
		return unusable(err)
	}
	// With a newer merge base, an untouched file counts here only if p's range held it.
	var proven map[string]bool
	if p.Base != base {
		was, err := in.Driver.RangeFiles(ctx, in.Root, p.Base, p.Revision, nil)
		if err != nil {
			return unusable(err)
		}
		proven = make(map[string]bool, len(was))
		for _, f := range was {
			proven[f] = true
		}
	}
	movedSet := make(map[string]bool, len(moved))
	for _, f := range moved {
		movedSet[f] = true
	}
	var files []string
	for _, f := range changed {
		if movedSet[f] || proven != nil && !proven[f] {
			files = append(files, f)
		}
	}
	return files, true
}
