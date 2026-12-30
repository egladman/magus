package proofread

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
)

// GlossarySources holds one project's base revision. Keys are project-relative
// paths. Supply authored Markdown and exported symbol names separately.
// A nil Symbols means no index was available.
type GlossarySources struct {
	Documents map[string]string   `json:"documents"`
	Symbols   map[string][]string `json:"symbols"`
}

// TermDefinition locates an explicit meaning on a one-based line.
type TermDefinition struct {
	Source  string `json:"source"`
	Line    int    `json:"line"`
	Meaning string `json:"meaning"`
}

// TermCandidate describes one exact spelling. Documents holds one path
// per independent source, even when the term recurs on every line.
type TermCandidate struct {
	Term        string           `json:"term"`
	Occurrences int              `json:"occurrences"`
	Documents   []string         `json:"documents"`
	Headings    []string         `json:"headings,omitempty"`
	Symbols     []string         `json:"symbols,omitempty"`
	Definitions []TermDefinition `json:"definitions,omitempty"`
	Variants    []string         `json:"variants,omitempty"`
	Ambiguous   bool             `json:"ambiguous,omitempty"`
}

// Glossary is an immutable snapshot safe for concurrent review.
// The zero value is an empty glossary.
type Glossary struct {
	terms map[string]*TermCandidate
}

// Candidates returns the evidence in spelling order. The caller owns
// the result and all its slices.
func (g Glossary) Candidates() []TermCandidate {
	out := make([]TermCandidate, 0, len(g.terms))
	for _, key := range slices.Sorted(maps.Keys(g.terms)) {
		c := *g.terms[key]
		c.Documents = slices.Clone(c.Documents)
		c.Headings = slices.Clone(c.Headings)
		c.Symbols = slices.Clone(c.Symbols)
		c.Definitions = slices.Clone(c.Definitions)
		c.Variants = slices.Clone(c.Variants)
		out = append(out, c)
	}

	return out
}

// TermMatch links a finding to its candidate by exact spelling.
// Ambiguous marks competing meanings or spellings worth checking.
type TermMatch struct {
	Index     int    `json:"index"`
	Rule      Rule   `json:"rule"`
	Term      string `json:"term"`
	Ambiguous bool   `json:"ambiguous"`
}

// Review reports findings whose entire match is a candidate. Index is
// zero-based. Even a glossary substitution keeps its decision.
func (g Glossary) Review(findings []Finding) []TermMatch {
	matches := []TermMatch{}

	for i, f := range findings {
		if c := g.terms[f.Match]; c != nil {
			matches = append(matches, TermMatch{i, f.Rule, c.Term, c.Ambiguous || len(c.Variants) > 0})
		}
	}

	return matches
}

var generatedNotice = regexp.MustCompile(`(?im)^(?:<!--|//|#)?\s*(?:code |auto-?)?generated (?:by|from)|DO NOT EDIT`)

func authored(source string) bool {
	for part := range strings.SplitSeq(path.Clean(source), "/") {
		switch part {
		case "gen", "generated", "vendor", "node_modules", "testdata", "fixtures", "..":
			return false
		}
	}

	return source != "" && !path.IsAbs(source)
}

// sourcePaths keeps aliases adjacent so appendSource counts each file once.
func sourcePaths[T any](sources map[string]T) []string {
	paths := slices.Sorted(maps.Keys(sources))
	slices.SortStableFunc(paths, func(a, b string) int {
		return strings.Compare(path.Clean(a), path.Clean(b))
	})

	return paths
}

