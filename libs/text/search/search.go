package search

import (
	"slices"
	"strings"

	"github.com/egladman/magus/libs/text"
)

type Entry struct {
	Title       string
	Tags        []string
	Description string
	Text        string
}

type Document struct {
	title       string
	tags        []string
	joined      string
	description string
	text        string
	all         string
	width       int
}

type Match struct {
	Index int
	Score int
}

func Prepare(entry Entry) Document {
	tags := []string{}
	for _, tag := range entry.Tags {
		tags = append(tags, strings.ToLower(tag))
	}
	title := strings.ToLower(entry.Title)
	joined := strings.Join(tags, " ")
	description := strings.ToLower(entry.Description)
	body := strings.ToLower(entry.Text)
	return Document{title: title, tags: tags, joined: joined, description: description, text: body,
		all: title + " " + joined + " " + description + " " + body, width: text.UTF16Len(entry.Title)}
}

func wildcard(pattern, value string, whole bool) bool {
	chunks := strings.Split(pattern, "*")
	if len(chunks) > 5 {
		chunks[4] = strings.Join(chunks[4:], "*")
		chunks = chunks[:5]
	}
	for i, chunk := range chunks {
		if whole && i == len(chunks)-1 {
			return strings.HasSuffix(value, chunk)
		}
		at := strings.Index(value, chunk)
		if at < 0 || (whole && i == 0 && at != 0) {
			return false
		}
		value = value[at+len(chunk):]
	}
	return true
}

func hit(term term, value string, base, bonus int) int {
	if term.wildcard {
		if wildcard(term.value, value, false) {
			return base
		}
		return 0
	}
	at := strings.Index(value, term.value)
	if at < 0 {
		return 0
	}
	if at > 0 {
		c := value[at-1]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			return base
		}
	}
	return base + bonus
}

func weight(term term, doc Document) int {
	switch term.field {
	case "tag", "tags":
		if !term.wildcard {
			if slices.Contains(doc.tags, term.value) {
				return 8
			}
			return 0
		}
		for _, tag := range doc.tags {
			if wildcard(term.value, tag, true) {
				return 8
			}
		}
		return 0
	case "description", "desc":
		return hit(term, doc.description, 4, 2)
	case "text", "body":
		return hit(term, doc.text, 2, 1)
	}
	score := 0
	if !term.wildcard && strings.HasPrefix(doc.title, term.value) {
		score = 18
	} else {
		score = hit(term, doc.title, 10, 4)
	}
	if term.field == "title" {
		return score
	}
	return score + hit(term, doc.joined, 8, 3) + hit(term, doc.description, 4, 2) + hit(term, doc.text, 2, 1)
}

func evaluate(query Query, doc Document, stack []bool) int {
	if len(query.expression) == 0 {
		total := 0
		for _, item := range query.terms {
			points := weight(item, doc)
			if points == 0 && !strings.Contains(doc.all, item.value) {
				return -1
			}
			total += points
		}
		return total
	}
	next := 0
	top := 0
	score := 0
	for _, op := range query.expression {
		switch op {
		case invertMatch:
			stack[top-1] = !stack[top-1]
		case matchBoth:
			top--
			stack[top-1] = stack[top-1] && stack[top]
		case matchEither:
			top--
			stack[top-1] = stack[top-1] || stack[top]
		case matchTerm:
			term := query.terms[next]
			next++
			points := weight(term, doc)
			if !term.excluded {
				score += points
			}
			matched := points > 0
			switch term.field {
			case "title", "tags", "tag", "desc", "description", "text", "body":
			default:
				matched = matched || hit(term, doc.all, 1, 0) > 0
			}
			stack[top] = matched
			top++
		}
	}
	if top == 1 && stack[0] {
		return score
	}
	return -1
}

type Index struct {
	docs   []Document
	titles []string
	text   []string
}

const blockSize = 32

// New groups rows so a single string search can skip a block. A match across
// a row boundary only adds candidates. The evaluator checks each one.
func New(docs []Document) Index {
	titles := []string{}
	text := []string{}
	names := []string{}
	fields := []string{}
	for i, doc := range docs {
		names = append(names, doc.title)
		fields = append(fields, doc.all)
		if (i+1)%blockSize == 0 || i+1 == len(docs) {
			titles = append(titles, strings.Join(names, "\n"))
			text = append(text, strings.Join(fields, "\n"))
			names = []string{}
			fields = []string{}
		}
	}
	return Index{docs: docs, titles: titles, text: text}
}

