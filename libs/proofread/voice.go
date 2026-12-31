package proofread

import (
	_ "embed"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/txtar"
)

// The rules in this file hold Markdown and pull request text to plain,
// prescriptive technical writing: it describes the code as it stands for a
// reader who never saw the request, the conversation or the tool behind it.

// leadFloor is the fewest words a pull request's lead paragraph may hold. The
// shortest lead among the 60 pull requests before #557 that opened with a
// paragraph held 12, and each of those named a problem and a change.
const leadFloor = 12

var (
	// sentenceBreak ends a sentence, past any closing quote or bracket.
	sentenceBreak = regexp.MustCompile(`[.!?]["')\]]*\s+`)

	// replyOpener opens a sentence that answers a request: it points at the
	// change or at the author where a description names the code.
	replyOpener = regexp.MustCompile(`^(?:This (?:PR|pull request|change|commit|patch)\b|` +
		`Here(?:'s| is| are)\b|I(?:'ve| have)\b|Let me\b)`)

	// conversation refers to an exchange the reader was not part of.
	conversation = regexp.MustCompile(`(?i)\b(?:as (?:requested|discussed)|per your|` +
		`address(?:es|ed|ing)? (?:the |your |all )?(?:review(?:er)? )?(?:feedback|review comments))\b`)

	// youAsked is a conversation only in a pull request. A page addresses its
	// reader as the one who runs magus, so "the run you asked for" names a
	// command there.
	youAsked = regexp.MustCompile(`(?i)\byou asked\b`)

	// boldLabel opens a list item with a label in bold, its colon inside or
	// after the bold: `**Cache:** text` or `**Cache**: text`. A bold headline
	// that ends in a period, as a changelog fragment opens, is a sentence.
	boldLabel = regexp.MustCompile(`^(?:\*\*|__)[^*_]{1,80}?(?::(?:\*\*|__)|(?:\*\*|__)\s*:)`)

	// stockLabel is a section label a reply generator emits, standing alone on
	// a line or as a heading.
	stockLabel = regexp.MustCompile(`(?i)^(?:\*\*|__)?(?:summary|changes|test plan|testing|overview|motivation|` +
		`description|context|background|what changed|why)(?:\*\*|__)?:?(?:\*\*|__)?$`)
)

// replyVoice reports text that answers a prompt the reader never saw: a reply
// opener, a reference to a conversation, and a list item that opens with a bold
// label, which turns a sentence into a form to fill in. A pull request or a
// reply also may not carry a stock section label, alone on a line or as a
// heading; a heading that names its section ("What changes", "Not verified")
// is allowed past a description's lead. The lead's own opener and heading are
// lead-context's to report wherever it runs.
//
// A reply is one person answering another in a thread they share, so its
// openers ("I've pushed") and its references to that thread are left alone.
func replyVoice(in input) []Finding {
	leadAt := 0
	if in.reports(leadContextCheck) {
		leadAt = leadLine(in.lines)
	}

	sectioned := in.spec.Reader.Sections

	var out []Finding

	for _, ln := range in.prose {
		switch body := strings.TrimSpace(ln.body()); {
		case ln.heading:
			if sectioned && ln.line != leadAt && stockLabel.MatchString(body) {
				out = append(out, Finding{
					Message: fmt.Sprintf("Rename the heading '%s': a stock label answers a prompt the reader never "+
						"saw; name the section's subject in sentence case, as in 'What changes' or 'Not verified'.", body),
					Match: body, Line: ln.line,
				})
			}
		case sectioned && (!in.spec.Reader.Titled || ln.line > 1) && stockLabel.MatchString(body):
			out = append(out, Finding{
				Message: fmt.Sprintf("Drop the section label '%s': say the thing itself.", body),
				Match:   body, Line: ln.line,
			})
		case ln.item && !in.spec.Compact:
			// compact-markup reports every emphasis marker in compact text.
			if m := boldLabel.FindString(body); m != "" {
				out = append(out, Finding{
					Message: fmt.Sprintf("Drop the bold label '%s': write the item as a sentence "+
						"that opens with its subject.", m),
					Match: m, Line: ln.line,
				})
			}
		}
	}

	if in.spec.Review {
		return out
	}

	for _, para := range paragraphs(in.prose, mentionsMasked) {
		for _, start := range sentenceStarts(para.text) {
			lead := strings.TrimLeft(para.text[start:], "*_(")
			m := replyOpener.FindString(lead)

			line := para.lineAt(start)
			if m == "" || line == leadAt {
				continue
			}

			out = append(out, Finding{
				Message: fmt.Sprintf("Open with the subject, not '%s': state what the code does for a reader "+
					"who never saw the request.", m),
				Match: m, Line: line,
			})
		}

		spans := conversation.FindAllStringIndex(para.text, -1)
		if in.spec.Prompted {
			spans = append(spans, youAsked.FindAllStringIndex(para.text, -1)...)
			slices.SortFunc(spans, func(a, b []int) int { return a[0] - b[0] })
		}

		for _, at := range spans {
			m := para.text[at[0]:at[1]]
			out = append(out, Finding{
				Message: fmt.Sprintf("Drop '%s': the reader never saw that conversation; state the reason itself.", m),
				Match:   m, Line: para.lineAt(at[0]),
			})
		}
	}

	return out
}

