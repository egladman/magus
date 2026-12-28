package jobs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/session"
)

// AttentionCaller is who emitted, as the guard's hook envelope and the job store's
// binding say. Lease is the job the caller holds, empty for none, and LeaseFrom how
// magus learned it.
type AttentionCaller struct {
	Origin    job.Origin
	Lease     string
	LeaseFrom job.LeaseSource
}

// errBadNonce reports a name no emission carries.
var errBadNonce = errors.New("not the name of an emission")

// FileEmitted files the emission nonce names in loc's repository on behalf of by, and
// returns the request it raised or withdrew. run resolves the output refs a withdrawal
// cites. Of several calls for one nonce, one files it and the rest fail. An emission that
// is refused, or fails to file, goes back to waiting.
func FileEmitted(ctx context.Context, loc Location, nonce string, by AttentionCaller, run func(context.Context, string) (job.CapturedRun, error)) (sessions.AttentionRequest, error) {
	if !noncePattern.MatchString(nonce) {
		return sessions.AttentionRequest{}, fmt.Errorf("%q: %w", nonce, errBadNonce)
	}
	dir, err := emittedDir(loc.Root)
	if err != nil {
		return sessions.AttentionRequest{}, err
	}
	waiting, claimed := filepath.Join(dir, nonce+emittedExt), filepath.Join(dir, nonce+claimedExt)
	if err := os.Rename(waiting, claimed); err != nil {
		return sessions.AttentionRequest{}, fmt.Errorf("claim the emission: %w", err)
	}
	req, err := fileClaimed(ctx, loc, claimed, by, run)
	if err != nil {
		return sessions.AttentionRequest{}, errors.Join(err, os.Rename(claimed, waiting))
	}
	if err := os.Remove(claimed); err != nil {
		return req, fmt.Errorf("request %s is filed, but its emission stays: %w", req.ID, err)
	}
	return req, nil
}

// fileClaimed files the emission stored at path as by's.
func fileClaimed(ctx context.Context, loc Location, path string, by AttentionCaller, run func(context.Context, string) (job.CapturedRun, error)) (sessions.AttentionRequest, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return sessions.AttentionRequest{}, err
	}
	var e Emission
	if err := json.Unmarshal(body, &e); err != nil {
		return sessions.AttentionRequest{}, fmt.Errorf("read the emission %s: %w", path, err)
	}
	if _, err := emittedID(e.Root, e); err != nil {
		return sessions.AttentionRequest{}, err
	}
	start := session.InvocationStart{Origin: by.Origin, Workspace: e.Root, Lease: by.Lease, LeaseFrom: by.LeaseFrom}
	if e.Raise != nil {
		return raiseAttention(ctx, loc, *e.Raise, start)
	}
	return withdrawAttention(ctx, loc, e.Withdraw, *e.Why, start, run)
}