// NewGlossary returns a snapshot of the supplied evidence. One definition or
// corroborating identifier suffices. Otherwise a candidate needs distinct
// passages in two documents, or three for a plain single word.
func NewGlossary(src GlossarySources) Glossary {
	terms := make(map[string]*TermCandidate)
	seen := make(map[string]bool)

	for _, file := range sourcePaths(src.Documents) {
		body := src.Documents[file]
		if !authored(file) || generatedNotice.MatchString(body[:min(512, len(body))]) {
			continue
		}

		indexDocument(terms, path.Clean(file), body, seen)
	}

	for _, file := range sourcePaths(src.Symbols) {
		if !authored(file) {
			continue
		}

		for _, name := range src.Symbols[file] {
			if c := terms[name]; c != nil {
				c.Symbols = appendSource(c.Symbols, path.Clean(file))
			}
		}
	}

	selectTerms(terms)

	return Glossary{terms: terms}
}

func appendSource(paths []string, file string) []string {
	if len(paths) == 0 || paths[len(paths)-1] != file {
		return append(paths, file)
	}

	return paths
}

func indexDocument(terms map[string]*TermCandidate, file, body string, seen map[string]bool) {
	raw := blankBoilerplate(strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n"))
	for i, line := range raw {
		if strings.HasPrefix(strings.TrimSpace(line), ">") {
			raw[i] = ""
		}
	}

	_, prose := readMarkdown(raw, Reader{FrontMatter: true, Headings: true})
	for _, p := range paragraphs(prose, mentionsMasked) {
		passage := strings.Join(strings.Fields(p.text), " ")
		if passage == "" || seen[passage] {
			continue
		}

		seen[passage] = true
		countTerms(terms, file, passage)
		if p.head.heading {
			for word := range strings.FieldsSeq(passage) {
				if c := terms[word]; c != nil {
					c.Headings = appendSource(c.Headings, file)
				}
			}
		}

		recordDefinitions(p.text, func(word, meaning string, offset int) {
			if c := terms[word]; c != nil {
				c.Definitions = append(c.Definitions, TermDefinition{file, p.lineAt(offset), meaning})
			}
		})
	}
}

func countTerms(terms map[string]*TermCandidate, file, passage string) {
	words := termWord.FindAllStringIndex(passage, -1)
	for i, first := range words {
		for j := i; j < min(i+5, len(words)); j++ {
			if j > i && passage[words[j-1][1]:words[j][0]] != " " {
				break
			}

			key := passage[first[0]:words[j][1]]
			c := terms[key]
			if c == nil {
				c = &TermCandidate{Term: key}
				terms[key] = c
			}

			c.Occurrences++
			c.Documents = appendSource(c.Documents, file)
		}
	}
}

func selectTerms(terms map[string]*TermCandidate) {
	spellings := make(map[string][]string)
	nested := make(map[string]bool)

	for name, c := range terms {
		key := strings.ToLower(name)
		spellings[key] = append(spellings[key], name)
		if len(c.Documents) < 2 {
			continue
		}

		parts := strings.Fields(name)
		if !shortForm.MatchString(name) && (isShapeFunctionWord[strings.ToLower(parts[0])] || isShapeFunctionWord[strings.ToLower(parts[len(parts)-1])]) {
			nested[name] = true
			continue
		}

		for i := range parts {
			for j := i + 2; j <= len(parts); j++ {
				short := strings.Join(parts[i:j], " ")
				if short != name && terms[short].Occurrences == c.Occurrences {
					nested[short] = true
				}
			}
		}
	}

	for name, c := range terms {
		strong := len(c.Definitions)+len(c.Symbols) > 0
		plain := !strings.ContainsAny(name, " -_") && !shortForm.MatchString(name)
		if !strong && (nested[name] || len(c.Documents) < 2 || plain && len(c.Headings) == 0 && len(c.Documents) < 3) {
			delete(terms, name)
			continue
		}

		for _, variant := range spellings[strings.ToLower(name)] {
			if variant != name {
				c.Variants = append(c.Variants, variant)
			}
		}

		slices.Sort(c.Variants)
		for _, d := range c.Definitions {
			if !strings.EqualFold(d.Meaning, c.Definitions[0].Meaning) {
				c.Ambiguous = true
			}
		}
	}
}