// sentenceStarts returns the offset of each sentence in text.
func sentenceStarts(text string) []int {
	starts := []int{0}
	for _, m := range sentenceBreak.FindAllStringIndex(text, -1) {
		if m[1] < len(text) {
			starts = append(starts, m[1])
		}
	}

	return starts
}

var (
	// future is a claim in the future tense; tense skips the noun in "at will".
	future = regexp.MustCompile(`\b(?:[Ww]ill|[Ww]on't|\w+'ll)\b`)

	// changeActor is a first-person account of a change: the author as the
	// subject of a change verb, or the change as the author's.
	changeActor = regexp.MustCompile(`\b(?:I|[Ww]e)(?:'ve| have| had)?\s+(?:added|changed|fixed|removed|` +
		`updated|moved|renamed|made|replaced|refactored|introduced|implemented|dropped|rewrote|rewritten|` +
		`switched|split|reworked|bumped|deleted|cleaned|extracted|wired|tightened|reverted|migrated|` +
		`converted|simplified|adjusted|tweaked|landed|shipped)\b|\b[Oo]ur (?:change|fix|patch|refactor|` +
		`rewrite|commit|PR|pull request)\b`)

	// firstPerson is the author in the first person singular.
	firstPerson = regexp.MustCompile(`\b(?:I|I'm|I'd|I'll|I've|me|my|myself)\b`)
)

// tense reports a claim in the future tense. Prose describes the code after
// the change in the present tense; a section [WithFutureSections] names may
// speak of later work.
func tense(in input) []Finding {
	var out []Finding

	later := futureLines(in.source, in.opts.futureSections)
	for _, para := range paragraphs(in.prose, mentionsMasked) {
		for _, at := range future.FindAllStringIndex(para.text, -1) {
			m := para.text[at[0]:at[1]]
			if strings.EqualFold(m, "will") && strings.HasSuffix(strings.ToLower(para.text[:at[0]]), "at ") {
				continue
			}
			if later[para.lineAt(at[0])] {
				continue
			}

			out = append(out, Finding{
				Message: fmt.Sprintf("Write the present tense, not '%s': describe what the code does.", m),
				Match:   m, Line: para.lineAt(at[0]),
			})
		}
	}

	return out
}

// changeActorAccount reports "we", "I" or "our" as the actor of a change. A
// page names the code as the actor. A signed text does not carry the rule:
// its author is "I" there. A Markdown page may still speak as the project
// ("we believe", "our users"), the voice docs/design/ and the decision
// records argue in.
func changeActorAccount(in input) []Finding {
	var out []Finding

	for _, para := range paragraphs(in.prose, mentionsMasked) {
		for _, at := range changeActor.FindAllStringIndex(para.text, -1) {
			m := para.text[at[0]:at[1]]
			out = append(out, Finding{
				Message: fmt.Sprintf("Name the code, not the author, in '%s': say what the change does.", m),
				Match:   m, Line: para.lineAt(at[0]),
			})
		}
	}

	return out
}

// WithFutureSections names the Markdown headings whose sections may speak in
// the future tense, such as a list of follow-up work. A name matches a
// heading's text without its #s, ignoring case.
func WithFutureSections(names ...string) Option {
	return func(o *options) { o.futureSections = append(o.futureSections, names...) }
}

