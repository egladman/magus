package buf

import (
	"errors"
	"testing"
)

func TestStaleAnchorReturnsErrReleasedAfterSlotReuse(t *testing.T) {
	b := New([]byte("abcdef"))
	stale, err := b.NewAnchor(1, Before)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Release(stale); err != nil {
		t.Fatal(err)
	}
	reused, err := b.NewAnchor(4, Before)
	if err != nil {
		t.Fatal(err)
	}
	if reused.a != stale.a {
		t.Fatalf("slot not reused: %#x, then %#x", uint32(stale.a), uint32(reused.a))
	}
	if _, err := b.Resolve(stale); !errors.Is(err, ErrReleased) {
		t.Fatalf("Resolve of the stale copy: %v, want ErrReleased", err)
	}
	if err := b.Release(stale); !errors.Is(err, ErrReleased) {
		t.Fatalf("Release of the stale copy: %v, want ErrReleased", err)
	}
	if got, err := b.Resolve(reused); err != nil || got != 4 {
		t.Fatalf("reused anchor at %d, %v; want 4", got, err)
	}
}

func TestAnchorKeysRelabel(t *testing.T) {
	b := New([]byte("x"))
	var as []Anchor
	for range 200 {
		a, err := b.NewAnchor(0, Before)
		if err != nil {
			t.Fatal(err)
		}
		as = append(as, a)
	}
	if err := b.apply(edit{Text: "abc"}); err != nil {
		t.Fatal(err)
	}
	for _, a := range as {
		if got, err := b.Resolve(a); err != nil || got != 0 {
			t.Fatalf("anchor at %d, %v; want 0", got, err)
		}
	}
}
