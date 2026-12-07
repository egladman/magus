package gapbuffer

import "github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/natural/corpus"

type Buffer struct {
	data     []byte
	gapStart int
	gapEnd   int
}

func New(text string) *Buffer {
	data := make([]byte, len(text)+256)
	copy(data, text)
	return &Buffer{data: data, gapStart: len(text), gapEnd: len(data)}
}

func (b *Buffer) Len() int {
	return len(b.data) - (b.gapEnd - b.gapStart)
}

// moveGap puts the hole at pos.
func (b *Buffer) moveGap(pos int) {
	if pos < b.gapStart {
		n := b.gapStart - pos
		copy(b.data[b.gapEnd-n:b.gapEnd], b.data[pos:b.gapStart])
		b.gapStart -= n
		b.gapEnd -= n
	} else if pos > b.gapStart {
		n := pos - b.gapStart
		copy(b.data[b.gapStart:], b.data[b.gapEnd:b.gapEnd+n])
		b.gapStart += n
		b.gapEnd += n
	}
}

// grow makes the hole at least n bytes wide.
func (b *Buffer) grow(n int) {
	if b.gapEnd-b.gapStart >= n {
		return
	}
	tail := len(b.data) - b.gapEnd
	data := make([]byte, len(b.data)*2+n)
	copy(data, b.data[:b.gapStart])
	copy(data[len(data)-tail:], b.data[b.gapEnd:])
	b.gapEnd = len(data) - tail
	b.data = data
}

func (b *Buffer) Insert(pos int, text string) {
	b.grow(len(text))
	b.moveGap(pos)
	copy(b.data[b.gapStart:], text)
	b.gapStart += len(text)
}

func (b *Buffer) Delete(pos, n int) {
	b.moveGap(pos)
	b.gapEnd += n
}

func (b *Buffer) String() string {
	return string(b.data[:b.gapStart]) + string(b.data[b.gapEnd:])
}

type Input struct {
	Text  string
	Edits []corpus.Edit
}

func Prepare() *Input {
	text := corpus.Source(600, 3)
	return &Input{Text: text, Edits: corpus.Edits(3000, len(text), 5)}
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
	return (corpus.Checksum(b.String()) + b.Len()) % 1000000007
}
