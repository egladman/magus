package proofread

import (
	"fmt"
	"slices"
	"strings"
)

// RuleFewParentheses reports a draft with fewer parenthetical asides than 95%
// of its author's own windows of text.
const RuleFewParentheses Rule = "few-parentheses"

// parenFeature is the voice window feature few-parentheses reads.
const parenFeature Feature = "punctuation.paren"

var parenthesesChecks = []check{
	{rule: RuleFewParentheses, reads: proseFormats, judge: fewParentheses},
}

var parenthesesTexts = map[Rule]ruleText{
	RuleFewParentheses: {
		code:      "PRF1042",
		dimension: DimensionStance,
		catches: fmt.Sprintf("a draft with fewer parentheses per 100 words than %d percent of its author's own "+
			"windows of text", voiceKeepPercent),
		why: fmt.Sprintf("Runs only with a voice file. voice-drift ranks parentheses upward alone, since agent "+
			"drafts used more of them than their author in voice-calibration, and summing the other direction "+
			"into its score would weaken it. An author who sets asides in parentheses reads as someone else "+
			"when a draft drops them all, so this rule judges that direction on its own: a draft of 200 words "+
			"or more, or a set of short texts judged together, under the %dth percentile of the author's "+
			"windows. An author whose 5th percentile is 0 is never judged, and that held for one author's 250 "+
			"merged pull request descriptions, whose windows ran 0.3 parentheses per 100 words at the "+
			"median. No firing has been labeled, so it advises.", voiceFalseAlarmPercent),
	},
}

// fewParentheses abstains without a voice reference for the kind, under
// voiceWindowWords words, and where the author's own 5th percentile is 0.
func fewParentheses(in input) []Finding {
	if in.opts.voice == nil || in.spec.Voice == "" {
		return nil
	}

	k, ok := in.opts.voice.Kinds[in.spec.Voice]
	if !ok {
		return nil
	}

	var owner []float64

	for _, w := range k.Windows {
		if v, has := w[parenFeature]; has {
			owner = append(owner, v)
		}
	}

	if len(owner) == 0 {
		return nil
	}

	slices.Sort(owner)

	floor := percentile(owner, voiceFalseAlarmPercent/100.0)
	if floor == 0 {
		return nil
	}

	s := MeasureShape(strings.Join(in.source, "\n"), in.spec.Voice)
	if s.Words < voiceWindowWords {
		return nil
	}

	if got := s.Punctuation["paren"]; got < floor {
		return []Finding{{Message: fmt.Sprintf("This %s has %s parentheses per 100 words, fewer than %d%% of "+
			"your own writing (yours: %s or more). Put an aside back in parentheses where it belongs.",
			nameOr(voiceDraftNames, in.spec.Name, in.spec.Extends), formatValue(got, 1), voiceKeepPercent,
			formatValue(floor, 1))}}
	}

	return nil
}
