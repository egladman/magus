package search

import (
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/natural/corpus"
)

type Input struct {
	Text  string
	Words []string
}

func Prepare() *Input {
	return &Input{
		Text:  corpus.Source(1500, 31),
		Words: []string{"buffer", "cursor", "return", "layout", "theme", "undo", "func", "state"},
	}
}

// FindAll returns the offset of every occurrence of word, left to right.
// Occurrences do not overlap.
func FindAll(text, word string) []int {
	var found []int
	pos := 0
	for {
		i := strings.Index(text[pos:], word)
		if i < 0 {
			return found
		}
		found = append(found, pos+i)
		pos += i + len(word)
	}
}

func Run(in *Input) int {
	sum := 0
	for _, word := range in.Words {
		for _, at := range FindAll(in.Text, word) {
			sum = (sum*31 + at) % 1000000007
		}
	}
	return sum
}
