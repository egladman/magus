package tokenizer

import "github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/natural/sample"

type Kind int

const (
	Ident Kind = iota
	Keyword
	Number
	String
	Comment
	Punct
)

type Token struct {
	Kind  Kind
	Start int
	End   int
}

var keywords = map[string]bool{
	"func": true, "return": true, "if": true, "else": true,
	"for": true, "var": true, "const": true, "type": true, "int": true,
}

func isLetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func Tokenize(src string) []Token {
	var tokens []Token
	i := 0
	for i < len(src) {
		c := src[i]
		start := i
		switch {
		case c == ' ' || c == '\t' || c == '\n':
			i++
			continue
		case isLetter(c):
			for i < len(src) && (isLetter(src[i]) || isDigit(src[i])) {
				i++
			}
			kind := Ident
			if keywords[src[start:i]] {
				kind = Keyword
			}
			tokens = append(tokens, Token{Kind: kind, Start: start, End: i})
		case isDigit(c):
			for i < len(src) && isDigit(src[i]) {
				i++
			}
			tokens = append(tokens, Token{Kind: Number, Start: start, End: i})
		case c == '"':
			i++
			for i < len(src) && src[i] != '"' && src[i] != '\n' {
				if src[i] == '\\' {
					i++
				}
				i++
			}
			i++
			tokens = append(tokens, Token{Kind: String, Start: start, End: i})
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' {
				i++
			}
			tokens = append(tokens, Token{Kind: Comment, Start: start, End: i})
		default:
			i++
			if c == ':' && i < len(src) && src[i] == '=' {
				i++
			}
			tokens = append(tokens, Token{Kind: Punct, Start: start, End: i})
		}
	}
	return tokens
}

type Input struct {
	Source string
}

func Prepare() *Input {
	return &Input{Source: sample.Source(1500, 21)}
}

func Run(in *Input) int {
	tokens := Tokenize(in.Source)
	// bent: make with a length is refused, so the zeros are appended.
	var counts []int
	for range Punct + 1 {
		counts = append(counts, 0)
	}
	seen := map[string]int{}
	sum := len(tokens)
	for _, t := range tokens {
		counts[t.Kind]++
		if t.Kind == Ident {
			seen[in.Source[t.Start:t.End]]++
		}
		sum = (sum*31 + int(t.Kind)*7 + t.End - t.Start) % 1000000007
	}
	for kind, n := range counts {
		sum = (sum + (kind+1)*n) % 1000000007
	}
	return (sum + len(seen)*101 + seen["buffer"]) % 1000000007
}
