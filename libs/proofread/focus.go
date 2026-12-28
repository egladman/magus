package proofread

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

const (
	// RuleFocus reports a repeated sentence within one paragraph or item.
	RuleFocus Rule = "focus"
	// RuleDigression reports an aside interrupting a local explanation.
	RuleDigression Rule = "digression"
	// RuleProcedure reports an instruction that leaves a choice unspecified.
	RuleProcedure Rule = "procedure"
)

var localFormats = []Format{
	FormatMarkdown, FormatLines, FormatPlain, FormatDocComment, FormatCode, FormatStylesheet, FormatMessage,
}

var focusChecks = []check{
	{rule: RuleFocus, reads: localFormats, judge: localSentences(repetition)},
	{rule: RuleDigression, reads: localFormats, judge: localSentences(digression)},
	{rule: RuleProcedure, reads: localFormats, judge: localSentences(procedure)},
}

var focusTexts = map[Rule]ruleText{
	RuleFocus: {
		code:      "PRF1043",
		dimension: DimensionEconomy,
		catches:   "a sentence repeated within one paragraph or list item",
		why: "A second copy makes readers look for a distinction. The check compares neighboring sentences " +
			"and recognizes a simple condition moved intact. It preserves case, values and word order " +
			"within each clause. Repetition can be deliberate. This rule stays off pending calibration.",
	},
	RuleDigression: {
		code:      "PRF1044",
		dimension: DimensionStructure,
		catches:   "a labeled detour or a general aside between related steps",
		why: "A reader following a sequence has to pick it up again after an aside. The check looks for " +
			"an explicit change of topic or a generic aside between steps that resume the same topic. " +
			"A change of vocabulary alone says little. This rule stays off pending calibration.",
	},
	RuleProcedure: {
		code:      "PRF1045",
		dimension: DimensionStructure,
		catches:   "an instruction with a vague amount, an unnamed object or an unclear stopping point",
		why: "A reader may need a unit, a target or an observable result to follow a step. " +
			"Short commands can be complete. This check looks for specific ambiguous wording " +
			"in English instructions and stays off pending calibration.",
	},
}

type localSentence struct {
	text  string
	start int
}

// localSentences limits each comparison to the present sentence and the last
// two in the same block. The mask locates boundaries only. Using the masked
// words for equality would erase exactly the literals a reader needs.
func localSentences(judge func(a, b, c localSentence) (localSentence, string)) func(input) []Finding {
	return func(in input) []Finding {
		prose := in.prose
		if in.spec.Reader.Format == FormatMessage {
			prose = readProse(in.source, false)
		}

		var out []Finding

		for _, p := range paragraphs(prose, keep) {
			if p.head.heading || in.titleLine(p.head) || !authoredBlock(in, p) {
				continue
			}

			var a, b localSentence
			masked := mentionsMasked(p.text)
			for offset := 0; offset < len(masked); {
				end := sentenceEnd(masked, offset)
				chunk := p.text[offset:end]
				text := strings.TrimLeftFunc(chunk, unicode.IsSpace)
				c := localSentence{strings.TrimSpace(text), end - len(text)}
				offset = end

				if strings.HasPrefix(text, "'") || strings.HasPrefix(text, "`") ||
					strings.HasPrefix(text, "“") || strings.HasPrefix(text, `"`) {
					a, b = localSentence{}, localSentence{}

					continue
				}

				if at, message := judge(a, b, c); message != "" {
					out = append(out, localFinding(in, p, at, message))
				}

				a, b = b, c
			}
		}

		return out
	}
}

// A reader may have dropped a link target, a quoted marker or other text
// distinguishing two otherwise identical sentences. Abstain on those blocks.
func authoredBlock(in input, p paragraph) bool {
	for i, start := range p.starts {
		end := len(p.text)
		if i+1 < len(p.starts) {
			end = p.starts[i+1].offset - 1
		}

		source := in.source[start.line-1]
		if inQuote(source) || !strings.HasSuffix(source, p.text[start.offset:end]) {
			return false
		}
	}

	return true
}

