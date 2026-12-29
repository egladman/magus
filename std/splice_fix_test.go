//go:build !wasm

package std

import (
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/egladman/magus/types"
)

func fixEdit(path, body string, start, end int, old, replacement string) string {
	return fmt.Sprintf(`{"path":%q,"digest":"sha256:%x","start":{"line":1,"column":%d},"end":{"line":1,"column":%d},"expected":%q,"replacement":%q}`,
		path, sha256.Sum256([]byte(body)), start, end, old, replacement)
}

func (s *SpliceModuleSuite) fix(edits ...string) types.SpliceChange {
	c, err := SpliceFix(s.inRoot(), `{"api_version":"magus.splice/v1alpha1","edits":[`+strings.Join(edits, ",")+`]}`)
	s.Require().NoError(err)
	return c
}

func (s *SpliceModuleSuite) TestFixPreviewAndApply() {
	ctx := s.inRoot()
	const body = "éab\n"
	s.write("one", body)
	s.write("two", "cat")
	change := s.fix(
		fixEdit("one", body, 4, 5, "b", ""),
		fixEdit("two", "cat", 4, 4, "", "s"),
		fixEdit("one", body, 3, 4, "a", "界"),
	)
	plan := s.plan(ctx, change)
	s.Require().Empty(plan.Refused)
	preview, err := SpliceDiff(ctx, plan, types.DiffOptions{})
	s.Require().NoError(err)
	s.Require().True(preview.IsOk())
	s.Contains(preview.Value, "+é界")
	s.Contains(preview.Value, "+cats")
	s.Equal(body, s.read("one"))
	s.Equal("cat", s.read("two"))
	s.Require().True(s.apply(ctx, plan).IsOk())
	s.Equal("é界\n", s.read("one"))
	s.Equal("cats", s.read("two"))
}

func (s *SpliceModuleSuite) TestFixRefusesEntireProposal() {
	ctx := s.inRoot()
	const body = "éab\n"
	s.write("one", body)
	s.write("two", "cat")
	s.write("invalid", "a\xff")
	valid := fixEdit("one", body, 3, 4, "a", "A")
	other := fixEdit("two", "cat", 1, 2, "c", "b")
	for name, bad := range map[string]string{
		"unknown":             strings.Replace(valid, `"path"`, `"extra":1,"path"`, 1),
		"missing expected":    strings.Replace(valid, `"expected":"a",`, "", 1),
		"missing replacement": strings.Replace(valid, `,"replacement":"A"`, "", 1),
		"missing digest":      strings.Replace(valid, fmt.Sprintf(`"digest":"sha256:%x",`, sha256.Sum256([]byte(body))), "", 1),
		"missing start":       strings.Replace(valid, `"start":{"line":1,"column":3}`, `"start":null`, 1),
		"empty":               fixEdit("one", body, 3, 3, "", ""),
		"wrong text":          fixEdit("one", body, 3, 4, "z", "A"),
		"wrong empty":         fixEdit("one", body, 3, 4, "", "A"),
		"zero":                fixEdit("one", body, 0, 1, "", "A"),
		"past line":           fixEdit("one", body, 6, 6, "", "A"),
		"reversed":            fixEdit("one", body, 4, 3, "", "A"),
		"split rune":          fixEdit("one", body, 2, 2, "", "A"),
		"invalid UTF-8":       fixEdit("invalid", "a\xff", 1, 2, "a", "b"),
		"stale":               fixEdit("one", "éab", 3, 4, "a", "A"),
		"traversal":           fixEdit("x/../one", body, 3, 4, "a", "A"),
		"backslash":           fixEdit("x\\one", body, 3, 4, "a", "A"),
		"absolute":            fixEdit("/one", body, 3, 4, "a", "A"),
		"duplicate":           valid + "," + valid,
		"overlap":             valid + "," + fixEdit("one", body, 1, 4, "éa", "A"),
		"inconsistent digest": valid + "," + fixEdit("one", "éab", 4, 5, "b", "B"),
	} {
		s.Run(name, func() {
			plan := s.plan(ctx, s.fix(other, bad))
			s.Require().NotEmpty(plan.Refused)
			s.False(s.apply(ctx, plan).IsOk())
			s.Equal(body, s.read("one"))
			s.Equal("cat", s.read("two"))
		})
	}
	s.NotEmpty(s.plan(ctx, s.fix()).Refused)
	change := s.fix(valid)
	change.FixJSON = strings.Replace(change.FixJSON, "v1alpha1", "v2", 1)
	s.NotEmpty(s.plan(ctx, change).Refused)
}

func (s *SpliceModuleSuite) TestFixRechecksProposalAndFilesBeforeApply() {
	ctx := s.inRoot()
	s.write("one", "abc")
	s.write("two", "def")
	change := s.fix(fixEdit("one", "abc", 1, 2, "a", "A"), fixEdit("two", "def", 1, 2, "d", "D"))
	s.NotEmpty(s.plan(s.leased(), change).Refused)
	plan := s.plan(ctx, change)
	s.Require().Empty(plan.Refused)
	preview, err := SpliceDiff(ctx, plan, types.DiffOptions{})
	s.Require().NoError(err)
	s.Require().True(preview.IsOk())
	plan.Changes[0].FixJSON = strings.Replace(change.FixJSON, `"A"`, `"B"`, 1)
	s.False(s.apply(ctx, plan).IsOk())
	plan.Changes[0] = change
	s.write("two", "def!")
	s.False(s.apply(ctx, plan).IsOk())
	s.Equal("abc", s.read("one"))
	s.Equal("def!", s.read("two"))
}
