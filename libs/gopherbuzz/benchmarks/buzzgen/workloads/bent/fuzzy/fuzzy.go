package fuzzy

import (
	"slices"

	"github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/natural/corpus"
)

type Match struct {
	Index int
	Score int
}

func isUpper(c byte) bool {
	return c >= 'A' && c <= 'Z'
}

func isLower(c byte) bool {
	return c >= 'a' && c <= 'z'
}

func lower(c byte) byte {
	if isUpper(c) {
		return c + 'a' - 'A'
	}
	return c
}

// Score reports how well candidate matches pattern, and whether it does.
// bent: it reads bytes, since runes, range over a string and unicode are
// refused. The candidates are ASCII, so the scores are the same.
func Score(pattern, candidate string) (int, bool) {
	if len(pattern) == 0 {
		return 0, true
	}
	next, score, run := 0, 0, 0
	var prev byte
	for i := 0; i < len(candidate); i++ {
		c := candidate[i]
		if next < len(pattern) && lower(c) == lower(pattern[next]) {
			run++
			score += 10 + run*5
			if i == 0 || prev == '/' || prev == '_' || prev == '.' || (isLower(prev) && isUpper(c)) {
				score += 30
			}
			next++
		} else {
			run = 0
		}
		prev = c
	}
	if next < len(pattern) {
		return 0, false
	}
	return score - len(candidate), true
}

// Rank returns the best limit matches, best first; ties keep candidate order.
func Rank(pattern string, candidates []string, limit int) []Match {
	var matches []Match
	for i, c := range candidates {
		if score, ok := Score(pattern, c); ok {
			matches = append(matches, Match{Index: i, Score: score})
		}
	}
	// bent: sort.Slice is refused; slices.SortFunc lowers.
	slices.SortFunc(matches, func(a, b Match) int {
		if a.Score != b.Score {
			return b.Score - a.Score
		}
		return a.Index - b.Index
	})
	if len(matches) > limit {
		matches = matches[:limit]
	}
	return matches
}

type Input struct {
	Candidates []string
	Patterns   []string
}

func Prepare() *Input {
	return &Input{
		Candidates: corpus.Paths(3000, 17),
		Patterns:   []string{"buf", "curln", "tokscan", "ViewSt", "rnd/lay", "ge"},
	}
}

func Run(in *Input) int {
	sum := 0
	for _, pattern := range in.Patterns {
		for _, m := range Rank(pattern, in.Candidates, 20) {
			sum = (sum*31 + m.Index*7 + m.Score) % 1000000007
		}
	}
	return sum
}
