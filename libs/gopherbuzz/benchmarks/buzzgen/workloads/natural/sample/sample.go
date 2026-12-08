package sample

import (
	"fmt"
	"strings"
)

// Rand is a small linear congruential generator. Its products stay far inside
// 48 bits, so Go and Buzz step it alike.
type Rand struct {
	state int
}

func NewRand(seed int) *Rand {
	return &Rand{state: seed % 65537}
}

// Next returns a value in [0, n).
func (r *Rand) Next(n int) int {
	r.state = (r.state*75 + 74) % 65537
	return r.state % n
}

var words = []string{
	"buffer", "cursor", "line", "index", "token", "span", "view", "frame",
	"match", "score", "piece", "gap", "edit", "undo", "mark", "range",
	"scan", "parse", "render", "layout", "theme", "key", "event", "state",
}

var keywords = []string{"func", "return", "if", "else", "for", "var", "const", "type"}

// Word picks one word.
func Word(r *Rand) string {
	return words[r.Next(len(words))]
}

// Identifier joins one to three words in camel case.
func Identifier(r *Rand) string {
	name := Word(r)
	for n := r.Next(3); n > 0; n-- {
		w := Word(r)
		name += strings.ToUpper(w[:1]) + w[1:]
	}
	return name
}

// Source writes lines of text shaped like a program: declarations, calls,
// numbers, quoted strings and comments.
func Source(lines, seed int) string {
	r := NewRand(seed)
	var b strings.Builder
	for i := 0; i < lines; i++ {
		switch r.Next(6) {
		case 0:
			b.WriteString(fmt.Sprintf("func %s(%s, %s int) int {\n", Identifier(r), Word(r), Word(r)))
		case 1:
			b.WriteString(fmt.Sprintf("\t%s := %s + %d // %s the %s\n", Word(r), Identifier(r), r.Next(1000), Word(r), Word(r)))
		case 2:
			b.WriteString(fmt.Sprintf("\tif %s < %d {\n\t\treturn %s(%s)\n\t}\n", Word(r), r.Next(100), Identifier(r), Word(r)))
		case 3:
			b.WriteString(fmt.Sprintf("\t%s = \"%s %s\"\n", Identifier(r), Word(r), Word(r)))
		case 4:
			b.WriteString(fmt.Sprintf("\t%s %s = %s.%s(%d, %d)\n", keywords[r.Next(len(keywords))], Word(r), Word(r), Identifier(r), r.Next(64), r.Next(4096)))
		default:
			b.WriteString("}\n\n")
		}
	}
	return b.String()
}

// Paths returns n file paths, two folders deep.
func Paths(n, seed int) []string {
	r := NewRand(seed)
	paths := make([]string, 0, n)
	for i := 0; i < n; i++ {
		paths = append(paths, fmt.Sprintf("%s/%s/%s_%s.go", Word(r), Identifier(r), Word(r), Word(r)))
	}
	return paths
}

// Edit is one step of an edit script: Delete bytes removed at Pos, or Text
// inserted there.
type Edit struct {
	Pos    int
	Delete int
	Text   string
}

// Edits writes a script of n steps over a text of the given length. It is
// shaped like typing: a jump, then a burst of small inserts and deletes.
func Edits(n, length, seed int) []Edit {
	r := NewRand(seed)
	edits := make([]Edit, 0, n)
	for len(edits) < n {
		pos := r.Next(length)
		for burst := 4 + r.Next(24); burst > 0 && len(edits) < n; burst-- {
			if r.Next(5) == 0 && pos >= 2 {
				pos -= 2
				edits = append(edits, Edit{Pos: pos, Delete: 2})
				length -= 2
				continue
			}
			word := Word(r)
			edits = append(edits, Edit{Pos: pos, Text: word})
			pos += len(word)
			length += len(word)
		}
	}
	return edits
}

// Checksum folds text into a number below 2^30.
func Checksum(text string) int {
	h := 7
	for i := 0; i < len(text); i++ {
		h = (h*31 + int(text[i])) % 1000000007
	}
	return h
}
