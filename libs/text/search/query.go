package search

import "strings"

// Query is a conjunction of words or a Boolean expression in evaluation order.
// Only a word search can retry with fuzzy title matching.
type Query struct {
	terms      terms
	expression expression
}

type terms []term

type expression []operation

type operation int

const (
	matchTerm operation = iota
	invertMatch
	matchBoth
	matchEither
)

type term struct {
	field    string
	value    string
	wildcard bool
	excluded bool
}

type tokenKind int

const (
	endOfInput tokenKind = iota
	word
	predicate
	openGroup
	closeGroup
	negation
	conjunction
	disjunction
)

type token struct {
	kind  tokenKind
	field string
	value string
	next  int
}

func space(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func fieldEnd(raw string, start int) int {
	for i := start; i < len(raw); i++ {
		c := raw[i]
		if c == ':' && i > start {
			return i
		}
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			break
		}
	}
	return start
}

func scan(raw string, i int) token {
	for i < len(raw) && space(raw[i]) {
		i++
	}
	if i == len(raw) {
		return token{kind: endOfInput, next: i}
	}
	switch raw[i] {
	case ')':
		return token{kind: closeGroup, next: i + 1}
	case '-':
		if i+1 < len(raw) && !space(raw[i+1]) {
			return token{kind: negation, next: i + 1}
		}
	}
	field := ""
	end := fieldEnd(raw, i)
	if end > i {
		field = strings.ToLower(raw[i:end])
		i = end + 1
	}
	if i < len(raw) && raw[i] == '(' {
		return token{kind: openGroup, field: field, next: i + 1}
	}
	quoted := i < len(raw) && raw[i] == '"'
	if quoted {
		i++
	}
	start := i
	for i < len(raw) {
		c := raw[i]
		if quoted && c == '"' || !quoted && (space(c) || c == '(' || c == ')') {
			break
		}
		i++
	}
	value := strings.ToLower(raw[start:i])
	if quoted && i < len(raw) {
		i++
	}
	if quoted || field != "" || strings.Contains(value, "*") {
		return token{kind: predicate, field: field, value: value, next: i}
	}
	switch value {
	case "or":
		return token{kind: disjunction, next: i}
	case "and":
		return token{kind: conjunction, next: i}
	case "not":
		return token{kind: negation, next: i}
	}
	return token{kind: word, value: value, next: i}
}

// Compile takes the common word-only path without building a Boolean program.
func Compile(raw string) Query {
	var operands terms
	for i := 0; i < len(raw); {
		t := scan(raw, i)
		if t.kind == endOfInput {
			break
		}
		if t.kind != word {
			return parseExpression(raw)
		}
		operands = append(operands, term{value: t.value})
		i = t.next
	}
	return Query{terms: operands}
}

type clause struct {
	field     string
	negated   bool
	excluded  bool
	hasLeft   bool
	pendingOr bool
}

// An explicit stack keeps nested groups off the VM call stack.
func parseExpression(raw string) Query {
	var operands terms
	expr := expression{}
	stack := []clause{{}}
	negate := false
	hasInclude := false
	i := 0
	for {
		t := scan(raw, i)
		i = t.next
		depth := len(stack) - 1
		switch t.kind {
		case conjunction:
			continue
		case negation:
			negate = !negate
			continue
		case disjunction:
			if stack[depth].hasLeft {
				if stack[depth].pendingOr {
					expr = append(expr, matchEither)
				}
				stack[depth].pendingOr = true
				stack[depth].hasLeft = false
			}
			continue
		case openGroup:
			stack = append(stack, clause{
				field:    t.field,
				negated:  negate,
				excluded: stack[depth].excluded != negate,
			})
			negate = false
			continue
		case closeGroup, endOfInput:
			if depth == 0 && t.kind == closeGroup {
				continue
			}
			if stack[depth].pendingOr && stack[depth].hasLeft {
				expr = append(expr, matchEither)
			}
			if depth == 0 {
				if !hasInclude {
					return Query{}
				}
				return Query{terms: operands, expression: expr}
			}
			child := stack[depth]
			stack = stack[:len(stack)-1]
			depth--
			negate = false
			if !child.hasLeft && !child.pendingOr {
				continue
			}
			negate = child.negated
		case word, predicate:
			field := t.field
			if field == "" && t.value == "" {
				continue
			}
			if field == "" {
				field = stack[depth].field
			}
			excluded := stack[depth].excluded != negate
			if !excluded && t.value != "" {
				hasInclude = true
			}
			operands = append(operands, term{
				field:    field,
				value:    t.value,
				wildcard: strings.Contains(t.value, "*"),
				excluded: excluded,
			})
			expr = append(expr, matchTerm)
		}
		if negate {
			expr = append(expr, invertMatch)
			negate = false
		}
		if stack[depth].hasLeft {
			expr = append(expr, matchBoth)
		}
		stack[depth].hasLeft = true
	}
}
