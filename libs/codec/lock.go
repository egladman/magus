package codec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// LockWait is the bound a small-file read-modify-write waits for its lock: such a
// rewrite takes milliseconds, so a holder past this is stuck rather than busy.
const LockWait = 10 * time.Second

// lockRetryDelay is how often a blocked acquisition re-polls.
const lockRetryDelay = 20 * time.Millisecond

// errLockHeld is what tryLock answers when another holder has the lock.
var errLockHeld = errors.New("lock held")

// LockHeldError is [WithLock] giving up because another holder kept the lock at Path
// for the whole Wait. A zero Wait means the one try found it held.
type LockHeldError struct {
	Path string
	Wait time.Duration
}

func (e *LockHeldError) Error() string {
	return fmt.Sprintf("codec: another process has held the lock at %s for more than %s,"+
		" the lock is an OS file lock and is released the moment its holder exits", e.Path, e.Wait)
}

// WithLock creates the directory and lock file as needed and runs fn only under
// an exclusive advisory lock on path. The kernel releases it on exit. Calls
// exclude each other even in one process, so fn must never reacquire it.
//
// The lock matches github.com/gofrs/flock on Unix (flock) and Windows
// (LockFileEx on byte zero). Wait until ctx ends or wait expires, whichever
// comes first. Expiry returns a [*LockHeldError]. Zero wait tries once.
func WithLock(ctx context.Context, path string, wait time.Duration, fn func() error) (err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("lock %s: %w", path, err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("lock %s: %w", path, err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("codec: close %s: %w", path, cerr))
		}
	}()
	if err := acquire(ctx, f, path, wait); err != nil {
		return err
	}
	defer func() {
		if uerr := unlock(f); uerr != nil {
			err = errors.Join(err, fmt.Errorf("unlock %s: %w", path, uerr))
		}
	}()
	return fn()
}

// acquire takes the lock on f, polling until wait or ctx ends.
func acquire(ctx context.Context, f *os.File, path string, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	ticker := time.NewTicker(lockRetryDelay)
	defer ticker.Stop()
	for {
		err := tryLock(f)
		if err == nil {
			return nil
		}
		if !errors.Is(err, errLockHeld) {
			return fmt.Errorf("lock %s: %w", path, err)
		}
		if !time.Now().Before(deadline) {
			return &LockHeldError{Path: path, Wait: wait}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("codec: cancelled while waiting for the lock at %s: %w", path, ctx.Err())
		case <-ticker.C:
		}
	}
}
