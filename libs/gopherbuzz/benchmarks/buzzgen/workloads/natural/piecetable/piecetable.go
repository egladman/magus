package piecetable

import (
	"slices"
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/natural/corpus"
)

type piece struct {
	added  bool
	start  int
	length int
}

type Table struct {
	original string
	added    strings.Builder
	pieces   []piece
	length   int
}

func New(text string) *Table {
	return &Table{original: text, pieces: []piece{{start: 0, length: len(text)}}, length: len(text)}
}

func (t *Table) Len() int {
	return t.length
}

// find returns the piece holding offset pos and how far into it pos falls.
func (t *Table) find(pos int) (int, int) {
	for i, p := range t.pieces {
		if pos <= p.length {
			return i, pos
		}
		pos -= p.length
	}
	return len(t.pieces), 0
}

func (t *Table) Insert(pos int, text string) {
	i, within := t.find(pos)
	typed := piece{added: true, start: t.added.Len(), length: len(text)}
	t.added.WriteString(text)
	t.length += len(text)
	if i == len(t.pieces) {
		t.pieces = append(t.pieces, typed)
		return
	}
	p := t.pieces[i]
	// Typing on from the last insert only lengthens its piece.
	if within == p.length && p.added && p.start+p.length == typed.start {
		t.pieces[i].length += typed.length
		return
	}
	switch within {
	case 0:
		t.pieces = slices.Insert(t.pieces, i, typed)
	case p.length:
		t.pieces = slices.Insert(t.pieces, i+1, typed)
	default:
		left := piece{added: p.added, start: p.start, length: within}
		right := piece{added: p.added, start: p.start + within, length: p.length - within}
		t.pieces = slices.Replace(t.pieces, i, i+1, left, typed, right)
	}
}

func (t *Table) Delete(pos, n int) {
	i, within := t.find(pos)
	if i < len(t.pieces) && within == t.pieces[i].length {
		i, within = i+1, 0
	}
	t.length -= n
	for n > 0 && i < len(t.pieces) {
		p := t.pieces[i]
		take := min(n, p.length-within)
		switch {
		case take == p.length:
			t.pieces = slices.Delete(t.pieces, i, i+1)
		case within == 0:
			t.pieces[i] = piece{added: p.added, start: p.start + take, length: p.length - take}
		case within+take == p.length:
			t.pieces[i].length = within
			i++
		default:
			right := piece{added: p.added, start: p.start + within + take, length: p.length - within - take}
			t.pieces[i].length = within
			t.pieces = slices.Insert(t.pieces, i+1, right)
		}
		n -= take
		within = 0
	}
}

func (t *Table) String() string {
	added := t.added.String()
	var out strings.Builder
	for _, p := range t.pieces {
		if p.added {
			out.WriteString(added[p.start : p.start+p.length])
		} else {
			out.WriteString(t.original[p.start : p.start+p.length])
		}
	}
	return out.String()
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
	t := New(in.Text)
	for _, e := range in.Edits {
		if e.Delete > 0 {
			t.Delete(e.Pos, e.Delete)
		} else {
			t.Insert(e.Pos, e.Text)
		}
	}
	return (corpus.Checksum(t.String()) + t.Len()) % 1000000007
}
