package knowledge

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
)

// TestToolID pins the tool node ID format: "tool:<program>", the workspace-scoped node
// an op (and its spell) uses for the program it runs.
func TestToolID(t *testing.T) {
	assert.Equal(t, "tool:go", toolID("go"))
	assert.Equal(t, types.KindTool+":sh", toolID("sh"))
}

// TestSanitizeTruncatesOnRuneBoundary pins that a byte-limit cut lands between runes: ten
// 3-byte runes capped at 8 bytes yield two whole runes, not a split rune.
func TestSanitizeTruncatesOnRuneBoundary(t *testing.T) {
	s := sanitize(strings.Repeat("世", 10), 8)
	assert.True(t, utf8.ValidString(s), "truncation split a rune: %q", s)
	assert.Equal(t, "世世", s)
}

// TestSanitizeAttrDocKeepsLines pins what a symbol doc keeps that other values lose:
// newlines and tabs survive, a carriage return and any other control rune are dropped.
func TestSanitizeAttrDocKeepsLines(t *testing.T) {
	doc, cut := sanitizeAttr(AttrDoc, "Doc opens.\r\n\n\tcode()\n- item\x07")
	assert.Equal(t, "Doc opens.\n\n\tcode()\n- item", doc)
	assert.False(t, cut)

	flat, _ := sanitizeAttr(attrTitle, "two\nlines")
	assert.Equal(t, "two lines", flat)
}

// TestSanitizeAttrCapsPastLabelLength pins that a value longer than a label stays whole,
// and that only one past maxAttrLen is cut and said to be.
func TestSanitizeAttrCapsPastLabelLength(t *testing.T) {
	for _, key := range []string{AttrDoc, "unknown_refs"} {
		whole := strings.Repeat("w", maxAttrLen)
		got, cut := sanitizeAttr(key, whole)
		assert.Equal(t, whole, got, key)
		assert.False(t, cut, key)

		got, cut = sanitizeAttr(key, whole+"w")
		assert.Equal(t, whole, got, key)
		assert.True(t, cut, key)
	}
}
