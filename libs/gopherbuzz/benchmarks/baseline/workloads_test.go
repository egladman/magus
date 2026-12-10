package baseline

import (
	"context"
	"fmt"
	"slices"
	"testing"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// renderSizes are a status area, a file's worth and a project's worth of lines.
var renderSizes = []int{50, 1000, 10000}

const lines = 10000

// newSession returns a collecting session with the workloads loaded. A
// default session keeps every str until it closes.
func newSession(tb testing.TB) *buzz.Session {
	tb.Helper()
	ctx := context.Background()
	s := buzz.NewSession(ctx, buzz.WithCollection())
	if err := s.Exec(ctx, Source); err != nil {
		tb.Fatal(err)
	}
	return s
}

func call(tb testing.TB, s *buzz.Session, name string, args ...vm.Value) vm.Value {
	tb.Helper()
	v, err := s.CallValue(context.Background(), s.GetGlobal(name), args)
	if err != nil {
		tb.Fatal(err)
	}
	return v
}

// input calls name once and pins the result, so the session keeps it between
// the timed calls.
func input(tb testing.TB, s *buzz.Session, name string, args ...vm.Value) vm.Value {
	tb.Helper()
	v := call(tb, s, name, args...)
	pin := s.Pin(v)
	tb.Cleanup(pin.Release)
	return v
}

func buzzStarts(v vm.Value) []int {
	items := v.ListItems()
	starts := make([]int, len(items))
	for i, item := range items {
		starts[i] = int(item.AsInt())
	}
	return starts
}

// agree fails tb unless Buzz and Go give one answer for every workload at n.
func agree(tb testing.TB, s *buzz.Session, n int) {
	tb.Helper()
	diags := MakeDiags(n)
	want := Render(diags)
	if got := RenderByHand(diags); got != want {
		tb.Fatalf("RenderByHand(%d) differs from Render", n)
	}
	buzzDiags := input(tb, s, "makeDiags", vm.IntValue(int64(n)))
	page := input(tb, s, "render", buzzDiags)
	if page.AsString() != want {
		tb.Fatalf("render(%d) differs between Buzz and Go", n)
	}
	if got := call(tb, s, "gutter", vm.IntValue(int64(n))).AsInt(); got != int64(Gutter(n)) {
		tb.Fatalf("gutter(%d) = %d in Buzz, %d in Go", n, got, Gutter(n))
	}
	if got := buzzStarts(call(tb, s, "lineStarts", page)); !slices.Equal(got, LineStarts(want)) {
		tb.Fatalf("lineStarts(%d) differs between Buzz and Go", n)
	}
}

func TestAgree(t *testing.T) {
	s := newSession(t)
	for _, n := range append([]int{0, 1, 13}, renderSizes...) {
		agree(t, s, n)
	}
}

// TestNextSeed pins the sequence to the 64-bit formula the workloads began
// with, which overflows a 32-bit int.
func TestNextSeed(t *testing.T) {
	first := []int{595905506, 1558712219, 1360467068, 1055914179, 1656456622, 1558971822}
	seed, wide := 12345, int64(12345)
	for i := range 100000 {
		seed = nextSeed(seed)
		wide = (wide*48271 + 11) % 2147483647
		if int64(seed) != wide {
			t.Fatalf("step %d: got %d, want %d", i, seed, wide)
		}
		if i < len(first) && seed != first[i] {
			t.Fatalf("step %d: got %d, want %d", i, seed, first[i])
		}
	}
}

// TestRenderTwice checks that a second call leaves the first result alone:
// the Buzz side grows its page in place while it builds one.
func TestRenderTwice(t *testing.T) {
	s := newSession(t)
	diags := input(t, s, "makeDiags", vm.IntValue(1000))
	first := input(t, s, "render", diags)
	want := Render(MakeDiags(1000))
	second := call(t, s, "render", diags)
	if first.AsString() != want || second.AsString() != want {
		t.Fatal("a render changed between two calls")
	}
}

// timed runs fn as the benchmark. It also reports the CPU time the process
// spent per call, which a busy machine disturbs less than the clock.
func timed(b *testing.B, fn func()) {
	b.ReportAllocs()
	start := cpuTime()
	for b.Loop() {
		fn()
	}
	b.ReportMetric(float64(cpuTime()-start)/float64(b.N), "cpu-ns/op")
}

func BenchmarkRender(b *testing.B) {
	s := newSession(b)
	for _, n := range renderSizes {
		agree(b, s, n)
		diags := MakeDiags(n)
		buzzDiags := input(b, s, "makeDiags", vm.IntValue(int64(n)))
		b.Run(fmt.Sprintf("lines=%d/impl=go", n), func(b *testing.B) {
			timed(b, func() { _ = Render(diags) })
		})
		b.Run(fmt.Sprintf("lines=%d/impl=buzz", n), func(b *testing.B) {
			timed(b, func() { call(b, s, "render", buzzDiags) })
		})
		b.Run(fmt.Sprintf("lines=%d/impl=go-by-hand", n), func(b *testing.B) {
			timed(b, func() { _ = RenderByHand(diags) })
		})
	}
}

func BenchmarkGutter(b *testing.B) {
	s := newSession(b)
	agree(b, s, lines)
	b.Run("impl=go", func(b *testing.B) {
		timed(b, func() { _ = Gutter(lines) })
	})
	b.Run("impl=buzz", func(b *testing.B) {
		timed(b, func() { call(b, s, "gutter", vm.IntValue(lines)) })
	})
}

func BenchmarkLineStarts(b *testing.B) {
	s := newSession(b)
	agree(b, s, lines)
	text := Render(MakeDiags(lines))
	buzzText := input(b, s, "render", input(b, s, "makeDiags", vm.IntValue(lines)))
	b.Run("impl=go", func(b *testing.B) {
		timed(b, func() { _ = LineStarts(text) })
	})
	b.Run("impl=buzz", func(b *testing.B) {
		timed(b, func() { call(b, s, "lineStarts", buzzText) })
	})
}
