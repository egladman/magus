//go:build unix

package queue

import (
	"context"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/egladman/magus/internal/proc/spawn"
)

// relayedSignals are the signals a person or a CI runner stops a validation with.
var relayedSignals = []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}

// Relayed runs fn and sends each SIGINT, SIGTERM and SIGHUP this process receives on to
// every process group fn has running. It returns the first signal that arrived, or nil.
// A gate's group would otherwise outlive validate. The caller exits by the signal with
// [Reraise] after its cleanup.
func Relayed(ctx context.Context, fn func(context.Context) error) (os.Signal, error) {
	var (
		mu     sync.Mutex
		groups = map[int]bool{}
		got    os.Signal
	)
	ctx = spawn.WithGroupWatch(ctx, func(pgid int, _ string) func() {
		mu.Lock()
		groups[pgid] = true
		mu.Unlock()
		return func() {
			mu.Lock()
			delete(groups, pgid)
			mu.Unlock()
		}
	})
	sigs := make(chan os.Signal, len(relayedSignals))
	signal.Notify(sigs, relayedSignals...)
	defer signal.Stop(sigs)
	done := make(chan struct{})
	relaying := make(chan struct{})
	go func() {
		defer close(relaying)
		for {
			select {
			case <-done:
				return
			case s := <-sigs:
				mu.Lock()
				if got == nil {
					got = s
				}
				if sig, ok := s.(syscall.Signal); ok {
					for pgid := range groups {
						_ = syscall.Kill(-pgid, sig) // fails only when the group exited before its unwatch ran
					}
				}
				mu.Unlock()
			}
		}
	}()
	err := fn(ctx)
	close(done)
	<-relaying
	mu.Lock()
	defer mu.Unlock()
	return got, err
}

// Reraise ends this process by sig, its default disposition restored, so the parent
// sees the death by signal it sent rather than an exit status. It returns only if sig
// does not end the process.
func Reraise(sig os.Signal) {
	s, ok := sig.(syscall.Signal)
	if !ok {
		return
	}
	signal.Reset(s)
	_ = syscall.Kill(os.Getpid(), s) // undelivered, the caller exits by status as documented
	// Delivery is asynchronous; give it the moment it takes.
	time.Sleep(time.Second)
}