func sentenceEnd(masked string, offset int) int {
	for offset < len(masked) {
		at := strings.IndexAny(masked[offset:], ".!?")
		if at < 0 {
			break
		}

		offset += at + 1
		tail := strings.TrimLeft(masked[offset:], "\"')]")
		next := strings.TrimLeftFunc(tail, unicode.IsSpace)
		if len(next) < len(tail) {
			return len(masked) - len(next)
		}
	}

	return len(masked)
}

func localFinding(in input, p paragraph, at localSentence, message string) Finding {
	position := func(offset int) (int, int) {
		i := p.lineIndex(offset)
		start := p.starts[i]
		end := len(p.text)
		if i+1 < len(p.starts) {
			end = p.starts[i+1].offset - 1
		}

		return start.line, 1 + len(in.source[start.line-1]) - (end - offset)
	}

	line, col := position(at.start)
	last, end := position(at.start + len(at.text))

	return Finding{Line: line, Column: col, EndLine: last, EndColumn: end, Match: at.text, Message: message}
}

func repetition(a, b, c localSentence) (localSentence, string) {
	if b.text != "" && strings.IndexFunc(c.text, unicode.IsSpace) >= 0 &&
		(sameSentence(b.text, c.text) || (a.text == c.text && genericAside.MatchString(b.text))) {
		return c, "This repeats an earlier sentence. Keep both only if the repetition helps the reader."
	}

	return localSentence{}, ""
}

func sameSentence(first, second string) bool {
	if first == second {
		return true
	}

	if strings.ContainsAny(first, "`\"“”") || strings.ContainsAny(second, "`\"“”") {
		return false
	}

	if strings.Contains(first, "  ") || strings.Contains(second, "  ") ||
		strings.IndexFunc(first, nonSpaceSeparator) >= 0 || strings.IndexFunc(second, nonSpaceSeparator) >= 0 {
		first = strings.Join(strings.Fields(first), " ")
		second = strings.Join(strings.Fields(second), " ")
	}

	return first == second || englishRestatement(first, second)
}

func nonSpaceSeparator(r rune) bool { return r != ' ' && unicode.IsSpace(r) }

// Moving an intact condition is safe only with a simple main clause.
// Preserve every other token, including negation and identifier case.
var (
	frontCondition = regexp.MustCompile(`^(If|When|Unless) ([^,;:.!?]+), (the [^,;:.!?]+)\.$`)
	backCondition  = regexp.MustCompile(`^(The [^,;:.!?]+) (if|when|unless) ([^,;:.!?]+)\.$`)
	scopeWord      = regexp.MustCompile(`\b(?:and|or|but|unless|if|when|only|except|until|before|after|because|while|then|also)\b`)
)

// Compare complete slots rather than the set of words. An event keeps its
// preposition, an action its count and a bound its subject and direction.
var (
	initialEvent = regexp.MustCompile(`^(On|After|Before) ([\pL-]+), ([a-z]+) (once|twice|one time|two times|1 time|2 times)\.$`)
	finalEvent   = regexp.MustCompile(`^([A-Z][a-z]+) (once|twice|one time|two times|1 time|2 times) (on|after|before) ([\pL-]+)\.$`)
	invariant    = regexp.MustCompile(`^(The [\pL-]+(?: [\pL-]+)?) (?:is never|never goes) (above|below) (zero|[0-9]+)\.$`)
)

func sameEvent(first, second string) bool {
	if !strings.Contains(first, ", ") {
		first, second = second, first
	}

	a := initialEvent.FindStringSubmatch(first)
	if a == nil || !imperatives[a[3]] {
		return false
	}

	b := finalEvent.FindStringSubmatch(second)
	if b == nil || a[2] != b[4] || !strings.EqualFold(a[1], b[3]) || !strings.EqualFold(a[3], b[1]) {
		return false
	}

	single := func(count string) bool { return count == "once" || count == "one time" || count == "1 time" }

	return single(a[4]) == single(b[2])
}

