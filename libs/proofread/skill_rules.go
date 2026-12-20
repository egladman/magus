package proofread

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const (
	// RuleSkillDescriptionBudget reports a skill's frontmatter description over
	// a word budget.
	RuleSkillDescriptionBudget Rule = "skill-description-budget"
	// RuleSkillSetDescriptionBudget reports an installed set of skills whose
	// descriptions sum past a word budget.
	RuleSkillSetDescriptionBudget Rule = "skill-set-description-budget"
	// RuleInstructionPosition reports a long full form of a skill whose first
	// "must" or "never" sits past the middle of its body.
	RuleInstructionPosition Rule = "instruction-position"
)

// These checks need the rendered skill text and its source line map.
var (
	descriptionCheck    = check{rule: RuleSkillDescriptionBudget, reads: []Format{FormatTemplate}}
	setDescriptionCheck = check{rule: RuleSkillSetDescriptionBudget, reads: []Format{FormatTemplate}}
	positionCheck       = check{rule: RuleInstructionPosition, reads: []Format{FormatTemplate}}
	skillChecks         = []check{descriptionCheck, setDescriptionCheck, positionCheck}
)

var skillTexts = map[Rule]ruleText{
	RuleSkillDescriptionBudget: {
		code:      "PRF7020",
		dimension: DimensionEconomy,
		catches:   fmt.Sprintf("a skill description over %d words", maxDescriptionWords),
		why:       "The host lists each skill by its description. Those words load even in sessions that never " +
			"use the skill. The budget is the 75th percentile of the original shipped descriptions.",
	},
	RuleSkillSetDescriptionBudget: {
		code:      "PRF7022",
		dimension: DimensionEconomy,
		catches:   fmt.Sprintf("an installed set of skills whose descriptions sum past %d words", maxSetDescriptionWords),
		why:       "A set can grow one skill at a time even if every description fits its own budget. The host " +
			"loads one description per installed skill. The linked reference adds no listing. The budget " +
			"keeps the original ceiling on words loaded at discovery.",
	},
	RuleInstructionPosition: {
		code:      "PRF7021",
		dimension: DimensionStructure,
		catches: fmt.Sprintf("a full skill form of %d words or more whose first \"must\" or \"never\" sits past "+
			"the middle of its body", minPositionWords),
		why: "\"Lost in the Middle\" (Liu et al., TACL 2023) measured models using what sits at the start and " +
			"the end of a long context better than the middle, from its shortest setting of about 2000 " +
			"tokens up. IFScale (Jaroslawicz et al., arXiv 2507.11538) found frontier models favor early " +
			"instructions only at very high instruction counts, so the rule judges the full form alone, " +
			"the copy written for less capable models. Long is that 2000 tokens, about 1500 words at 1.3 " +
			"tokens a word, near the median length of the full forms magus ships.",
	},
}

const (
	maxDescriptionWords    = 100
	maxSetDescriptionWords = 2100
)

// skillEntry is one frontmatter block of a render: the skill it names, its
// one-line description, and the line of the render the description sits on.
type skillEntry struct {
	name, description string
	line              int
}

// entries are the frontmatter blocks a render opens with, back to back: one
// for a skill body, one per skill for a listing of an installed set. A block
// with no one-line description is left out.
func (f skillForm) entries() []skillEntry {
	lines := strings.Split(f.text, "\n")

	var out []skillEntry

	for i := 0; i < len(lines) && strings.TrimSpace(lines[i]) == "---"; i++ {
		var e skillEntry

		for i++; i < len(lines) && strings.TrimSpace(lines[i]) != "---"; i++ {
			if v, ok := strings.CutPrefix(lines[i], "name:"); ok {
				e.name = strings.TrimSpace(v)
			}

			if v := descriptionValue(lines[i]); v != "" && e.line == 0 {
				e.description, e.line = v, i+1
			}
		}

		if e.line > 0 {
			out = append(out, e)
		}
	}

	return out
}

// sourceLine is the line of the source that line of the render reads from.
func (f skillForm) sourceLine(line int) int {
	if line > 0 && line <= len(f.lines) {
		return f.lines[line-1]
	}

	return line
}

// judgeDescriptions counts the entry the host lists. The full render supplies
// reference material and has no separate listing.
func judgeDescriptions(forms [2]skillForm, s *KindSpec, o options) []Finding {
	listing := forms[0]
	entries := listing.entries()

	var out []Finding

	if d := o.decide(descriptionCheck, s); d != DecisionOff {
		for _, e := range entries {
			if n := len(strings.Fields(e.description)); n > maxDescriptionWords {
				out = append(out, o.settle(s, descriptionCheck, Finding{
					Message: fmt.Sprintf("Cut the description to %d words (it has %d): it loads into every session "+
						"whether or not the skill is used.", maxDescriptionWords, n),
					Line: listing.sourceLine(e.line),
				}, d))
			}
		}
	}

	return append(out, judgeSetDescriptions(entries, s, o)...)
}

func judgeSetDescriptions(entries []skillEntry, s *KindSpec, o options) []Finding {
	d := o.decide(setDescriptionCheck, s)
	if d == DecisionOff {
		return nil
	}

	words := map[string]int{}

	var names []string

	total := 0

	for _, e := range entries {
		n := len(strings.Fields(e.description))
		total += n

		if _, ok := words[e.name]; !ok {
			names = append(names, e.name)
		}

		words[e.name] += n
	}

	if total <= maxSetDescriptionWords {
		return nil
	}

	slices.SortStableFunc(names, func(a, b string) int { return words[b] - words[a] })

	largest := make([]string, 0, 3)
	for _, name := range names[:min(3, len(names))] {
		label := name
		if label == "" {
			label = "the unnamed skill"
		}

		largest = append(largest, fmt.Sprintf("%s %d", label, words[name]))
	}

	return []Finding{o.settle(s, setDescriptionCheck, Finding{
		Message: fmt.Sprintf("Cut the set's descriptions to %d words (they have %d): every one loads into every "+
			"session. The largest are %s.",
			maxSetDescriptionWords, total, strings.Join(largest, ", ")),
	}, d)}
}

// minPositionWords is a full form long enough to lose its middle: about
// 2000 tokens, Liu et al.'s shortest context, at 1.3 tokens a word.
const minPositionWords = 1500

var mustOrNever = regexp.MustCompile(`(?i)\b(?:must|never)\b`)

func judgeInstructionPosition(full skillForm, s *KindSpec, o options) []Finding {
	d := o.decide(positionCheck, s)
	if d == DecisionOff {
		return nil
	}

	_, prose := readMarkdown(blankBoilerplate(strings.Split(full.text, "\n")), spec(KindReference).Reader)

	total, before, at := 0, 0, 0

	for _, ln := range prose {
		body := mentionsMasked(ln.body())

		if loc := mustOrNever.FindStringIndex(body); loc != nil && at == 0 {
			before, at = total+countWords(body[:loc[0]]), ln.line
		}

		total += countWords(body)
	}

	if at == 0 || total < minPositionWords || 2*before <= total {
		return nil
	}

	return []Finding{o.settle(s, positionCheck, Finding{
		Message: fmt.Sprintf("Move the first must or never up: it sits %d%% of the way into a %d-word body, "+
			"past the middle a weaker model reads least.", 100*before/total, total),
		Line: full.sourceLine(at),
	}, d)}
}
