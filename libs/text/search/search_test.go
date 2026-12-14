package search

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func BenchmarkSearch(b *testing.B) {
	index := make([]Document, 1000)
	for i := range index {
		tag := "graph"
		if i%2 == 1 {
			tag = "cache"
		}
		index[i] = Prepare(Entry{
			Title: "Project " + strconv.Itoa(i), Tags: []string{"magus", tag},
			Text: strings.Repeat("Workspace documentation and package search ", 10),
		})
	}
	documents := New(index)
	for _, raw := range []string{"project 123", "title:999", "tag:cache title:997", "project", "tag:cache OR tag:graph", "prjct", "(tag:cache OR tag:graph) AND (title:99 OR title:77)"} {
		b.Run(raw, func(b *testing.B) {
			for b.Loop() {
				if len(Run(documents, Compile(raw))) == 0 {
					b.Fatal(raw)
				}
			}
		})
	}
}

func TestSearch(t *testing.T) {
	index := []Document{
		Prepare(Entry{Title: "Remote cache", Tags: []string{"cache", "remote"}, Text: "Build outputs"}),
		Prepare(Entry{Title: "Build spell", Tags: []string{"build"}, Text: "Caches the result"}),
		Prepare(Entry{Title: "Graph explorer", Tags: []string{"graph", "ui"}}),
	}
	for _, tc := range []struct {
		query string
		want  []Match
	}{
		{"cache", []Match{{Index: 0, Score: 25}, {Index: 1, Score: 3}}},
		{"tag:(ca* OR ui) -title:graph", []Match{{Index: 0, Score: 8}}},
		{"title:\"remote cache\"", []Match{{Index: 0, Score: 18}}},
		{"NOT (title:graph OR tag:remote) AND tag:build", []Match{{Index: 1, Score: 8}}},
		{"grxp", []Match{{Index: 2, Score: 2}}},
		{")))graph", []Match{{Index: 2, Score: 29}}},
		{"-graph", []Match{}},
		{"\"cache cache\"", []Match{{Index: 0, Score: 0}}},
		{"tag:ach", []Match{}},
		{"", []Match{}},
	} {
		require.Equal(t, tc.want, Run(New(index), Compile(tc.query)), tc.query)
	}
}

func TestCandidateFilter(t *testing.T) {
	docs := make([]Document, 3*blockSize)
	for i := range docs {
		docs[i] = Prepare(Entry{Title: "other", Text: "cache"})
	}
	docs[0] = Prepare(Entry{Title: "alpha", Tags: []string{"ui"}})
	docs[blockSize+1] = Prepare(Entry{Title: "beta", Tags: []string{"ui"}})
	docs[len(docs)-1] = Prepare(Entry{Title: "alpha beta", Tags: []string{"ui"}})
	index := New(docs)
	for _, raw := range []string{
		"(tag:ui OR tag:code) AND (title:alpha OR title:beta)",
		"title:alpha OR (title:beta AND tag:ui)",
		"title:alpha OR text:cache",
		"tag:ui OR tag:ui",
		"tag:ui OR title:beta",
		"tag:u* OR title:alpha OR text:cache",
		"title:alpha OR title:b*",
		"NOT (title:alpha OR title:beta) AND text:cache",
		"title:beta OR -tag:ui",
	} {
		q := Compile(raw)
		want := []Match{}
		stack := make([]bool, len(q.terms))
		for i, doc := range docs {
			if score := evaluate(q, doc, stack); score >= 0 {
				want = append(want, Match{Index: i, Score: score})
			}
		}
		rank(want, docs)
		require.Equal(t, want, Run(index, q), raw)
	}
}
