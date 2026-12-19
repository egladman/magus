package buf

import "testing"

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
