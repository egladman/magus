package fuzzy

import (
	"sort"
	"unicode"

	"github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/natural/corpus"
)

type Match struct {
	Index int
	Score int
}

// Score reports how well candidate matches pattern, and whether it does.
func Score(pattern, candidate string) (int, bool) {
	want := []rune(pattern)
	if len(want) == 0 {
		return 0, true
	}
	next, score, run := 0, 0, 0
	var prev rune
	for i, c := range candidate {
		if next < len(want) && unicode.ToLower(c) == unicode.ToLower(want[next]) {
			run++
			score += 10 + run*5
			if i == 0 || prev == '/' || prev == '_' || prev == '.' || (unicode.IsLower(prev) && unicode.IsUpper(c)) {
				score += 30
			}
			next++
		} else {
			run = 0
		}
		prev = c
	}
	if next < len(want) {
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
	sort.Slice(matches, func(a, b int) bool {
		if matches[a].Score != matches[b].Score {
			return matches[a].Score > matches[b].Score
		}
		return matches[a].Index < matches[b].Index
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
