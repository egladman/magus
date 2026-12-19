package buf

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
)

// ErrReleased reports an anchor that was released or never created, which includes
// the zero Anchor.
var ErrReleased = errors.New("buf: anchor released or never created")

// Buffer is a text with anchors. It has one writer: a Buffer is not safe for
// concurrent use.
type Buffer struct {
	rope
	anchors [2]anchorTree // by bias
	version uint64        // counts applied changes that held at least one edit
}

// snapshot is an immutable view of a buffer's text at one version, safe for concurrent
// use. Taking one costs O(1); the buffer copies the nodes it later changes.
type snapshot struct {
	rope
	version uint64
}

// New returns a Buffer holding a copy of text.
func New(text []byte) *Buffer {
	return &Buffer{
		rope:    rope{newTree[chunk, textSum](chunkify(nil, text))},
		anchors: [2]anchorTree{anchorTree{t: newTree[anchorEntry, anchorSum](nil)}, anchorTree{t: newTree[anchorEntry, anchorSum](nil)}},
	}
}

func (b *Buffer) snapshot() snapshot {
	return snapshot{rope{b.t.freeze()}, b.version}
}

// NewAnchor creates an anchor at byte offset off, which must lie in [0, Len]. bias
// decides which side of text later inserted at exactly off the anchor keeps to.
// Release the anchor once unused.
func (b *Buffer) NewAnchor(off int, bias Bias) (Anchor, error) {
	if off < 0 || off > b.Len() {
		return Anchor{}, fmt.Errorf("%w: offset %d in [0, %d]", ErrRange, off, b.Len())
	}
	if bias != Before && bias != After {
		return Anchor{}, fmt.Errorf("buf: invalid bias %d", bias)
	}
	a := anchor(b.anchors[bias].add(off) + 1)
	if bias == After {
		a |= afterBit
	}
	return Anchor{a}, nil
}

// Resolve returns the anchor's current byte offset in O(log n). It returns ErrReleased
// for a released or zero Anchor.
func (b *Buffer) Resolve(a Anchor) (int, error) {
	if a.a == startAnchor {
		return 0, ErrReleased
	}
	return b.resolve(a.a)
}

func (b *Buffer) resolve(a anchor) (int, error) {
	if a == startAnchor {
		return 0, nil
	}
	return b.anchors[a.bias()].resolve(a.slot())
}

// Release frees the anchor; a later NewAnchor may reuse its handle, so drop every copy.
// It returns ErrReleased for a released or zero Anchor.
func (b *Buffer) Release(a Anchor) error {
	if a.a == startAnchor {
		return ErrReleased
	}
	return b.anchors[a.a.bias()].remove(a.a.slot())
}

// Replace replaces bytes [start, end) with text. On error nothing changes.
func (b *Buffer) Replace(start, end int, text string) error {
	return b.apply(edit{Offset: start, Delete: end - start, Text: text})
}

// edit replaces Delete bytes at Offset bytes past Anchor's position with Text.
type edit struct {
	Anchor anchor
	Offset int
	Delete int
	Text   string
}

type span struct {
	start, end int
	edit       int
}

// apply resolves every edit against the current text, then applies them as one change.
// Ranges must not overlap; inserts at one position land in argument order. On error
// nothing is applied.
func (b *Buffer) apply(edits ...edit) error {
	var small [4]span
	spans := small[:0]
	for i, e := range edits {
		at, err := b.resolve(e.Anchor)
		if err != nil {
			return fmt.Errorf("edit %d: %w", i, err)
		}
		s := at + e.Offset
		if e.Delete < 0 || s < 0 || s+e.Delete > b.Len() {
			return fmt.Errorf("edit %d [%d, %d) in [0, %d]: %w", i, s, s+e.Delete, b.Len(), ErrRange)
		}
		spans = append(spans, span{s, s + e.Delete, i})
	}
	slices.SortStableFunc(spans, func(x, y span) int { return cmp.Or(x.start-y.start, x.end-y.end) })
	for i := 1; i < len(spans); i++ {
		if spans[i-1].end > spans[i].start {
			return fmt.Errorf("edits %d and %d overlap", spans[i-1].edit, spans[i].edit)
		}
	}
	for i := len(spans) - 1; i >= 0; i-- {
		sp := spans[i]
		b.replace(sp.start, sp.end, edits[sp.edit].Text)
	}
	if len(spans) > 0 {
		b.version++
	}
	return nil
}

func (b *Buffer) replace(s, e int, text string) {
	if s == e && text == "" {
		return
	}
	b.rope.replace(s, e, text)
	for side := range b.anchors {
		a := &b.anchors[side]
		if e > s {
			a.collapse(s, e)
		}
		if text != "" {
			a.shift(s, Bias(side) == After, len(text))
		}
	}
}
