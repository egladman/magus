package proofread

import (
	"maps"
	"slices"

	"github.com/egladman/magus/libs/diagnostics"
)

// RuleDoc is one rule as its reference page shows it, in the shape a magus
// guard rule is catalogued in.
type RuleDoc struct {
	Name Rule             `json:"name"`
	Code diagnostics.Code `json:"code"`
	// Kinds are the kinds of text the rule judges.
	Kinds []Kind `json:"kinds"`
	// Reads are the formats the rule's judge can read, so the formats a
	// declared kind must read to judge by it.
	Reads []Format `json:"reads"`
	// Decisions is the rule's default on each of Kinds: [DecisionOff] on every
	// kind for a house rule.
	Decisions map[Kind]Decision `json:"decisions"`
	// House marks a rule that encodes one repository's conventions rather than
	// plain writing, so it runs only where a decisions table names it.
	House bool `json:"house"`
	// Weight is what one advise finding of the rule costs a text's [Grade], 0
	// for a rule no labeling round measured.
	Weight float64 `json:"weight"`
	// Dimension is what the rule protects for the reader.
	Dimension Dimension `json:"dimension"`
	// Catches says in one line what the rule fires on.
	Catches string `json:"catches"`
	// Why is the reason for the rule and for its defaults, as measured.
	Why string `json:"why"`
}

// URL is the page that documents the rule, the one a [Finding] links to.
func (d RuleDoc) URL() string { return prf.URL(d.Code) }

// Codes returns every rule's PRF code in [Rules] order, for an entry point registering the
// catalog's prefix with diagnostics.RegisterCatalog.
func Codes() []diagnostics.Code {
	docs := Catalog()
	out := make([]diagnostics.Code, len(docs))
	for i, d := range docs {
		out[i] = d.Code
	}
	return out
}

// Catalog returns every rule in [Rules] order.
func Catalog() []RuleDoc {
	out := make([]RuleDoc, len(checks))

	for i, c := range checks {
		var judged []Kind

		decisions := map[Kind]Decision{}

		for j := range builtinKinds {
			s := &builtinKinds[j]
			if s.judges(c.rule) {
				judged = append(judged, s.Name)
				decisions[s.Name] = c.defaultDecision(s)
			}
		}

		t := ruleTexts[c.rule]
		out[i] = RuleDoc{
			Name: c.rule, Code: t.code, Kinds: judged, Reads: slices.Clone(c.reads), Decisions: decisions,
			House: isHouse(c.rule), Weight: weights[c.rule], Catches: t.catches, Why: t.why, Dimension: t.dimension,
		}
	}

	return out
}

const ruleBase = "https://eli.gladman.cc/magus/reference/proofread/"

// prf is the domain of the PRF codes: a code's page is its rule's page.
var prf = diagnostics.New(func(c diagnostics.Code) string {
	for r, t := range ruleTexts {
		if t.code == c {
			return ruleBase + string(r) + "/"
		}
	}

	return ""
})

type ruleText struct {
	code         diagnostics.Code
	dimension    Dimension
	catches, why string
}

// Dimension is what a rule protects for the reader, the axis a finding is
// counted on: shaped after the MQM error typology, with Hyland's metadiscourse
// inside stance and evidence. A rule's PRF family says where it came from; its
// dimension says what it costs the reader.
type Dimension string

const (
	// DimensionEvidence is whether a claim carries what supports it.
	DimensionEvidence Dimension = "evidence"
	// DimensionStance is how the writer stands toward the reader and the work:
	// tone, hedging, credit and blame.
	DimensionStance Dimension = "stance"
	// DimensionStructure is the order a reader meets things in: a lead, a
	// heading, a step, a subject line.
	DimensionStructure Dimension = "structure"
	// DimensionEconomy is words that cost reading time and carry nothing.
	DimensionEconomy Dimension = "economy"
	// DimensionConventions is the house's spelling, typography and form.
	DimensionConventions Dimension = "conventions"
)

// ruleTexts numbers the rules by family: PRF1xxx the shape of a text, PRF2xxx
// tone, PRF3xxx claims and hedges, PRF4xxx generated-writing tells, PRF5xxx
// house style, PRF6xxx doc comments, PRF7xxx agent instructions, PRF8xxx
// review replies and PRF9xxx messages a program prints. A code is never
// reused: a retired rule keeps its number out of circulation. Each family
// file keeps its own rules' texts beside their checks.
var ruleTexts = mergeTexts(coreTexts, cssTexts, codeCommentTexts, markupTexts, commitTexts, helpTexts, issueTexts, densityTexts, reviewTexts, reviewKindTexts, suppressTexts,
	agentReplyTexts, toolTexts, listTexts, voiceTexts, uniformTexts, compactTexts, skillTexts, gradeTexts, triadTexts, nextTexts,
	roundaboutTexts, sentenceCapTexts, parenthesesTexts, focusTexts)

