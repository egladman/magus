package proofread

import "regexp"

// RuleRoundabout reports a sentence that reaches its point through an
// infinitive: "a separate kind to say what it may change".
const RuleRoundabout Rule = "roundabout"

var roundaboutChecks = []check{
	{rule: RuleRoundabout, reads: proseFormats, judge: ownWords(roundabout)},
}

var roundaboutTexts = map[Rule]ruleText{
	RuleRoundabout: {
		code:      "PRF4033",
		dimension: DimensionEconomy,
		catches: "a purpose infinitive of telling followed by a wh-clause (\"to say only what\", \"to " +
			"describe when\"), and \"a separate X to V\"",
		why: "A reviewer called the shape clunky: \"I want a fork's tier to say only what the work may spend, " +
			"and a separate job kind to say what it may change\" names two abstractions and wraps what each " +
			"does in an infinitive. The direct form gives each subject its own verb: \"the tier says what a " +
			"job may spend; the kind says what it may change\". It reads one sentence, so it judges a text of " +
			"any length, where the voice rules wait for 200 words. Labeled against that reviewer's own merged " +
			"pull request descriptions, it fired on none of 300; it advises until a labeling round measures it.",
	},
}

// telling are the verbs whose infinitive before a wh-word wraps a statement
// the sentence could make directly. "tell" and "decide" are left out: "hard
// to tell who said what" and "free to decide when" are the plain form.
const telling = `say|state|mark|describe|record|carry|spell out`

var (
	tellingInfinitive = regexp.MustCompile(`(?i)\bto\s+(?:` + telling + `)(?:\s+only)?\s+(?:what|when|which|how|whether|who|where)\b`)
	separateTo        = regexp.MustCompile(`(?i)\ba\s+separate\s+[\w'-]+(?:\s+[\w'-]+)?\s+to\s+[\w-]+`)
)

func roundabout(in input) []Finding {
	var out []Finding

	for _, para := range paragraphs(in.prose, mentionsMasked) {
		for _, at := range findAllIndex(tellingInfinitive, para.text, false) {
			out = append(out, Finding{
				Message: "Give the subject its own verb: 'the tier says what a job may spend', not 'a tier to " +
					"say what'.",
				Match: para.text[at[0]:at[1]], Line: para.lineAt(at[0]),
			})
		}

		for _, at := range findAllIndex(separateTo, para.text, false) {
			out = append(out, Finding{
				Message: "Name the second thing and what it does: 'the kind says what it may change', not 'a " +
					"separate kind to say'.",
				Match: para.text[at[0]:at[1]], Line: para.lineAt(at[0]),
			})
		}
	}

	return out
}