// A candidate must contain at least one literal in [first, end).
// An empty interval admits every row.
type filter struct {
	first int
	end   int
	title bool
}

func literal(t term, i int) filter {
	if t.wildcard || t.value == "" {
		return filter{}
	}
	return filter{first: i, end: i + 1, title: t.field == "title"}
}

// For a conjunction either side is necessary. Prefer the smaller title
// index. For a disjunction both branches must supply a usable filter.
func required(query Query) filter {
	if len(query.expression) <= 1 {
		last := len(query.terms) - 1
		return literal(query.terms[last], last)
	}
	stack := make([]filter, len(query.terms))
	next := 0
	top := 0
	for _, op := range query.expression {
		switch op {
		case matchTerm:
			stack[top] = literal(query.terms[next], next)
			next++
			top++
		case invertMatch:
			stack[top-1] = filter{}
		case matchBoth:
			top--
			left := stack[top-1]
			right := stack[top]
			if right.end != 0 && (!left.title || right.title) {
				stack[top-1] = right
			}
		case matchEither:
			top--
			left := stack[top-1]
			right := stack[top]
			if left.title && right.title && left.end == right.first {
				stack[top-1] = filter{first: left.first, end: right.end, title: true}
			} else {
				stack[top-1] = filter{}
			}
		}
	}
	return stack[0]
}

func containsAny(field string, items terms, f filter) bool {
	for i := f.first; i < f.end; i++ {
		if strings.Contains(field, items[i].value) {
			return true
		}
	}
	return false
}

// A field match always scores. For alternatives the total alone tells
// whether the row matches, without replaying the Boolean operations.
func scoredAlternatives(query Query) bool {
	if len(query.expression) == 0 {
		return false
	}
	for _, op := range query.expression {
		if op != matchTerm && op != matchEither {
			return false
		}
	}
	for _, item := range query.terms {
		switch item.field {
		case "title", "tags", "tag", "desc", "description", "text", "body":
		default:
			return false
		}
	}
	return true
}

func Run(documents Index, query Query) []Match {
	index := documents.docs
	matches := []Match{}
	if len(query.terms) == 0 {
		return matches
	}
	stack := make([]bool, len(query.terms))
	f := required(query)
	blocks := documents.text
	if f.title {
		blocks = documents.titles
	}
	scored := scoredAlternatives(query)
	single := len(query.terms) == 1 && len(query.expression) <= 1 && query.terms[0].field == "" && f.end != 0
	needle := query.terms[f.first].value
	alternatives := f.end > f.first+1
	for block, text := range blocks {
		if alternatives {
			if !containsAny(text, query.terms, f) {
				continue
			}
		} else if f.end != 0 && !strings.Contains(text, needle) {
			continue
		}
		end := min(len(index), (block+1)*blockSize)
		for i := block * blockSize; i < end; i++ {
			doc := index[i]
			if alternatives {
				if !containsAny(doc.title, query.terms, f) {
					continue
				}
			} else if f.end != 0 {
				field := doc.all
				if f.title {
					field = doc.title
				}
				if !strings.Contains(field, needle) {
					continue
				}
			}
			score := 0
			if single {
				score = weight(query.terms[0], doc)
			} else if scored {
				for _, item := range query.terms {
					score += weight(item, doc)
				}
				if score == 0 {
					continue
				}
			} else {
				score = evaluate(query, doc, stack)
			}
			if score >= 0 {
				matches = append(matches, Match{Index: i, Score: score})
			}
		}
	}
	if len(matches) == 0 && len(query.expression) == 0 {
		for i, doc := range index {
			ok := true
			for _, term := range query.terms {
				if !text.ContainsSubsequence(doc.title, term.value) {
					ok = false
					break
				}
			}
			if ok {
				matches = append(matches, Match{Index: i, Score: 2 * len(query.terms)})
			}
		}
	}
	rank(matches, index)
	return matches
}

func rank(matches []Match, index []Document) {
	ordered := true
	for i := 1; i < len(matches); i++ {
		a := matches[i-1]
		b := matches[i]
		if a.Score < b.Score || (a.Score == b.Score && index[a.Index].width > index[b.Index].width) {
			ordered = false
			break
		}
	}
	if ordered {
		return
	}
	slices.SortFunc(matches, func(a, b Match) int {
		if a.Score != b.Score {
			return b.Score - a.Score
		}
		if index[a.Index].width != index[b.Index].width {
			return index[a.Index].width - index[b.Index].width
		}
		return a.Index - b.Index
	})
}