func sameInvariant(first, second string) bool {
	a := invariant.FindStringSubmatch(first)
	if a == nil {
		return false
	}

	b := invariant.FindStringSubmatch(second)
	zero := func(n string) bool { return n == "zero" || n == "0" }

	return b != nil && a[1] == b[1] && a[2] == b[2] && (a[3] == b[3] || (zero(a[3]) && zero(b[3])))
}

func englishRestatement(first, second string) bool {
	if strings.Contains(first, " never ") && sameInvariant(first, second) {
		return true
	}

	if (strings.Contains(first, ", ") || strings.Contains(second, ", ")) && sameEvent(first, second) {
		return true
	}

	if rest, ok := strings.CutPrefix(second, "In other words, the "); ok {
		return strings.HasPrefix(first, "The ") && first[4:] == rest
	}

	if strings.HasPrefix(first, "The ") {
		first, second = second, first
	}

	if !strings.HasPrefix(first, "If ") && !strings.HasPrefix(first, "When ") && !strings.HasPrefix(first, "Unless ") {
		return false
	}

	front := frontCondition.FindStringSubmatch(first)
	if front == nil || scopeWord.MatchString(front[2]) || scopeWord.MatchString(front[3]) {
		return false
	}

	back := backCondition.FindStringSubmatch(second)

	return back != nil && front[3][4:] == back[1][4:] && strings.EqualFold(front[1], back[2]) && front[2] == back[3]
}

var (
	topicShift   = regexp.MustCompile(`(?i)^(?:on an unrelated note|unrelated aside|to digress|as an unrelated aside)[,:] `)
	genericAside = regexp.MustCompile(`^[\pL-]+ (?:(?:has|have) a (?:long|rich) history(?: in [\pL-]+(?: [\pL-]+)?)?|` +
		`are a common (?:[\pL-]+ )?(?:method|technique|pattern|tool|primitive|concept)|come in many (?:forms|varieties|shapes)(?:, each with its own [\pL -]+)?)\.$`)
)

func digression(a, b, c localSentence) (localSentence, string) {
	if a.text == "" || b.text == "" || c.text == "" {
		return localSentence{}, ""
	}

	if topicShift.MatchString(b.text) {
		return b, "This aside announces a change of topic. Move it out of the sequence or show how it affects the next step."
	}

	if genericAside.MatchString(b.text) && sameTopic(a.text, c.text) && !continuesSubject(a.text, b.text, c.text) {
		return b, fmt.Sprintf("The text returns to %q after this general aside. Show why the aside matters here.", c.text)
	}

	return localSentence{}, ""
}

func continuesSubject(a, b, c string) bool {
	subject, _, _ := strings.Cut(b, " ")
	for _, neighbor := range []string{a, c} {
		for word := range strings.FieldsSeq(neighbor) {
			if strings.EqualFold(strings.Trim(word, ".,:;"), subject) {
				return true
			}
		}
	}

	return false
}

func sameTopic(a, c string) bool {
	if a == c {
		return true
	}

	start, _, _ := strings.Cut(a, " ")
	resume, _, _ := strings.Cut(c, " ")
	if resumedAction[start] == resume && resume != "" {
		return true
	}

	words := make(map[string]bool)
	for w := range strings.FieldsSeq(a) {
		if term := strings.Trim(w, ".,:;"); len(term) > 4 && !topicGlue[term] {
			words[term] = true
		}
	}

	for w := range strings.FieldsSeq(c) {
		if words[strings.Trim(w, ".,:;")] {
			return true
		}
	}

	return false
}

var resumedAction = map[string]string{"Stop": "Restart", "Pause": "Resume", "Disable": "Enable", "Open": "Close"}

var topicGlue = wordSet("before", "after", "there", "their", "these", "those", "which", "should", "would", "could", "about")
