//go:build !unix

package queue

import (
	"context"
	"os"
)

// Relayed runs fn: a platform without process groups has none to relay a signal to, so
// it returns no signal.
func Relayed(ctx context.Context, fn func(context.Context) error) (os.Signal, error) {
	return nil, fn(ctx)
}

// Reraise does nothing where a process cannot signal itself to death.
func Reraise(os.Signal) {}
