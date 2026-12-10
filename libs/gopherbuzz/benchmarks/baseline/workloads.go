package baseline

import (
	_ "embed"
	"fmt"
	"strconv"
	"strings"
)

// Source is the Buzz side of every workload.
//
//go:embed workloads.buzz
var Source string

// Diag is one compiler diagnostic, the record Render formats.
type Diag struct {
	File     string
	Line     int
	Col      int
	Severity string
	Message  string
}

// nextSeed is (seed*48271 + 11) % 2147483647 by Schrage's method, so no
// intermediate leaves 32 bits where int is 32 wide.
func nextSeed(seed int) int {
	const m, a, q, r = 2147483647, 48271, 44488, 3399
	next := a*(seed%q) - r*(seed/q)
	if next < 0 {
		next += m
	}
	if next >= m-11 {
		return next - (m - 11)
	}
	return next + 11
}

// MakeDiags returns n diagnostics from a fixed seed, as makeDiags does in Buzz.
func MakeDiags(n int) []Diag {
	files := []string{"internal/server/items.go", "internal/server/photos.go", "cmd/app/main.go", "internal/inventory/sale.go"}
	sevs := []string{"error", "warning", "note"}
	msgs := []string{"unused variable", "declared and not used", "missing return", "cannot use value as type in assignment"}
	rows := make([]Diag, 0, n)
	seed := 12345
	for range n {
		seed = nextSeed(seed)
		rows = append(rows, Diag{
			File:     files[seed%4],
			Line:     (seed/4)%5000 + 1,
			Col:      (seed/20000)%120 + 1,
			Severity: sevs[(seed/7)%3],
			Message:  msgs[(seed/11)%4],
		})
	}
	return rows
}

// Render formats one line per diagnostic with fmt, the way Go formats text.
func Render(diags []Diag) string {
	var page strings.Builder
	for _, d := range diags {
		fmt.Fprintf(&page, "%s:%d:%d: %s: %s\n", d.File, d.Line, d.Col, d.Severity, d.Message)
	}
	return page.String()
}

// RenderByHand is Render with each field written by hand, which no source in
// Buzz spells: an interpolation is the one way Buzz formats.
func RenderByHand(diags []Diag) string {
	var page strings.Builder
	for _, d := range diags {
		page.WriteString(d.File)
		page.WriteByte(':')
		page.WriteString(strconv.Itoa(d.Line))
		page.WriteByte(':')
		page.WriteString(strconv.Itoa(d.Col))
		page.WriteString(": ")
		page.WriteString(d.Severity)
		page.WriteString(": ")
		page.WriteString(d.Message)
		page.WriteByte('\n')
	}
	return page.String()
}

// Gutter returns the total width of the line-number labels for n lines.
func Gutter(n int) int {
	width := 0
	for i := range n {
		label := fmt.Sprintf("%d | ", i+1)
		width += len(label)
	}
	return width
}

// LineStarts returns the byte offset each line of text starts at.
func LineStarts(text string) []int {
	var starts []int
	at := 0
	for _, line := range strings.Split(text, "\n") {
		starts = append(starts, at)
		at += len(line) + 1
	}
	return starts
}
