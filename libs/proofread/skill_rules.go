package proofread

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	// RuleSkillDescriptionBudget reports a skill's frontmatter description over
	// a character budget.
	RuleSkillDescriptionBudget Rule = "skill-description-budget"
	// RuleSkillSetDescriptionBudget reports an installed set of skills whose
	// names and descriptions sum past a character budget.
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
		catches:   fmt.Sprintf("a skill description over %d characters", maxDescriptionChars),
		why: "The host lists each skill by its description. Those characters load even in sessions that " +
			"never use the skill, so the budget leaves room to pick the skill and no more. A project may " +
			"only tighten it.",
	},
	RuleSkillSetDescriptionBudget: {
		code:      "PRF7022",
		dimension: DimensionEconomy,
		catches: fmt.Sprintf("an installed set of skills whose names and descriptions sum past %d characters",
			maxSetDescriptionChars),
		why: "A set can grow one skill at a time even if every description fits its own budget. The host " +
			"loads one name and description per installed skill. The linked reference adds no listing. A " +
			"project may only tighten the budget.",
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
	maxDescriptionChars    = 200
	maxSetDescriptionChars = 2400
)

// SkillBudgets are the character budgets [KindSkillTemplate] holds skill
// listings to.
type SkillBudgets struct {
	// Description bounds one skill's description.
	Description int
	// Set bounds the names and descriptions of every listed skill together.
	Set int
}

// StrictSkillBudgets returns the budgets proofread ships, which a project may
// only tighten.
func StrictSkillBudgets() SkillBudgets {
	return SkillBudgets{Description: maxDescriptionChars, Set: maxSetDescriptionChars}
}

// ParseSkillBudgets reads a JSON object that tightens the strict budgets
// through its description and set keys. A key left out keeps its strict value.
// A value under 1, a value over its strict one or an unknown key is an error.
func ParseSkillBudgets(data []byte) (SkillBudgets, error) {
	var in struct {
		Description *int `json:"description"`
		Set         *int `json:"set"`
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&in); err != nil {
		return SkillBudgets{}, fmt.Errorf("read skill budgets: %w", err)
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return SkillBudgets{}, errors.New("read skill budgets: data after the object")
	}

	out := StrictSkillBudgets()

	var errs []error

	tighten := func(name string, set, strict *int) {
		switch {
		case set == nil:
		case *set < 1:
			errs = append(errs, fmt.Errorf("skill budget %s is %d: want 1 or more", name, *set))
		case *set > *strict:
			errs = append(errs, fmt.Errorf("skill budget %s is %d, over the strict %d: a project may only tighten it",
				name, *set, *strict))
		default:
			*strict = *set
		}
	}

	tighten("description", in.Description, &out.Description)
	tighten("set", in.Set, &out.Set)

	if err := errors.Join(errs...); err != nil {
		return SkillBudgets{}, err
	}

	return out, nil
}

// WithSkillBudgets holds [KindSkillTemplate] to b in place of
// [StrictSkillBudgets]. A caller reading b from a user parses it with
// [ParseSkillBudgets], which refuses a loosened budget.
func WithSkillBudgets(b SkillBudgets) Option { return func(o *options) { o.skillBudgets = &b } }

func (o options) listingBudgets() SkillBudgets {
	if o.skillBudgets != nil {
		return *o.skillBudgets
	}

	return StrictSkillBudgets()
}

// An escaped quote or backslash in a double-quoted YAML value lists as one
// character.
var yamlEscapes = strings.NewReplacer(`\\`, `\`, `\"`, `"`)

func listedChars(s string) int { return utf8.RuneCountInString(yamlEscapes.Replace(s)) }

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
		limit := o.listingBudgets().Description

		for _, e := range entries {
			if n := listedChars(e.description); n > limit {
				out = append(out, o.settle(s, descriptionCheck, Finding{
					Message: fmt.Sprintf("Cut the description to %d characters (it has %d): it loads into every "+
						"session whether or not the skill is used.", limit, n),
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

	chars := map[string]int{}

	var names []string

	total := 0

	for _, e := range entries {
		n := listedChars(e.name) + listedChars(e.description)
		total += n

		if _, ok := chars[e.name]; !ok {
			names = append(names, e.name)
		}

		chars[e.name] += n
	}

	limit := o.listingBudgets().Set
	if total <= limit {
		return nil
	}

	slices.SortStableFunc(names, func(a, b string) int { return chars[b] - chars[a] })

	largest := make([]string, 0, 3)
	for _, name := range names[:min(3, len(names))] {
		label := name
		if label == "" {
			label = "the unnamed skill"
		}

		largest = append(largest, fmt.Sprintf("%s %d", label, chars[name]))
	}

	return []Finding{o.settle(s, setDescriptionCheck, Finding{
		Message: fmt.Sprintf("Cut the set's names and descriptions to %d characters (they have %d): every one "+
			"loads into every session. The largest are %s.",
			limit, total, strings.Join(largest, ", ")),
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