func mergeTexts(tables ...map[Rule]ruleText) map[Rule]ruleText {
	out := map[Rule]ruleText{}
	for _, t := range tables {
		maps.Copy(out, t)
	}

	return out
}

var coreTexts = map[Rule]ruleText{
	RuleLeadContext: {
		code:      "PRF1001",
		dimension: DimensionStructure,
		catches:   "a change description whose first paragraph does not state the intent: what it set out to do and why",
		why: "A reviewer reads the intent first, then what was built, then where the work left the plan (a Cut, " +
			"Changed from plan, Not done or Not verified bullet or heading). A code block, heading, list, reply " +
			"opener or a lead under 12 words is denied. A lead that opens on a defect passes when a purpose " +
			"follows within two sentences: 60 of the 190 leads of the last 200 merged pull requests opened on one.",
	},
	RuleReplyVoice: {
		code:      "PRF1002",
		dimension: DimensionStructure,
		catches:   "text that answers a prompt the reader never saw: a reply opener, a bold-label item, a stock label",
		why: "\"Great question\", \"as discussed\", a `**Cache:**` bullet or a `Summary` heading is the shape " +
			"of an answer to a prompt the reader was not shown, so the reader has to reconstruct it. A " +
			"review reply is one person answering another in a thread they share, so its openers and " +
			"references to the thread are left alone.",
	},
	RuleSecondPerson: {
		code:      "PRF1003",
		dimension: DimensionConventions,
		catches:   "we, us, our or ours in a guide, which speaks to the reader as you",
		why: "A guide is followed step by step by the person reading it; \"we\" blurs who acts. A \"we\" " +
			"the tense or change-actor rule already reports is left to it, so one word gives one finding. Measured " +
			"2026-10-11 over the adjudicated labeling round 2: 18.9% precision (7 of 37) before, 25.0% (7 of " +
			"28) after. A heading, a link's text, and a sentence that names the reader beside the project " +
			"(\"you keep the wiring, and we do not force it\") or speaks as \"I\" are left alone. The rest " +
			"came from READMEs, essays and design pages judged as guides, where \"we\" names the authors; " +
			"no guide in this repository fired, and 13 such cases were retired from its labeled set. A guide " +
			"may say \"Let's\", taking the reader along as a tutorial does, and \"we\" may state what the " +
			"project offers or advises (\"we support\", \"we do not recommend\"); a \"we\" doing a step " +
			"(\"Now we run the build\") is still reported. It stays off until a fresh labeling round " +
			"measures it.",
	},
	RuleStepVerb: {
		code:      "PRF1004",
		dimension: DimensionStructure,
		catches:   "a numbered step of a guide that does not open with its imperative verb",
		why: "A reader following a procedure scans for the action. A numbered list counts as a procedure " +
			"only when one of its items opens with an imperative, so a recap, a precedence order or a list " +
			"of reasons is left alone.",
	},
	RuleFirstPerson: {
		code:      "PRF1005",
		dimension: DimensionConventions,
		catches:   "I, me or my on a reference page or in a guide, outside an author's note",
		why: "A page states what the product does, so a reader takes every sentence as its contract. " +
			"\"I use a worktree\" in that voice reads as advice the product gives, or as a promise it " +
			"keeps. An author's note, a blockquote opened with [!AUTHOR], marks the one place a page " +
			"speaks as its author, and the rule leaves it alone. Quoted words and code are mentions, so " +
			"a reader's question (\"how do I build this?\") passes, as do \"I/O\" and a link's text.",
	},
	RuleThirdPerson: {
		code:      "PRF1007",
		dimension: DimensionStance,
		catches:   "a signed text that names its own author, or states a decision through a designator such as \"the person ruled\"",
		why: "House style: a pull request, commit, issue, changelog entry or review is published under its " +
			"author's name, so a reader takes the author's name or a role phrase for someone else. \"The person " +
			"ruled it out on 12-23\" also puts an appeal to authority where the reason belongs: state the reason " +
			"itself, or link the decision record that holds it. The caller passes the author's names, which count " +
			"anywhere, and the designators its workspace uses for the author, which count only as the subject of a " +
			"verb of deciding, a passive agent, a genitive such as \"the person's ruling\", or after \"per\". A " +
			"decision verb such as \"picked\" counts only where the designator heads its clause, and a verb of " +
			"saying such as \"asked\" only in a sentence that dates it, so \"the model the user picked\" and " +
			"\"the user asked for JSON and got text\" pass. A name that is also a common word, such as Will, " +
			"counts only in title case. Code, quotes, URLs, @mentions and signed trailers are mentions. With no " +
			"names and no designators, the rule judges nothing.",
	},
	RuleBlame: {
		code:      "PRF2001",
		dimension: DimensionStance,
		catches:   "a person or past work as the subject of a fault, and contempt for code or a decision",
		why: "Text loses its tone on the way to a reader, who fills the gap with intent the writer never " +
			"had. \"Whoever wrote this forgot to\" reads as an accusation; \"the rename left the old key\" " +
			"states the same fact. The first person is left alone, since owning a fault reads as candor. " +
			"Measured 2026-10-10 before a fix: 85.7% precision on its cases (6 of 7), firing on 0.1% of " +
			"human AIDev review comments (a firing rate from the AIDev measurement, no count kept) and " +
			"on 1 magus commit body; of 70 firings read, 30 were wrong. " +
			"So \"should have\" counts only before a past participle (\"you should have a tests file\" is " +
			"possession, \"they should have been kept\" a thing), \"they\" only when it forgot or neglected " +
			"to, and a contempt word is exempt inside a name (\"crazy-max\", \"dumb-init\"), capitalized " +
			"mid-sentence (\"Keep It Simple, Stupid\"), and as \"go too crazy\". Measured 2026-10-11 over " +
			"the adjudicated labeling round: 52.0% precision (26 of 50) before, 92.9% (26 of 28) after. " +
			"\"lazy\" is no longer read (all 7 labeled firings named evaluation on demand), and quoted " +
			"words, a denied word (\"not crazy\", \"rather than sloppy\"), a fault the writer owns (\"on my " +
			"part\") and a supposed one (\"if they forgot to\") are left alone. Labeling round 3 measured 34 " +
			"of 37, a lower bound of 0.79, which each graded finding weighs.",
	},
	RuleVerdict: {
		code:      "PRF2002",
		dimension: DimensionStance,
		catches:   "a judgment word standing in for the behavior it judges (\"was broken\", \"a mess\")",
		why: "A verdict tells the reader what to think in place of what happened. It advises because " +
			"\"broken\" and \"wrong\" also name a broken test or the wrong checkout; it moves to deny only " +
			"after every firing on real text was right. Measured 2026-10-11 over the adjudicated labeling " +
			"round: 20.9% precision (9 of 43) before, 100% (9 of 9) after. Most firings named the " +
			"behavior beside the word, so a verdict with a reason or cause in its sentence, or a later " +
			"sentence in its paragraph, is left alone, as are quoted words, a broken test or link, a " +
			"denied or supposed state (\"nothing was broken\", \"may be broken\"), and the verb senses " +
			"(\"broken into lines\", \"mess with\"). Labeling round 3 measured 16 of 40, a lower bound of " +
			"0.26, which each graded finding weighs.",
	},
	RuleAbsolute: {
		code:      "PRF2003",
		dimension: DimensionEvidence,
		catches:   "never, nobody or nothing as a claim about the past (\"has never fired\", \"nobody checked\")",
		why: "An absolute over every run since a change reads as a verdict on whoever made it; saying when " +
			"and how often states the same fact. It advises because this repository's docs use \"never\" " +
			"788 times and every sampled use states a contract (\"never returns nil\"). Measured " +
			"2026-10-11 over the adjudicated labeling round 2: 18.2% precision (8 of 44) before, 66.7% " +
			"(8 of 12) after. Nearly every firing told what code or data did or lacks, so a verb said of " +
			"code (\"never used\", \"never existed\"), a supposed or contrasted case (\"if it never fired\", " +
			"\"created but never used\"), a \"when\" condition after it, a parenthetical note, the writer " +
			"in the first person, quoted words and a \"nothing\" with no object (\"the flag nothing " +
			"cleared\") are left alone. Labeling round 4 measured 6 of 40, a lower bound of 0.07, which " +
			"each graded finding weighs.",
	},
	RuleIntent: {
		code:      "PRF2004",
		dimension: DimensionStance,
		catches:   "a motive given to a tool or a person (\"guessed\", \"pretends\")",
		why: "A tool has a mechanism, and a person given a motive in writing reads it as an accusation. " +
			"It advises: \"lies\" also says where a file lies. Measured 2026-10-11 over the adjudicated " +
			"labeling round: 30.2% precision (13 of 43) before, 81.2% (13 of 16) after. \"don't care\" is " +
			"no longer read (every labeled one stated a preference), and quoted words, the writer in the " +
			"first person, a name (\"--pretend\", \"new-lies.md\"), \"guessed\" before a noun, \"lies\" " +
			"closing a \"where\" clause and an imperative \"Pretend\" are left alone. It stays off until " +
			"30 labeled firings show it.",
	},
	RuleCredit: {
		code:      "PRF2005",
		dimension: DimensionStance,
		catches:   "a change description that removes or replaces something and says nothing of what it was for",
		why: "One clause on what the earlier design did well keeps the change from reading as a verdict on " +
			"its author. Over the last 200 merged pull requests, 16 removed something by a clause of the " +
			"title or a sentence's opening, and none said what it had been for. It advises until it has " +
			"fired on real text and every firing was right.",
	},
	RuleCondescension: {
		code:      "PRF2006",
		dimension: DimensionStance,
		catches:   "a word that tells the reader how hard a step should feel or what they should already know",
		why: "\"Simply run\" and \"of course\" tell a reader who is stuck that they should not be. Measured " +
			"over the guides before the rule, none of 16 lowercase \"just\" minimized a step, so \"just\" " +
			"counts only before a verb the reader carries out, and an \"easy\" that warns (\"easy to get " +
			"wrong\") is left alone. Measured 2026-10-11 over the adjudicated labeling round: 44.7% " +
			"precision (21 of 47) before, 91.3% (21 of 23) after. \"Clearly\" before a verb says how " +
			"(\"Clearly marks the flag\"), so it counts only before a comma, \"not\" or a subject; quoted " +
			"words, an \"obviously\" about the writer's own doing and \"Of course,\" assenting in a reply " +
			"are left alone. It stays off until 30 labeled firings show it.",
	},
	RuleClaim: {
		code:      "PRF3001",
		dimension: DimensionEvidence,
		catches:   "an uncited result, a guarantee drawn from a sample or a direction at odds with its figures",
		why: "Evidence belongs in the same sentence or list item. A bounded trial can support a narrower " +
			"claim than the conclusion it introduces. A change described as rising or falling must agree " +
			"with the stated values in the same unit. The check reads the wording only. " +
			"Evidence is a code span naming " +
			"a test or command, a link, an issue or commit, or an output ref. It advises: over the last 200 " +
			"merged pull requests it fired in 21, and about half of those state a setting (\"a 300s " +
			"bound\") rather than measure. A sentence that states a limit (\"Not measured on Linux\") is " +
			"exempt. Measured 2026-10-11 over the adjudicated labeling round 2: 51.1% precision (23 of 45) " +
			"before, 74.2% (23 of 31) after. A figure after a determiner or a limit's noun (\"a fixed " +
			"60ms\", \"a limit of 40%\"), a supposed, quoted or confidence figure (\"99% sure\"), a ratio " +
			"beside the line counts it comes from, a comparison stating a purpose or an aside (\"to keep " +
			"it smaller\") and \"fixes\" before a preposition are left alone. Labeling round 4 measured 22 " +
			"of 40, a lower bound of 0.40, which each graded finding weighs.",
	},
	RuleHedge: {
		code:      "PRF3002",
		dimension: DimensionEvidence,
		catches:   "a softener qualifying a claim (\"might fix\", \"could potentially\")",
		why: "A hedge lets a claim stand with no evidence. A writer who is unsure scopes the claim instead: " +
			"a sentence under a \"Not verified\" heading, or one opening with \"Not measured\" or " +
			"\"Untested\", states a limit and is exempt. Measured 2026-10-11 over the adjudicated labeling " +
			"round: 63.8% precision (30 of 47) before, 93.8% (30 of 32, lower bound 0.80) after, so it " +
			"ships advise. \"tries to\" counts only with the change as its subject (code that tries names " +
			"a mechanism), and words quoted or reported (\"the plan argues\") are left alone.",
	},
	RuleFiller: {
		code:      "PRF4001",
		dimension: DimensionEconomy,
		catches:   "throat-clearing (\"Note that\") and filler adverbs (\"simply\", \"basically\")",
		why: "The words carry nothing the sentence needs. Written text takes a wider list (\"actually\", " +
			"\"robust\") than doc comments, which keep the narrow one until a sweep clears the wider; " +
			"the senses that carry meaning (\"just\" as merely, \"very\" as the same one) are exempt. " +
			"Measured 2026-10-10 before a fix: 70.6% precision on its cases (12 of 17), firing on 21.8% " +
			"of AIDev pull requests, 4.7% of human review comments (6.7% of their replies), 3.8% of " +
			"AIDev commits and 5.5% of magus commit bodies (firing rates from the AIDev measurement, " +
			"not precision); 18 of 45 firings read in human replies were " +
			"wrong. Lowercase \"actually\" stated a contrast (\"what the cache actually did\", \"wait for it " +
			"to actually exit\") in 10 of 11 human replies and about 22 of 25 agent pull request bodies, " +
			"so only the opener \"Actually,\" counts. Also exempt: a word hyphenated into a compound " +
			"(\"all-powerful\"), \"very\" grading a size or position (\"a very long path\"), \"just\" after " +
			"a negation other than a copula (\"don't just\"), before a literal or as recency (\"Just " +
			"pushed\"), and \"This function\" outside a doc comment, where it points at code. Measured " +
			"2026-10-11 over the adjudicated labeling round: 86.2% precision (50 of 58) before, 100% (49 " +
			"of 49) after on the same cases, which the exceptions were tuned on. Also exempt now: " +
			"lowercase \"really\" meaning in fact (\"should really bind\"), \"Just\" before a determiner " +
			"or \"not\", a selling word in a comparison (\"a more comprehensive check\"; this loses " +
			"\"a more powerful parser\"), and a word mentioned after \"the filler\". On fresh text it " +
			"held 32 of 40 (lower bound 0.65, validation round 3), which each graded finding weighs.",
	},
	RuleWordy: {
		code:      "PRF4002",
		dimension: DimensionEconomy,
		catches:   "a phrase with a shorter equivalent (\"in order to\")",
		why: "Each phrase has a shorter spelling that says the same. Over the 261 hand-written docs pages " +
			"it found four sites, which were fixed.",
	},
	RuleSignpost: {
		code:      "PRF4003",
		dimension: DimensionStructure,
		catches:   "an announcement standing where the point should be (\"Here's the thing\", \"Let's dive in\")",
		why: "A signpost delays the point it promises. It had zero hits in 261 docs pages, 665 changelog " +
			"fragments and 200 merged pull requests. Measured 2026-10-10 before a fix: 85.7% precision on " +
			"its cases (6 of 7), firing on 0.2% of AIDev pull requests and 0.1% of review comments (firing rates from the " +
			"AIDev measurement, not precision); of 30 " +
			"review-comment firings read, 23 were wrong: 6 \"What if\" real questions and 17 \"Here's " +
			"how/what/why ...:\" lines captioning the code or list below. So \"What if\" counts only as " +
			"\"What if I told you\", and \"Here's\" only before the thing, why it matters, or what it means. " +
			"After: 17 of 17 lines of its calibrate cases agree (9 hits, 8 passes); firing rates measured at merge.",
	},
	RuleChatbot: {
		code:      "PRF4004",
		dimension: DimensionStance,
		catches:   "text a chat assistant addressed to its user: an offer, flattery, a knowledge disclaimer",
		why: "\"I hope this helps\" and \"great question\" answer a chat the reader never saw. Zero hits " +
			"over the docs pages, changelog fragments and merged pull requests; the letter patterns " +
			"(\"Dear\", \"I am writing to\") judge only a change description, which is never a letter. " +
			"Measured 2026-10-10 before a fix: 88.9% precision on its cases (8 of 9), firing on 0.3% of " +
			"human review comments (1.2% of their replies), 4.2% of bot replies and 0.1% of AIDev pull " +
			"requests (firing rates from the AIDev measurement, not precision); 29 of 30 human review-comment firings read were a person answering in the thread " +
			"(\"You're right, ...\", \"feel free to\", \"great catch\"). A review reply's reader saw the " +
			"chat, so there an agreement, an invitation, an offer and an answer's opener are left alone; " +
			"\"I hope this helps\" and the disclaimers still count. Measured 2026-10-11 over the " +
			"adjudicated labeling round: 30.8% precision (16 of 52) before, 100% (14 of 14) after. In a " +
			"reply, \"you're absolutely right\", \"great question\" and \"I'm sorry I\" were wrong in all 21 " +
			"labeled firings, so they count only on a page or in a description, and words quoted from an " +
			"issue or a comment are left alone. It stays off until 30 labeled firings show it.",
	},
	RuleLeak: {
		code:      "PRF4005",
		dimension: DimensionEvidence,
		catches:   "residue of a tool or a template: a citation marker or an unfilled placeholder",
		why: "`oaicite`, `[cite: 1]` and `[insert ...]` are unambiguous: no reader is served by them. " +
			"They show up where text was pasted from a chat, so the rule judges doc comments too. " +
			"Measured 2026-10-10: 100% precision on its cases (6 of 6), but agent replies' link text " +
			"naming a file and line (`[describe.go:668]`) read as a `[describe ...]` placeholder, and of " +
			"71 AIDev pull request candidates many lenticular-bracket hits were CJK punctuation around a " +
			"label. A placeholder word now ends at a space, a colon or the bracket, and a lenticular pair " +
			"counts only around a dagger. Firing rates after are measured at merge.",
	},
	RuleBuzzword: {
		code:      "PRF4006",
		dimension: DimensionEconomy,
		catches:   "a word chosen to sound significant rather than to say what is so (\"delve\", \"tapestry\")",
		why: "The list holds words with no plain sense in technical text. Zero hits over the docs pages, " +
			"changelog fragments and merged pull requests. Measured 2026-10-10 before a fix: 85.7% " +
			"precision on its cases (6 of 7), firing on 0.1% of AIDev pull requests (a firing rate from the AIDev measurement, not " +
			"precision) and 1 magus commit body; of 40 pull request firings read, 18 were wrong: \"on the same page\" as a page (7), " +
			"\"deep dive\" naming a document (5), \"vibrant\" as a color (4), \"underscores\" as the " +
			"character. Those now count only in their buzzword sense: after a person, before into or " +
			"ending the phrase, before an abstract noun, and as a verb. After: 21 of 21 lines of its calibrate cases agree (11 hits, 10 passes); " +
			"firing rates measured at merge.",
	},
	RuleBuzzwordWeak: {
		code:      "PRF4007",
		dimension: DimensionEconomy,
		catches:   "a buzzword that also has an ordinary sense (\"crucial\", \"landscape\")",
		why: "These words are tells in a cluster and plain words alone, so the rule advises: one tell " +
			"proves nothing.",
	},
	RuleVague: {
		code:      "PRF4008",
		dimension: DimensionEvidence,
		catches:   "weight or consensus asserted with nothing named (\"experts argue\", \"the stakes are high\")",
		why: "The reader cannot check a source that is not named. Zero hits over the docs pages, " +
			"changelog fragments and merged pull requests.",
	},
	RuleCloser: {
		code:      "PRF4009",
		dimension: DimensionStructure,
		catches:   "a sentence that opens by announcing it restates the text above (\"In conclusion,\")",
		why: "A summary of a page the reader just read costs a paragraph and adds nothing. Zero hits over " +
			"the docs pages, changelog fragments and merged pull requests.",
	},
	RuleContrast: {
		code:      "PRF4010",
		dimension: DimensionEconomy,
		catches:   "a claim made by denying its opposite first (\"not just X, it is Y\")",
		why: "Negative parallelism argues with a position nobody took. It denies in a change description, " +
			"where 200 merged pull requests used it 0 times, and advises elsewhere, where the docs use it " +
			"deliberately 15 times. Measured 2026-10-11 over the adjudicated labeling round: 61.2% " +
			"precision (30 of 49) before, 100% (30 of 30, lower bound 0.89) after, so it ships advise " +
			"everywhere. Left alone now: quoted words, a conditional (\"if it is not provided, it is " +
			"derived\"), a correction in parentheses, \"not only\" before anything but an article, a " +
			"contrast answering a position the paragraph reports (\"You proposed ...\"), and \"no X, no " +
			"Y, just\" listing what happened.",
	},
	RuleIngTail: {
		code:      "PRF4011",
		dimension: DimensionEconomy,
		catches:   "a participle clause added to claim significance (\", highlighting the importance of\")",
		why: "The tail asserts significance with no subject to own it. It advises: a participle clause is " +
			"also ordinary grammar. Measured 2026-10-11 over the adjudicated labeling round 2: 41.9% " +
			"precision (18 of 43) before, 85.7% (18 of 21) after. \"reflecting\" is no longer read (it named " +
			"what a change mirrors), and a tail with no object (a noun in a list), a presenting verb before " +
			"the bare content it names (\"showcasing custom validators\"), an item in a list of actions and " +
			"quoted words are left alone. It stays off until a fresh labeling round measures it.",
	},
	RuleStaccato: {
		code:      "PRF4012",
		dimension: DimensionStructure,
		catches:   "three or more consecutive sentences of six words or fewer in one paragraph",
		why: "A run of fragments reads as a drumbeat. At a cap of 4 words the rule found nothing and " +
			"missed a real run; at 6 it found that run and docs/scope.md alone. It denies in a change " +
			"description and advises on a page; a guide's steps and agent instructions are short by rule, " +
			"so it does not judge them. Measured 2026-10-11 over the adjudicated labeling round: 28.2% " +
			"precision (11 of 39) before, 73.3% (11 of 15) after. Left alone now: quoted words, a title, " +
			"a paragraph laid out as an HTML list, initials and abbreviations, and a run broken by a link, " +
			"a label ending in a colon, or a line with no word (a path, an emoji, a log line). It stays " +
			"off: terse template answers (\"Low. Only adding a registration.\") still fire.",
	},
	RuleHeadingCase: {
		code:      "PRF4013",
		dimension: DimensionStructure,
		catches:   "a heading whose every word after the first is capitalized",
		why: "Title Case headings are a generated-writing tell. It advises: a heading of proper nouns " +
			"keeps lower-case words and passes, and the full sentence-case policy with its exceptions " +
			"stays a repository's own.",
	},
	RuleTerms: {
		code:      "PRF5001",
		dimension: DimensionConventions,
		catches:   "a spelling the glossary replaces (\"sub-agent\")",
		why: "House style: the glossary is one repository's, so the rule is off unless a decisions table " +
			"turns it on.",
	},
	RuleDash: {
		code:      "PRF5002",
		dimension: DimensionConventions,
		catches:   "an em dash, an en dash or a spaced double hyphen in prose",
		why: "House style: plain-ASCII typography is one repository's policy, ported from its Buzz lint " +
			"so proofread alone reproduces it. Off unless a decisions table turns it on.",
	},
	RuleASCII: {
		code:      "PRF5003",
		dimension: DimensionConventions,
		catches:   "a curly quote, an ellipsis character or an emoji in prose",
		why: "House style: curly quotes prove nothing about who wrote a text; the rule encodes one " +
			"repository's ASCII-only policy. Arrows and box drawing stay legal, having no plain spelling.",
	},
	RuleLocalPath: {
		code:      "PRF5008",
		dimension: DimensionConventions,
		catches:   "a path only the author's machine holds: a home directory, `$HOME`, a temp directory or a drive letter",
		why: "House style: text a repository publishes names a file by its path from the repository root, " +
			"which resolves in every clone. A path like `~/Repos/<repo>/...` or `/Users/<name>/...` leaks the " +
			"author's machine and resolves nowhere else. URLs, link targets and `/dev/null` are left alone, " +
			"and a reply to the person at that machine is not judged.",
	},
	RuleLocalBranch: {
		code:      "PRF5009",
		dimension: DimensionConventions,
		catches:   "a branch that exists only on the author's machine, from the names the caller passes",
		why: "House style: a branch that was never pushed resolves on no reader's machine, the way a home " +
			"directory path does not. Proofread cannot tell a local branch from text, so the caller lists the " +
			"local-only names; with none, the rule judges nothing. A one-word name counts only in backticks.",
	},
	RuleTense: {
		code:      "PRF5004",
		dimension: DimensionConventions,
		catches:   "a claim in the future tense",
		why: "House style: a page and a description state what the code does now, in the present tense; " +
			"\"will\" dates a sentence the moment the change merges. A section a caller names, such as a " +
			"list of follow-up work, may speak of later work. A team elsewhere writes plans in the future " +
			"tense, so the rule is off unless a decisions table turns it on.",
	},
	RuleChangeActor: {
		code:      "PRF5016",
		dimension: DimensionConventions,
		catches:   "a first-person account of a change on a page: \"I fixed\", \"we added\", \"our patch\"",
		why: "House style: a page names the code as the actor, since its reader takes every sentence as " +
			"what the product does. A signed text (a pull request, a commit, an issue, a review, a changelog " +
			"entry) speaks as its author, so the rule never runs on one: there \"I fixed the retry\" is the " +
			"author talking. A page may still speak as the project (\"we believe\"). The rule is off unless " +
			"a decisions table turns it on.",
	},
	RuleBareDate: {
		code:      "PRF5017",
		dimension: DimensionEvidence,
		catches:   "a date or a word for when in a working session something happened, in a signed text, with no link, record, issue or run in its sentence",
		why: "House style: \"On 12-23 the cap cut the queue\" points at a conversation the reader cannot " +
			"open, and the date ages the moment it is written, as provenance says of a code comment. The " +
			"sentence passes with a link, an issue or pull request number, a commit, a run's output ref or a " +
			"decision record beside the date. A month-day counts only after a word that dates something " +
			"(on, since, as of, until, ruled, decided), so \"4-7 changes\" passes; an ISO date counts " +
			"anywhere. Release notes and changelogs carry dates by design and do not run it. The rule is " +
			"off unless a decisions table turns it on.",
	},
	RuleAttribution: {
		code:      "PRF5005",
		dimension: DimensionConventions,
		catches:   "credit to a tool or an agent, or an account of how the work was produced",
		why: "House style: whether a description names the tools behind it is a team's call. This " +
			"repository's product is about agents, so its word lists exempt that subject matter on pages; " +
			"another repository would draw the line elsewhere.",
	},
	RuleCommentBlock: {
		code:      "PRF6001",
		dimension: DimensionEconomy,
		catches:   "a doc comment over 250 words",
		why: "House style: measured 2026-10-06 over 46664 comment blocks, a block's p50 is 25 words, p90 " +
			"72 and p99 168; the cap sits past p99 and catches a design document living in a comment.",
	},
	RuleCommentSentence: {
		code:      "PRF6002",
		dimension: DimensionEconomy,
		catches:   "a doc comment sentence over 60 words",
		why:       "House style: over the same 46664 blocks a sentence's p50 is 17 words, p90 34 and p99 50.",
	},
	RuleAside: {
		code:      "PRF6004",
		dimension: DimensionConventions,
		catches:   "a spaced hyphen spelling an em dash in a doc comment",
		why: "House style: an aside set off by \" - \" reads as a dash the ASCII policy forbids. A hyphen " +
			"between digits is arithmetic or a range and passes; one between identifiers stays reported, " +
			"which held one false positive against 4513 findings.",
	},
	RuleHistory: {
		code:      "PRF6005",
		dimension: DimensionConventions,
		catches:   "a doc comment phrase narrating the change rather than the code (\"used to\")",
		why: "House style: a comment describes the code as it stands and leaves its history to version " +
			"control. A doc with a TODO, FIXME, compat or Deprecated marker is exempt.",
	},
	RuleDocStub: {
		code:      "PRF6006",
		dimension: DimensionEconomy,
		catches:   "a one-line doc comment that only repeats the symbol's name",
		why: "House style: a stub satisfies a linter and tells the caller nothing. A doc with a marker is " +
			"exempt.",
	},
	RuleTerseSentence: {
		code:      "PRF7001",
		dimension: DimensionEconomy,
		catches:   "a sentence of agent instructions over 25 words",
		why: "House style: every word an agent loads costs context in every session. Measured 2026-10-07 " +
			"over the short form of 18 skills, 1264 sentences ran p50 14 words, p90 30; the cap sits below " +
			"p90.",
	},
	RuleTerseParagraph: {
		code:      "PRF7002",
		dimension: DimensionEconomy,
		catches:   "a paragraph or list item of agent instructions over 60 words",
		why: "House style: over the same skills 642 paragraphs and items ran p50 27 words, p90 64; caps " +
			"near p95 trimmed only 5.5% of the bytes, so the cap sits below p90.",
	},
	RuleBareRule: {
		code:      "PRF7003",
		dimension: DimensionConventions,
		catches:   "\"rule\" in agent instructions with no mechanism named",
		why: "House style: in this repository's skills a rule is only what magus enforces, and the rest " +
			"is an instruction.",
	},
	RuleAmbiguousCI: {
		code:      "PRF7005",
		dimension: DimensionConventions,
		catches:   "CI in skill prose without a named target or host",
		why: "The Magus ci target and host checks can require different actions. Name the intended one " +
			"in the same sentence so the reader can follow the instruction without guessing.",
	},
	RuleTemplate: {
		code:      "PRF7004",
		dimension: DimensionStructure,
		catches:   "a skill template that does not render, so neither of its forms can be judged",
		why: "House style: the template form is internal/agent's. A body that does not render is " +
			"judged by this rule alone, and passes where it is off.",
	},
	RuleReplyOpener: {
		code:      "PRF8001",
		dimension: DimensionStance,
		catches:   "a sentence of a review reply that opens by contradicting (\"No,\", \"As I said\")",
		why: "A contradiction first reads as winning an argument whatever follows it. Measured 2026-10-11 " +
			"over the adjudicated labeling round: 44.2% precision (19 of 43) before, 95.0% (19 of 20) " +
			"after. \"Wrong\" counts only as an exclamation, not before a noun (\"Wrong indentation\"), " +
			"and a \"No,\" answering the question the reply quotes, or conceding (\"good catch\"), is left " +
			"alone. Labeling round 3 measured 21 of 40, a lower bound of 0.37, which each graded finding weighs.",
	},
	RuleJudgmentAsFact: {
		code:      "PRF8002",
		dimension: DimensionStance,
		catches:   "a recommendation in a review reply stated as a fact, with no reason given",
		why: "\"This should be a map\" leaves the author to guess why; the reason, or a label saying it " +
			"is the writer's call, invites an answer. It advises: a modal also states requirements. " +
			"Measured 2026-10-11 over the adjudicated labeling round: 23.8% precision (10 of 42) before, " +
			"55.6% (10 of 18) after. A reply of more than one sentence gives its facts beside the " +
			"recommendation, so only a one-sentence reply is judged; a purpose (\"to match the " +
			"guidelines\"), an authority (\"per the spec\"), \"would need\", and a modal quoted or in " +
			"parentheses are left alone. It stays off: a reason joined by \"and\" still fires.",
	},
	RuleStackedHedge: {
		code:      "PRF8003",
		dimension: DimensionStance,
		catches:   "two softeners in one sentence of a review reply, or an apology before its point",
		why: "Stacked softeners read as unsure of a point the writer has. It advises: one tell proves " +
			"nothing.",
	},
	RuleLongThread: {
		code:      "PRF8004",
		dimension: DimensionStance,
		catches:   "a review reply that is its author's fourth or later in a thread",
		why: "A long exchange in text reads as a stalemate to the people watching it, and a call settles " +
			"it faster. It needs the thread length (--thread-length), and stays silent without it.",
	},
	RuleMessageLength: {
		code:      "PRF9001",
		dimension: DimensionEconomy,
		catches:   "a message longer than its rune cap, 160 unless the caller names one",
		why: "A message is read in a terminal at the moment something went wrong: about two lines hold " +
			"a verdict, one command and a ref, and the rationale belongs behind the ref.",
	},
	RuleMessageRationale: {
		code:      "PRF9002",
		dimension: DimensionStructure,
		catches:   "a message that joins more than one reason (so, because, a semicolon, \", which\")",
		why: "One reason names the cause; a second is an argument the reader did not ask for at the " +
			"moment of the failure. The ref holds the rest.",
	},
	RuleMessageCommands: {
		code:      "PRF9003",
		dimension: DimensionStructure,
		catches:   "a message naming more than one backticked command",
		why: "A reader runs the first command a message names. A second competes with it, so a message " +
			"names the one to run first.",
	},
	RuleMessageTag: {
		code:      "PRF9004",
		dimension: DimensionConventions,
		catches:   "a message opening with a component tag (\"server: \") or carrying a marker such as \"[AGENT]\"",
		why: "A tag names who spoke, which the reader already knows, and pushes the verdict off the " +
			"start of the line.",
	},
}
