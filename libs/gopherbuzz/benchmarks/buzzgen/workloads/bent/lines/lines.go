package lines

import (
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
	// bent: sort.Search is refused, so the binary search is written out.
	low, high := 0, len(ix.starts)
	for low < high {
		mid := (low + high) / 2
		if ix.starts[mid] > offset {
			high = mid
		} else {
			low = mid + 1
		}
	}
	return low - 1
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

// words is len(strings.Fields(text)), which is refused. The text is ASCII.
func words(text string) int {
	n := 0
	inside := false
	for i := 0; i < len(text); i++ {
		space := text[i] == ' ' || text[i] == '\t'
		if !space && !inside {
			n++
		}
		inside = !space
	}
	return n
}

// tabs counts the leading tabs, since strings.TrimLeft is refused.
func tabs(line string) int {
	n := 0
	for n < len(line) && line[n] == '\t' {
		n++
	}
	return n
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
		// bent: max over a field and a call is refused.
		if len(line) > s.Longest {
			s.Longest = len(line)
		}
		s.Words += words(trimmed)
		s.Indent += tabs(line)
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
