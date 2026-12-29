package proofread

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"unicode/utf8"
)

// Fix proposes one indivisible spelling change in the Splice JSON format.
type Fix struct {
	APIVersion string `json:"api_version"`
	Edits      []Edit `json:"edits"`
}

// Edit replaces Expected in the half-open range [Start, End). Digest covers
// every byte of the original file, including its line endings.
type Edit struct {
	Path        string   `json:"path"`
	Digest      string   `json:"digest"`
	Start       Position `json:"start"`
	End         Position `json:"end"`
	Expected    string   `json:"expected"`
	Replacement string   `json:"replacement"`
}

// Position counts LF-delimited lines and UTF-8 byte columns from one.
type Position struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

// SuggestFix proposes all [RuleTerms] replacements in a Markdown file.
// Supply its workspace-relative slash path and original UTF-8 contents.
// It returns an error if there are no changes or any span is unsafe.
func SuggestFix(path, text string, kind Kind, opts ...Option) (Fix, error) {
	if !fs.ValidPath(path) || path == "." || strings.ContainsAny(path, "\\\x00:\r\n") {
		return Fix{}, fmt.Errorf("invalid workspace-relative path %q", path)
	}

	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return Fix{}, fmt.Errorf("%s: expected UTF-8 text without NUL", path)
	}

	o := collect(opts)
	s, ok := o.kind(kind)
	if !ok || s.Reader.Format != FormatMarkdown {
		return Fix{}, fmt.Errorf("%s: spelling fixes require Markdown", kind)
	}

	if len(o.only) > 0 && !slices.Contains(o.only, RuleTerms) {
		return Fix{}, fmt.Errorf("%s: terms excluded", path)
	}

	o.only = []Rule{RuleTerms}
	raw := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	source := blankBoilerplate(raw)
	lines, prose := readMarkdown(source, s.Reader)
	found := run(input{spec: s, prose: prose, lines: lines, source: source, opts: o})
	if len(found) == 0 {
		return Fix{}, fmt.Errorf("%s: no spelling changes", path)
	}

	spans := protectedSpans(raw)
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(text)))
	fix := Fix{APIVersion: "magus.splice/v1alpha1"}
	for _, f := range found {
		if !safeTerm(f, raw, lines, spans) || ambiguousTerm(s.Terms, f.Match) {
			return Fix{}, fmt.Errorf("%s:%d: cannot safely replace %q", path, f.Line, f.Match)
		}

		fix.Edits = append(fix.Edits, Edit{
			Path: path, Digest: digest, Expected: f.Match, Replacement: f.Replacements[0],
			Start: Position{Line: f.Line, Column: f.Column}, End: Position{Line: f.EndLine, Column: f.EndColumn},
		})
	}

	slices.SortFunc(fix.Edits, func(a, b Edit) int {
		return cmp.Or(cmp.Compare(a.Start.Line, b.Start.Line), cmp.Compare(a.Start.Column, b.Start.Column))
	})
	for i, edit := range fix.Edits[1:] {
		if prev := fix.Edits[i].End; prev.Line == edit.Start.Line && prev.Column > edit.Start.Column {
			return Fix{}, fmt.Errorf("%s:%d: overlapping terms", path, prev.Line)
		}
	}

	return fix, nil
}

// termReplacement folds both case and spacing. Two keys can then match
// one word, and map iteration cannot decide which spelling to propose.
func ambiguousTerm(terms map[string]string, match string) bool {
	found := false
	for key := range terms {
		if strings.EqualFold(strings.Join(strings.Fields(key), " "), strings.Join(strings.Fields(match), " ")) {
			if found {
				return true
			}

			found = true
		}
	}

	return false
}

// locate can point at the first copy of a word in code. Require a unique
// occurrence on a line the Markdown reader left intact.
func safeTerm(f Finding, raw, lines []string, spans []Protected) bool {
	if f.Rule != RuleTerms || len(f.Replacements) != 1 || f.Replacements[0] == f.Match ||
		!utf8.ValidString(f.Replacements[0]) || strings.ContainsRune(f.Replacements[0], 0) ||
		f.Match == "" || len(f.Protected) != 0 || f.Line < 1 || f.Line > len(raw) || f.EndLine != f.Line {
		return false
	}

	line := raw[f.Line-1]
	at := strings.Index(line, f.Match)
	if line != lines[f.Line-1] || at < 0 || at != strings.LastIndex(line, f.Match) ||
		f.Column != at+1 || f.EndColumn != f.Column+len(f.Match) {
		return false
	}

	return !slices.ContainsFunc(spans, func(p Protected) bool {
		return p.Line == f.Line && p.Column < f.EndColumn && p.EndColumn > f.Column
	})
}
