package proofread

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// RuleThirdPerson reports a signed text that refers to its own author as a
// third party. That is the author's name, or a designator such as "the
// person" stating a decision. Proofread cannot tell who signed a text, so the
// caller names the author with [WithAuthorNames] and [WithAuthorDesignators].
const RuleThirdPerson Rule = "third-person"

// WithAuthorNames names the author of the judged text, for [RuleThirdPerson].
// Each name counts as a whole word in any case. A one-word name that is also
// a common word, such as Will, counts only in title case. With no names and no
// designators the rule judges nothing.
func WithAuthorNames(names ...string) Option {
	return func(o *options) { o.authorNames = append(o.authorNames, names...) }
}

// WithAuthorDesignators names the role phrases a workspace uses for the
// author, such as "the person", for [RuleThirdPerson]. A designator also has
// a generic reading, so it counts only where it states a decision. That is
// before a verb of deciding, as a passive agent, in "the person's ruling", or
// after "per".
func WithAuthorDesignators(phrases ...string) Option {
	return func(o *options) { o.authorDesignators = append(o.authorDesignators, phrases...) }
}

// A strong verb or noun states an authority anywhere. A decision verb counts
// where its subject heads the clause, not in "the model the user picked". A
// saying verb also reports input, so it needs a date.
const (
	strongVerbs   = `ruled|overruled|vetoed|decreed|signed off`
	decisionVerbs = `decided|picked|chose|chosen|approved|rejected|settled|agreed|confirmed|accepted|declined|` +
		`made the call`
	sayingVerbs = `asked|said|wanted|requested|preferred|insisted|told|specified|directed|instructed|called for`
	strongNouns = `ruling|rulings|verdict|veto|sign-off`
	weakNouns   = `pick|picks|decision|decisions|call|choice|choices|request|preference|direction|instruction|` +
		`instructions|approval|word`
	// auxiliary admits a perfect or an adverb: "the person has already ruled".
	auxiliary = `\s+(?:(?:has|had|have)\s+)?(?:(?:already|just|also|explicitly|since|then)\s+)?`
)

var (
	// episodic dates a decision: a month-day, an ISO date, or a word for
	// when in a session it was made.
	episodic = regexp.MustCompile(`(?i)\b(?:\d{4}-\d{2}-\d{2}|\d{1,2}-\d{1,2}|earlier|yesterday|today|` +
		`this morning|last (?:night|week|session)|(?:mon|tues|wednes|thurs|fri|satur|sun)day)\b`)
	// clauseOpeners end the words before a designator that opens a clause.
	// A comma is none: "before this, the user chose" describes a product.
	clauseOpeners = regexp.MustCompile(`(?i)(?:^|[;:(]|\b(?:and|but|so|as))\s*$`)
	// signedTrailer is a trailer naming a person by email, such as
	// Signed-off-by. It records who; it is no sentence of the text.
	signedTrailer = regexp.MustCompile(`^\s*[A-Za-z][A-Za-z0-9-]*: .*<[^<>\s]+@[^<>\s]+>\s*$`)
	// handle is an @mention, which names an account.
	handle = regexp.MustCompile(`@[A-Za-z0-9][A-Za-z0-9_-]*`)
)

// designatorFrame is one shape in which a designator states a decision. The
// pattern's first group is the designator.
type designatorFrame struct {
	pattern *regexp.Regexp
	// strong frames count anywhere; the rest only where subject holds or the
	// sentence dates the decision.
	strong bool
	// subject is set where the designator is the subject of a decision verb,
	// which decides when the designator heads its clause.
	subject bool
	// bare refuses a possessive designator: "per the person" cites the
	// author, "per the person's workspace" does not.
	bare bool
}

func designatorFrames(phrase string) []designatorFrame {
	d := `(` + strings.ReplaceAll(regexp.QuoteMeta(phrase), " ", `\s+`) + `)`
	frame := func(pattern string, strong, subject bool) designatorFrame {
		return designatorFrame{pattern: regexp.MustCompile(`(?i)` + pattern), strong: strong, subject: subject}
	}
	weakVerbs := decisionVerbs + `|` + sayingVerbs
	per := frame(`\bper\s+`+d+`\b`, true, false)
	per.bare = true

	return []designatorFrame{
		per,
		frame(`\bat\s+`+d+`'s\s+(?:request|direction|instruction|insistence)\b`, true, false),
		frame(`\b`+d+auxiliary+`(?:`+strongVerbs+`)\b`, true, true),
		frame(`\b`+d+auxiliary+`(?:`+decisionVerbs+`)\b`, false, true),
		frame(`\b`+d+auxiliary+`(?:`+sayingVerbs+`)\b`, false, false),
		frame(`\b(?:`+strongVerbs+`)(?:\s+out)?\s+by\s+`+d+`\b`, true, false),
		frame(`\b(?:`+weakVerbs+`)(?:\s+out)?\s+by\s+`+d+`\b`, false, false),
		frame(`\b`+d+`'s\s+(?:`+strongNouns+`)\b`, true, true),
		frame(`\b`+d+`'s\s+(?:`+weakNouns+`)\b`, false, false),
	}
}

