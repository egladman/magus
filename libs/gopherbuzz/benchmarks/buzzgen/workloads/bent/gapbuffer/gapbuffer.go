package gapbuffer

import "github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/natural/sample"

type Buffer struct {
	data     []byte
	gapStart int
	gapEnd   int
}

// zeros is make([]byte, n), which is refused.
func zeros(n int) []byte {
	var data []byte
	for range n {
		data = append(data, 0)
	}
	return data
}

func New(text string) *Buffer {
	data := zeros(len(text) + 256)
	for i := 0; i < len(text); i++ {
		data[i] = text[i]
	}
	return &Buffer{data: data, gapStart: len(text), gapEnd: len(data)}
}

func (b *Buffer) Len() int {
	return len(b.data) - (b.gapEnd - b.gapStart)
}

// moveGap puts the hole at pos. copy is refused, so each byte moves by hand.
func (b *Buffer) moveGap(pos int) {
	for b.gapStart > pos {
		b.gapStart--
		b.gapEnd--
		b.data[b.gapEnd] = b.data[b.gapStart]
	}
	for b.gapStart < pos {
		b.data[b.gapStart] = b.data[b.gapEnd]
		b.gapStart++
		b.gapEnd++
	}
}

// grow makes the hole at least n bytes wide.
func (b *Buffer) grow(n int) {
	if b.gapEnd-b.gapStart >= n {
		return
	}
	tail := len(b.data) - b.gapEnd
	data := zeros(len(b.data)*2 + n)
	for i := 0; i < b.gapStart; i++ {
		data[i] = b.data[i]
	}
	for i := 0; i < tail; i++ {
		data[len(data)-tail+i] = b.data[b.gapEnd+i]
	}
	b.gapEnd = len(data) - tail
	b.data = data
}

func (b *Buffer) Insert(pos int, text string) {
	b.grow(len(text))
	b.moveGap(pos)
	for i := 0; i < len(text); i++ {
		b.data[b.gapStart+i] = text[i]
	}
	b.gapStart += len(text)
}

func (b *Buffer) Delete(pos, n int) {
	b.moveGap(pos)
	b.gapEnd += n
}

// Checksum is sample.Checksum over the text. A byte slice to a string is
// refused, so the bytes are folded where they lie.
func (b *Buffer) Checksum() int {
	h := 7
	for i := 0; i < b.gapStart; i++ {
		h = (h*31 + int(b.data[i])) % 1000000007
	}
	for i := b.gapEnd; i < len(b.data); i++ {
		h = (h*31 + int(b.data[i])) % 1000000007
	}
	return h
}

type Input struct {
	Text  string
	Edits []sample.Edit
}

func Prepare() *Input {
	text := sample.Source(600, 3)
	return &Input{Text: text, Edits: sample.Edits(3000, len(text), 5)}
}

func Run(in *Input) int {
	b := New(in.Text)
	for _, e := range in.Edits {
		if e.Delete > 0 {
			b.Delete(e.Pos, e.Delete)
		} else {
			b.Insert(e.Pos, e.Text)
		}
	}
	return (b.Checksum() + b.Len()) % 1000000007
}
