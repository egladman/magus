package replace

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
		Text:  corpus.Source(1500, 27),
		Words: []string{"buffer", "cursor", "token", "render", "layout", "return", "state", "undo"},
	}
}

// Rename replaces every occurrence of from, inside longer words too.
func Rename(text, from, to string) string {
	return strings.ReplaceAll(text, from, to)
}

// Reindent turns each tab into four spaces and ends every line with CRLF.
func Reindent(text string) string {
	spaced := strings.ReplaceAll(strings.TrimSpace(text), "\t", "    ")
	return strings.Join(strings.Split(spaced, "\n"), "\r\n")
}

// Run is replace-all, case change and reindent over one document: work a
// whole text at a time, with no loop over its bytes.
func Run(in *Input) int {
	sum := 0
	text := in.Text
	for _, word := range in.Words {
		upper := strings.ToUpper(word)
		text = Rename(text, word, upper)
		sum = (sum*31 + len(text) + strings.Index(text, upper)) % 1000000007
		if strings.Contains(strings.ToLower(text), word+"s") {
			sum++
		}
	}
	text = Reindent(text)
	return (sum*31 + len(text) + corpus.Checksum(text[:64])) % 1000000007
}