// futureLines are the 1-based lines of source under a heading names lists,
// up to the next heading of the same or a higher level.
func futureLines(source, names []string) map[int]bool {
	out := map[int]bool{}
	if len(names) == 0 {
		return out
	}

	level := 0
	for i, line := range source {
		trimmed := strings.TrimSpace(line)
		if hashes := len(trimmed) - len(strings.TrimLeft(trimmed, "#")); hashes > 0 && hashes <= 6 {
			title := strings.TrimSpace(trimmed[hashes:])
			switch {
			case slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, title) }):
				level = hashes
				continue
			case level > 0 && hashes <= level:
				level = 0
			}
		}
		if level > 0 {
			out[i+1] = true
		}
	}

	return out
}

func within(offset int, spans [][]int) bool {
	for _, s := range spans {
		if s[0] <= offset && offset < s[1] {
			return true
		}
	}

	return false
}

// hedging softens a claim. A modal alone is left out: "a workspace may
// declare" grants permission, and "the value may be empty" or "a wait that
// might still end" states a contract a caller relies on. Only a modal before a
// verb of benefit hedges: "might fix" claims a fix without making it. A modal
// before potentially, conceivably or theoretically hedges whatever follows.
// "tries to" counts only with the change as its subject: in all 7 labeled
// firings with another subject it named what code attempts ("the retry logic
// tries to get the script").
var hedging = regexp.MustCompile(`\b(?:(?:[Mm]ay|[Mm]ight|[Cc]ould) (?:help|improve|reduce|speed up|fix|solve|` +
	`prevent|avoid|be worth)|[Ss]hould probably|[Pp]robably|[Aa]ims? to|` +
	`(?:PR|pull request|change|patch|commit|fix) tries to|[Hh]opefully|[Aa]rguably|` +
	`[Pp]erhaps|[Ss]eems? to|[Ii]t seems|(?:[Cc]ould|[Mm]ight|[Mm]ay|[Ww]ould|[Cc]an) ` +
	`(?:potentially|conceivably|theoretically)|[Pp]otentially possibly|[Cc]onceivably)\b`)

var (
	// limitHeading names a section that states what was not checked or where the
	// work departs from the plan.
	limitHeading = regexp.MustCompile(`(?i)\b(?:not (?:verified|measured|tested)|untested|limits)\b|` +
		`^(?:cut|changed from plan|not done)\b`)

	// limitOpener opens a sentence or bullet that states a limit or a divergence.
	limitOpener = regexp.MustCompile(`(?i)^(?:(?:not (?:measured|tested|verified)|untested)\b|` +
		`(?:cut|changed from plan|not done|not verified):)`)
)

// limitSections returns, for each paragraph, whether it sits in a section
// whose heading names what was not checked ("Not verified", "Limits").
func limitSections(paras []paragraph) []bool {
	out := make([]bool, len(paras))
	in := false

	for i, para := range paras {
		if para.head.heading {
			in = limitHeading.MatchString(para.text)

			continue
		}

		out[i] = in
	}

	return out
}

// statesLimit reports whether the sentence of para that holds offset says what
// was not checked, by its opener or by the section it sits in. Such a sentence
// scopes a claim, which is what hedge and claim ask a writer to do.
func statesLimit(para paragraph, inLimits bool, offset int) bool {
	return inLimits || limitOpener.MatchString(strings.TrimLeft(para.text[sentenceAt(para.text, offset):], "*_("))
}

// sentenceAt returns the offset of the sentence of text that holds offset.
func sentenceAt(text string, offset int) int {
	start := 0

	for _, s := range sentenceStarts(text) {
		if s > offset {
			break
		}

		start = s
	}

	return start
}

// hedge reports a softener qualifying a claim. A sentence that states a limit
// ("Not measured on Linux") is exempt: it scopes the claim rather than
// softening it. So are another author's words, quoted or reported ("the plan
// argues the level is probably right").
func hedge(in input) []Finding {
	var out []Finding

	paras := paragraphs(in.prose, mentionsMasked)
	limits := limitSections(paras)

	for i, para := range paras {
		for _, at := range findAllIndex(hedging, para.text, false) {
			if statesLimit(para, limits[i], at[0]) || singleQuoted(para.text, at[0]) ||
				reported.MatchString(sentenceBefore(para.text, at[0])) {
				continue
			}

			m := para.text[at[0]:at[1]]
			out = append(out, Finding{
				Message: fmt.Sprintf("Drop '%s': state the claim, or the condition under which it holds.", m),
				Match:   m, Line: para.lineAt(at[0]),
			})
		}
	}

	return unquoted(in, out)
}

