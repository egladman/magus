package proofread

import "fmt"

// RuleSentenceCap reports a sentence of a change description over
// maxDescriptionSentenceWords words.
const RuleSentenceCap Rule = "sentence-cap"

// maxDescriptionSentenceWords fires on 2 of 300 merged pull request
// descriptions, whose longest sentences ran 40 words at p99 and 52 at most.
const maxDescriptionSentenceWords = 45

var sentenceCapChecks = []check{
	{rule: RuleSentenceCap, reads: proseFormats, judge: ownWords(sentenceCap)},
}

var sentenceCapTexts = map[Rule]ruleText{
	RuleSentenceCap: {
		code:      "PRF1017",
		dimension: DimensionEconomy,
		catches:   fmt.Sprintf("a sentence of a change description over %d words", maxDescriptionSentenceWords),
		why: fmt.Sprintf("A reviewer reads a description between other work, and a long sentence makes them hold "+
			"its start until its end. Measured over 300 merged pull request descriptions, 228 sentences ran "+
			"past 25 words and the longest ran 52; a cap of %d fires on 2 of those descriptions. It reads one "+
			"sentence, so it judges a text of any length, where the voice rules wait for 200 words. A code "+
			"span counts as one word and a heading is not a sentence. It advises until a labeling round "+
			"measures it.", maxDescriptionSentenceWords),
	},
}

func sentenceCap(in input) []Finding {
	var out []Finding

	for _, para := range terseParagraphs(in.prose) {
		for _, s := range sentenceSpans(para.text) {
			if s.words > maxDescriptionSentenceWords {
				out = append(out, Finding{
					Message: fmt.Sprintf("Keep a sentence to %d words (this one has %d): split it where its "+
						"second clause starts.", maxDescriptionSentenceWords, s.words),
					Line: para.lineAt(s.start),
				})
			}
		}
	}

	return out
}
