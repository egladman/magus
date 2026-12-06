package std

import (
	"context"
	goruntime "runtime"

	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// gcModule builds the "gc" module of Buzz's reference:
// https://buzz-lang.dev/0.5.0/reference/std/gc.html
//
// allocated() reports HeapAlloc, the bytes of live heap objects. It falls after
// a collection; HeapInuse counts whole reserved spans and rarely does.
func gcModule() vm.Value {
	m := mod()
	m.MapSet("allocated", function("gc.allocated", gcAllocated))
	m.MapSet("collect", function("gc.collect", gcCollect))
	return m
}

func gcAllocated(_ context.Context, _ []vm.Value) (vm.Value, error) {
	var ms goruntime.MemStats
	goruntime.ReadMemStats(&ms)
	return vm.IntValue(int64(ms.HeapAlloc)), nil
}

func gcCollect(ctx context.Context, _ []vm.Value) (vm.Value, error) {
	// The interpreter's sweep allocates while it walks its roots. Go's collector
	// runs after it, so that bookkeeping is not read back as growth.
	if running := vm.FromContext(ctx); running != nil {
		if _, err := running.CollectUnreachable(); err != nil {
			return vm.Null, err
		}
	}
	goruntime.GC()
	return vm.Null, nil
}
