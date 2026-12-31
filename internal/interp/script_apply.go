package interp

import (
	"context"
	"fmt"
	"sync"

	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// applyWatch fails a run whose splice\apply failed, read or not. It wraps the
// replay interceptor, so a replayed answer counts as a live one does.
type applyWatch struct {
	next vm.CallInterceptor

	mu      sync.Mutex // fibers call natives too
	failure string
}

// InterceptCall implements vm.CallInterceptor.
func (w *applyWatch) InterceptCall(ctx context.Context, name string, args []vm.Value, call vm.Callable) (vm.Value, error) {
	var result vm.Value
	var err error
	if w.next != nil {
		result, err = w.next.InterceptCall(ctx, name, args, call)
	} else {
		result, err = call(ctx, args)
	}
	if name == "splice.apply" && err == nil {
		w.note(result)
	}
	return result, err
}

func (w *applyWatch) note(result vm.Value) {
	fields, ok := result.MapView()
	if !ok {
		return
	}
	refusal, _ := fields.MapGet("error")
	diagnostic, ok := refusal.MapView()
	if !ok {
		return
	}
	message, _ := diagnostic.MapGet("message")

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failure == "" {
		w.failure = message.String()
	}
}

// err is the run's failure when any apply in it failed, else nil.
func (w *applyWatch) err(script string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failure == "" {
		return nil
	}
	return fmt.Errorf("%s: a splice\\apply failed: %s\n  splice\\plan(...).refused asks what would be refused without failing the run", script, w.failure)
}