// reported is a verb reporting another author's words.
var reported = regexp.MustCompile(`\b(?:argues|argued|says|said|claims|claimed|suggests|suggested|writes|wrote)\b`)

//go:embed attribution.txtar
var attributionData []byte

var attributionNames = readAttributionNames()

func readAttributionNames() map[string]string {
	names := make(map[string]string)
	for _, f := range txtar.Parse(attributionData).Files {
		if _, ok := names[f.Name]; ok {
			panic("proofread: duplicate attribution entry " + f.Name)
		}
		names[f.Name] = strings.TrimSpace(string(f.Data))
	}

	required := []string{"credit", "review", "product", "tokenizer", "model", "guidance"}
	for _, key := range required {
		if names[key] == "" {
			panic("proofread: missing or empty attribution entry " + key)
		}
	}
	if len(names) != len(required) {
		panic("proofread: unknown attribution entry")
	}

	return names
}

func attributionPattern(lines string) string {
	names := strings.Split(lines, "\n")
	for i, name := range names {
		if strings.TrimSpace(name) == "" {
			panic("proofread: empty attribution name")
		}
		names[i] = regexp.QuoteMeta(name)
	}

	return strings.Join(names, "|")
}

var (
	// credit names a tool as the producer of the work. "written by an agent"
	// is left out: the product records what agents write, so on a page that
	// is subject matter.
	credit = regexp.MustCompile(`(?i)\bco-authored-by\b|🤖|` +
		`\b(?:generated|written|drafted|authored|produced|created|assisted|co-written) (?:with|by|using|via) ` +
		`(?:the help of )?\[?(?:` + attributionPattern(attributionNames["credit"]) +
		`|an? (?:ai assistant|ai|llm|language model))\b`)

	// narrative recounts how the work went, which a reader of the result
	// cannot see and does not need.
	narrative = regexp.MustCompile(`(?i)\b(?:(?:in|during|from|earlier in) (?:this|the previous|the last) ` +
		`(?:conversation|chat)|the (?:original )?prompt (?:asked|said|wanted)|` +
		`(?:after|over|took) (?:several|a few|many|multiple|\d+) iterations)\b`)

	// workNarrative is narrative only in a pull request. On a page "this
	// session" is a Buzz or agent session, "the report above" a section of the
	// page, and an agent finding or fixing something is what the product
	// documents; in a pull request each is the story of how the change was
	// made.
	workNarrative = regexp.MustCompile(`(?i)\b(?:this (?:week's )?session|the report above|as reported|` +
		`branch report|(?:the|an?|my|our) (?:sub)?agent(?:'s)? (?:found|implemented|built|fixed|reported|wrote|` +
		`discovered|verified|measured|investigated|drafted|produced|suggested|proposed))\b`)

	// Reviews report bare names but can discuss a product or its files.
	toolName = regexp.MustCompile(`(?i)(?:^|[^./\w-])(` + attributionPattern(attributionNames["review"]) + `)\b`)
)

// attribution reports credit to a tool or an agent and an account of how the
// work was produced. This repository's product is about agents, so "agent",
// "subagent", "prompt" and "session" are its subject matter in every kind of text:
// the rule fires on them only in a narrative of the work's making, and a page
// documents what agents do where a pull request would narrate it.
func attribution(in input) []Finding {
	var out []Finding

	report := func(m string, line int) {
		out = append(out, Finding{
			Message: fmt.Sprintf("Drop '%s': describe the change, not who or what produced it.", m),
			Match:   m, Line: line,
		})
	}

	// A reply and a description are both posted to a review, so a tool or an
	// agent credited in either is the story of the work.
	patterns := []*regexp.Regexp{credit}
	if !in.spec.Review {
		patterns = append(patterns, narrative)
	}

	if in.spec.ToReviewers {
		patterns = append(patterns, workNarrative)
	}

	for _, para := range paragraphs(in.prose, mentionsMasked) {
		var spans [][]int
		for _, re := range patterns {
			spans = append(spans, re.FindAllStringIndex(para.text, -1)...)
		}

		if in.spec.ToReviewers {
			for _, at := range toolName.FindAllStringSubmatchIndex(para.text, -1) {
				if !namesProduct(para.text, at[2], at[3]) && !within(at[2], spans) {
					spans = append(spans, at[2:4])
				}
			}
		}

		slices.SortFunc(spans, func(a, b []int) int { return a[0] - b[0] })

		for _, at := range spans {
			report(para.text[at[0]:at[1]], para.lineAt(at[0]))
		}
	}

	return out
}

