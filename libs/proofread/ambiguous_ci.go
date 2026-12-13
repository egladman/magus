package proofread

import "github.com/egladman/magus/libs/text/ambiguity"

// Check each instruction separately. A host named in the preceding sentence
// cannot resolve this one. Quoted examples and command spans are mentions.
func ambiguousCI(in input) []Finding {
	var out []Finding

	for _, para := range paragraphs(in.prose, mentionsMasked) {
		spans := sentenceSpans(para.text)
		for i, span := range spans {
			end := len(para.text)
			if i+1 < len(spans) {
				end = spans[i+1].start
			}

			text := para.text[span.start:end]
			if at := ambiguity.CI(text); at >= 0 {
				out = append(out, Finding{
					Message: "Name the Magus ci target or the host checks in this sentence.",
					Match:   text[at : at+2],
					Line:    para.lineAt(span.start + at),
				})
			}
		}
	}

	return out
}
