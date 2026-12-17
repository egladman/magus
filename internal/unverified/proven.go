package unverified

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"path/filepath"
	"slices"
	"time"

	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/types"
)

// ProvenFile is the proof store's file under the store directory, beside the coverage
// store.
const ProvenFile = "proven.jsonl"

// provenAge is how long a proof stays live, as long as the runs it was weighed from.
const provenAge = 14 * 24 * time.Hour

// maxProofsTried bounds the ancestry questions one read asks of the version control.
const maxProofsTried = 8

// Proof is a read that found every file Revision changed verified. A later read of a
// descendant weighs only what changed since. A read that was unknown or left a file
// unverified is never a Proof.
type Proof struct {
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

func (p Proof) storeKey() string { return p.Workspace + "\x01" + p.Revision }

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

func provenStore(storeDir string) (lines.Store[Proof], error) {
	now := time.Now()
	return lines.NewStore(lines.Config[Proof]{
		Path: filepath.Join(storeDir, ProvenFile),
		Perm: 0o644,
		Key:  Proof.storeKey,
		Log:  slog.With(attr.Component("magus")),
	}, lines.WithLive(func(p Proof) bool {
		return now.Sub(time.UnixMilli(p.TimestampMs)) < provenAge
	}))
}

// readProven is every live proof under storeDir, oldest first, none when it holds no store
// yet.
func readProven(storeDir string) ([]Proof, error) {
	store, err := provenStore(storeDir)
	if err != nil {
		return nil, err
	}
	return store.Load()
}

// rememberProof appends p unless the store already holds it.
func rememberProof(ctx context.Context, storeDir string, p Proof) error {
	store, err := provenStore(storeDir)
	if err != nil {
		return err
	}
	return store.Update(ctx, func(held []Proof) []Proof {
		if slices.ContainsFunc(held, func(h Proof) bool { return h.storeKey() == p.storeKey() && h.Base == p.Base }) {
			return nil
		}
		return []Proof{p}
	})
}

// workspaceKey is workspace's path from root, as a Proof names it.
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
	defer jobs.TimeCall(ctx, callProof)()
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
func (in readInput) weighedSince(ctx context.Context, ancestry types.AncestryReporter, p Proof, base string, changed []string) ([]string, bool) {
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