// thirdPerson reports each of the author's names, and each designator in a
// frame of deciding, in the author's own words. Code spans, quotes, block
// quotes, URLs, @mentions and signed trailers are mentions.
func thirdPerson(in input) []Finding {
	names := longestFirst(in.opts.authorNames)
	designators := longestFirst(in.opts.authorDesignators)

	if len(names) == 0 && len(designators) == 0 {
		return nil
	}

	frames := make([][]designatorFrame, len(designators))
	for i, phrase := range designators {
		frames[i] = designatorFrames(phrase)
	}

	var out []Finding

	for _, para := range paragraphs(in.prose, voiceMasked) {
		signed := func(at int) bool {
			line := para.lineAt(at)
			return line > 0 && line <= len(in.source) && signedTrailer.MatchString(in.source[line-1])
		}

		out = append(out, authorNamed(para, names, signed)...)

		for i, phrase := range designators {
			out = append(out, designatorFramed(para, phrase, frames[i], signed)...)
		}
	}

	return unquoted(in, out)
}

// authorNamed reports each name in para outside a signed trailer. A longer
// name claims its span first, so "Eli Gladman" is one finding, not two.
func authorNamed(para paragraph, names []string, signed func(int) bool) []Finding {
	var (
		out     []Finding
		claimed [][2]int
	)

	for _, name := range names {
		re := namePattern(name)
		for _, at := range re.FindAllStringIndex(para.text, -1) {
			if signed(at[0]) || slices.ContainsFunc(claimed, func(c [2]int) bool { return at[0] < c[1] && c[0] < at[1] }) {
				continue
			}

			claimed = append(claimed, [2]int{at[0], at[1]})
			m := para.text[at[0]:at[1]]
			out = append(out, Finding{
				Message: fmt.Sprintf("Drop '%s': this text is published as its author, so the reader takes '%s' "+
					"for someone else; say \"I\", state the reason itself, or link the decision record.", m, m),
				Match: m, Line: para.lineAt(at[0]),
			})
		}
	}

	return out
}

// commonWordNames are given names that are also common English words, so
// "will" and "mark" in lowercase are the words.
var commonWordNames = []string{
	"art", "bill", "buck", "carol", "chase", "chip", "cliff", "dash", "dawn", "dean", "drew", "earl", "faith",
	"frank", "grace", "guy", "hope", "hunter", "iris", "jack", "jay", "joy", "june", "lily", "mark", "max",
	"may", "miles", "nick", "pat", "pearl", "penny", "ray", "reed", "rich", "rob", "robin", "rose", "ruby",
	"sage", "skip", "summer", "victor", "wade", "ward", "will", "win", "woody",
}

// namePattern matches name as a whole word in any case. A one-word name
// that is also a common word matches only in title case.
func namePattern(name string) *regexp.Regexp {
	quoted := strings.ReplaceAll(regexp.QuoteMeta(name), " ", `\s+`)
	if strings.Contains(name, " ") || !slices.Contains(commonWordNames, strings.ToLower(name)) {
		return regexp.MustCompile(`(?i)\b` + quoted + `\b`)
	}

	return regexp.MustCompile(`\b` + strings.ToUpper(name[:1]) + strings.ToLower(name[1:]) + `\b`)
}

// designatorFramed reports each frame of deciding phrase stands in, once per
// occurrence of the designator.
func designatorFramed(para paragraph, phrase string, frames []designatorFrame, signed func(int) bool) []Finding {
	var out []Finding

	seen := map[int]bool{}

	for _, f := range frames {
		for _, at := range f.pattern.FindAllStringSubmatchIndex(para.text, -1) {
			start := at[2]
			if seen[start] || signed(start) || !f.decides(para.text, at) {
				continue
			}

			seen[start] = true
			m := para.text[at[0]:at[1]]
			out = append(out, Finding{
				Message: fmt.Sprintf("Drop '%s': the reader takes '%s' for someone else, since the text is "+
					"published as its author; state the reason itself, or link the decision record.", m, phrase),
				Match: m, Line: para.lineAt(start),
			})
		}
	}

	return out
}

// decides reports whether the frame matched at states a decision. A weak
// frame needs a subject heading its clause, or a date in the sentence.
func (f designatorFrame) decides(text string, at []int) bool {
	if f.bare && strings.HasPrefix(text[at[1]:], "'s") {
		return false
	}

	if f.strong {
		return true
	}

	if f.subject && clauseOpeners.MatchString(sentenceBefore(text, at[2])) {
		return true
	}

	return episodic.MatchString(sentenceHolding(text, at[0]))
}

// voiceMasked blanks the mentions [mentionsMasked] blanks, and the URLs and
// @mentions that name an account rather than a person.
func voiceMasked(s string) string {
	s = mentionsMasked(s)
	blank := func(m string) string { return strings.Repeat(" ", len(m)) }
	s = urls.ReplaceAllStringFunc(s, blank)

	return handle.ReplaceAllStringFunc(s, blank)
}

// longestFirst drops blanks and duplicates and orders the rest longest first,
// so a full name is matched before its first word.
func longestFirst(phrases []string) []string {
	out := slices.DeleteFunc(slices.Clone(phrases), func(p string) bool { return strings.TrimSpace(p) == "" })
	slices.SortFunc(out, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), strings.Compare(a, b)) })

	return slices.Compact(out)
}
