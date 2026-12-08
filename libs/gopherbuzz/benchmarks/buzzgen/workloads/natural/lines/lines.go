package lines

import (
	"sort"
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/natural/sample"
)

// Index holds the offset each line starts at.
type Index struct {
	text   string
	starts []int
}

func NewIndex(text string) *Index {
	starts := []int{0}
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return &Index{text: text, starts: starts}
}

func (ix *Index) Count() int {
	return len(ix.starts)
}

// LineNumber returns the line holding offset.
func (ix *Index) LineNumber(offset int) int {
	return sort.Search(len(ix.starts), func(i int) bool { return ix.starts[i] > offset }) - 1
}

// Line returns line n without its newline.
func (ix *Index) Line(n int) string {
	end := len(ix.text)
	if n+1 < len(ix.starts) {
		end = ix.starts[n+1] - 1
	}
	return ix.text[ix.starts[n]:end]
}

// Stats is what a status bar and a gutter ask of a document.
type Stats struct {
	Lines   int
	Blank   int
	Longest int
	Words   int
	Indent  int
}

func Measure(text string) Stats {
	var s Stats
	for _, line := range strings.Split(text, "\n") {
		s.Lines++
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			s.Blank++
			continue
		}
		s.Longest = max(s.Longest, len(line))
		s.Words += len(strings.Fields(trimmed))
		s.Indent += len(line) - len(strings.TrimLeft(line, "\t"))
	}
	return s
}

type Input struct {
	Text    string
	Offsets []int
}

func Prepare() *Input {
	text := sample.Source(1500, 9)
	r := sample.NewRand(13)
	offsets := make([]int, 0, 4000)
	for i := 0; i < 4000; i++ {
		offsets = append(offsets, (r.Next(65536)*31+r.Next(4096))%len(text))
	}
	return &Input{Text: text, Offsets: offsets}
}

func Run(in *Input) int {
	ix := NewIndex(in.Text)
	sum := ix.Count()
	for _, offset := range in.Offsets {
		n := ix.LineNumber(offset)
		sum = (sum*31 + n + len(ix.Line(n))) % 1000000007
	}
	s := Measure(in.Text)
	return (sum + s.Lines*7 + s.Blank*11 + s.Longest*13 + s.Words*17 + s.Indent*19) % 1000000007
}