// namesProduct reports whether the tool name at text[start:end] is part of a
// product name, slug, file or path.
func namesProduct(text string, start, end int) bool {
	if strings.HasPrefix(strings.ToLower(text[start:]), strings.ToLower(attributionNames["product"])) {
		return true
	}

	rest := text[end:]

	return len(rest) > 1 && strings.ContainsRune("-./", rune(rest[0])) && isWordByte(rest[1])
}

func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// leadLine returns the line of a pull request's first block of description,
// the first non-blank line after the title, or 0 when there is none.
func leadLine(lines []string) int {
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) != "" {
			return i + 1
		}
	}

	return 0
}

var (
	// defect states what went wrong. Present-tense negations ("does not
	// block") are left out: they describe the new behavior as often as the old.
	defect = regexp.MustCompile(`(?i)\b(?:fail(?:s|ed)|broke|breaks|lag(?:s|ged)|could not|couldn't|did not|` +
		`didn't|never|(?:was|were|is|are) missing|(?:stayed|went) stale|(?:is|was|were|are) red|died|dies|` +
		`panicked|crashed)\b`)

	// leadIntent marks the purpose of the change: what it sets out to do, or what
	// a reader no longer has to.
	leadIntent = regexp.MustCompile(`(?i)\b(?:so that|in order to|to|lets?|allows?|now|no longer|goal|meant to)\b|\bcan\s`)
)

// leadExample is a lead in the order lead-context asks for, from #570.
const leadExample = "'Make the first query after an edit answer from a graph that is already current. " +
	"The warm caches lagged behind edits, so that query paid for the rebuild inline.'"

// leadContext reports a description whose lead does not state the intent: what
// the change set out to do and why. A lead on a defect with no intent in its
// first two sentences is advised only, since intent has words no list holds.
// 60 of the last 200 merged pull requests' 190 leads opened on a defect.
func leadContext(in input) []Finding {
	const ask = "open the description with what the change sets out to do and why, then what was built, then " +
		"where it differs from the plan, as in " + leadExample

	line := leadLine(in.lines)
	if line == 0 {
		return []Finding{{Message: "No description: " + ask}}
	}

	first := in.lines[line-1]
	body := strings.TrimLeft(first, " \t")

	var problem string

	switch {
	case strings.HasPrefix(body, "```") || strings.HasPrefix(body, "~~~") || len(first)-len(body) >= 4:
		problem = "It opens with code"
	case headingMarker(body) > 0:
		problem = "It opens with a heading"
	case listMarker(body) > 0:
		problem = "It opens with a list"
	}

	if problem != "" {
		return []Finding{{Message: problem + ": " + ask, Match: strings.TrimSpace(first), Line: line}}
	}

	for _, para := range paragraphs(in.prose, mentionsMasked) {
		if para.head.line != line {
			continue
		}

		if m := replyOpener.FindString(strings.TrimLeft(para.text, "*_(")); m != "" {
			return []Finding{{Message: fmt.Sprintf("It opens with '%s': %s", m, ask), Match: m, Line: line}}
		}

		if n := len(strings.Fields(para.text)); n < leadFloor {
			return []Finding{{
				Message: fmt.Sprintf("Its lead holds %d words, too few to carry a reason (at least %d): %s",
					n, leadFloor, ask),
				Line: line,
			}}
		}

		first, near := para.text, para.text
		if starts := sentenceStarts(first); len(starts) > 1 {
			first = first[:starts[1]]
			if len(starts) > 2 {
				near = near[:starts[2]]
			}
		}

		if at := defect.FindStringIndex(first); at != nil && !leadIntent.MatchString(near) {
			m := first[at[0]:at[1]]

			return []Finding{{
				Message: fmt.Sprintf("The lead opens on the defect '%s': open with what the change sets out to do "+
					"and give the defect as the reason, as in %s", m, leadExample),
				Match: m, Line: para.lineAt(at[0]), Decision: DecisionAdvise,
			}}
		}
	}

	return nil
}
