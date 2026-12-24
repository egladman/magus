package knowledge

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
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
	s, cut := sanitize(strings.Repeat("世", 10), 8)
	assert.True(t, utf8.ValidString(s), "truncation split a rune: %q", s)
	assert.Equal(t, "世世", s)
	assert.True(t, cut)
}

// sanitizeAttrSuite pins what an attribute value keeps, and that only one past maxAttrLen
// is cut and said to be.
type sanitizeAttrSuite struct{ suite.Suite }

func TestSanitizeAttrSuite(t *testing.T) { suite.Run(t, new(sanitizeAttrSuite)) }

// The prose rules read a symbol doc's paragraphs and code blocks from its lines.
func (s *sanitizeAttrSuite) TestADocKeepsItsLines() {
	doc, cut := sanitizeAttr(AttrDoc, "Doc opens.\r\n\n\tcode()\n- item\x07")
	s.Equal("Doc opens.\n\n\tcode()\n- item", doc)
	s.False(cut)
}

func (s *sanitizeAttrSuite) TestAnyOtherValueFlattensToOneLine() {
	flat, cut := sanitizeAttr(attrTitle, "two\nlines")
	s.Equal("two lines", flat)
	s.False(cut)
}

func (s *sanitizeAttrSuite) TestAValuePastALabelStaysWhole() {
	whole := strings.Repeat("w", maxAttrLen)
	got, cut := sanitizeAttr("unknown_refs", whole)
	s.Equal(whole, got)
	s.False(cut)
}

func (s *sanitizeAttrSuite) TestAValuePastTheCapIsCut() {
	whole := strings.Repeat("w", maxAttrLen)
	got, cut := sanitizeAttr("unknown_refs", whole+"w")
	s.Equal(whole, got)
	s.True(cut)
}

func (s *sanitizeAttrSuite) TestADocPastTheCapIsCut() {
	whole := strings.Repeat("w", maxAttrLen)
	got, cut := sanitizeAttr(AttrDoc, whole+"w")
	s.Equal(whole, got)
	s.True(cut)
}
