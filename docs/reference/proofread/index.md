---
title: "Proofread rules"
description: "Every rule proofread applies to written text: what each one catches, the decision it takes by default on each kind of text, and its code."
tags: [proofread, rules, reference]
aliases: [reference/prose]
---

# Proofread rules

What proofread checks in the text a person or an agent writes. Each rule has a
default decision on each kind of text: a **deny** is refused by the caller, an
**advise** is reported once and lets the text through, and an **off** rule, house
style, reports nothing until a repository turns it on. A decisions table changes any
of them.

A finding carries the rule's name and its `PRF` code, and links to the rule's page
here. The first digit of a code is its family. `proofread rules` prints the
same list as JSON.

Each rule also has a dimension, the cost its findings name to the reader:

- **evidence**: a claim says more or less than what was shown
- **stance**: the text reads as a verdict on a person, or as addressed to someone else
- **structure**: the reader has to reconstruct the order or the purpose
- **economy**: words that carry nothing
- **conventions**: a house or genre convention is broken

## Shape

| Rule                                        | Code    | Dimension   | Default     | Catches                                                                                                                                                                                                     |
| ------------------------------------------- | ------- | ----------- | ----------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [lead-context](lead-context.md)             | PRF1001 | structure   | deny        | a change description whose first paragraph does not state the intent: what it set out to do and why                                                                                                         |
| [reply-voice](reply-voice.md)               | PRF1002 | structure   | advise      | text that answers a prompt the reader never saw: a reply opener, a bold-label item, a stock label                                                                                                           |
| [second-person](second-person.md)           | PRF1003 | conventions | off         | we, us, our or ours in a guide, which speaks to the reader as you                                                                                                                                           |
| [step-verb](step-verb.md)                   | PRF1004 | structure   | deny        | a numbered step of a guide that does not open with its imperative verb                                                                                                                                      |
| [first-person](first-person.md)             | PRF1005 | conventions | off (house) | I, me or my on a reference page or in a guide, outside an author's note                                                                                                                                     |
| [next-housekeeping](next-housekeeping.md)   | PRF1006 | structure   | deny        | a follow-up section that asks someone to check CI, obtain reviews or merge the current pull request                                                                                                         |
| [third-person](third-person.md)             | PRF1007 | stance      | off (house) | a signed text that names its own author, or states a decision through a designator such as "the person ruled"                                                                                               |
| [subject-mood](subject-mood.md)             | PRF1010 | conventions | advise      | a commit subject opening in the past tense, the third person or a gerund ("added", "fixes", "making")                                                                                                       |
| [subject-length](subject-length.md)         | PRF1011 | structure   | deny        | a commit subject over 100 bytes                                                                                                                                                                             |
| [subject-period](subject-period.md)         | PRF1012 | conventions | deny        | a commit subject ending in a period                                                                                                                                                                         |
| [body-separator](body-separator.md)         | PRF1013 | structure   | deny        | a commit body that starts on the line after the subject                                                                                                                                                     |
| [subject-case](subject-case.md)             | PRF1014 | conventions | off (house) | a commit subject opening in title case ("Fix the port")                                                                                                                                                     |
| [subject-punct](subject-punct.md)           | PRF1015 | conventions | off (house) | a comma, parenthesis, exclamation mark, question mark or spaced hyphen in a commit subject                                                                                                                  |
| [no-body](no-body.md)                       | PRF1016 | structure   | off (house) | a commit message with a prose body after the subject                                                                                                                                                        |
| [sentence-cap](sentence-cap.md)             | PRF1017 | economy     | advise      | a sentence of a change description over 45 words                                                                                                                                                            |
| [issue-repro](issue-repro.md)               | PRF1020 | evidence    | advise      | a bug report with neither what happened against what was expected, nor steps to reproduce it                                                                                                                |
| [changelog-heading](changelog-heading.md)   | PRF1030 | conventions | off         | a changelog version heading that is not "## [version] - date" or "## [Unreleased]"                                                                                                                          |
| [changelog-group](changelog-group.md)       | PRF1031 | conventions | advise      | a changelog heading that is not Added, Changed, Deprecated, Removed, Fixed or Security                                                                                                                      |
| [changelog-entry](changelog-entry.md)       | PRF1032 | stance      | advise      | a changelog entry that names a Go identifier and says little else                                                                                                                                           |
| [voice-drift](voice-drift.md)               | PRF1040 | stance      | advise      | a draft that reads further from its author's own texts of its kind than 95 percent of them do, or a commit subject longer than 95 percent of the author's                                                   |
| [uniform](uniform.md)                       | PRF1041 | stance      | off (house) | a text more even than its author writes: list items of one length, items on one opening word, or sentences that all open on one part of speech, past the author's own 5th percentile on two or more of them |
| [few-parentheses](few-parentheses.md)       | PRF1042 | stance      | advise      | a draft with fewer parentheses per 100 words than 95 percent of its author's own windows of text                                                                                                            |
| [focus](focus.md)                           | PRF1043 | economy     | off         | a sentence repeated within one paragraph or list item                                                                                                                                                       |
| [digression](digression.md)                 | PRF1044 | structure   | off         | a labeled detour or a general aside between related steps                                                                                                                                                   |
| [procedure](procedure.md)                   | PRF1045 | structure   | off         | an instruction with a vague amount, an unnamed object or an unclear stopping point                                                                                                                          |
| [list-marks](list-marks.md)                 | PRF1060 | conventions | off         | a list item whose initial capital or closing full stop differs from the list's other items                                                                                                                  |
| [list-parallel](list-parallel.md)           | PRF1061 | structure   | off         | a list item that opens with a verb where the others open with a noun phrase, or in another tense                                                                                                            |
| [repeated-opener](repeated-opener.md)       | PRF1062 | structure   | off (house) | a bulleted list of 5 or more items where one opening word starts 70% of them                                                                                                                                |
| [suppression-unused](suppression-unused.md) | PRF1090 | evidence    | deny        | a suppression comment that gives no reason or that matched no finding                                                                                                                                       |
| [grade](grade.md)                           | PRF1100 | structure   | deny        | a text whose grade, out of 100, is under the minimum its kind is held to                                                                                                                                    |

## Tone

| Rule                              | Code    | Dimension | Default | Catches                                                                                     |
| --------------------------------- | ------- | --------- | ------- | ------------------------------------------------------------------------------------------- |
| [blame](blame.md)                 | PRF2001 | stance    | advise  | a person or past work as the subject of a fault, and contempt for code or a decision        |
| [verdict](verdict.md)             | PRF2002 | stance    | advise  | a judgment word standing in for the behavior it judges ("was broken", "a mess")             |
| [absolute](absolute.md)           | PRF2003 | evidence  | advise  | never, nobody or nothing as a claim about the past ("has never fired", "nobody checked")    |
| [intent](intent.md)               | PRF2004 | stance    | off     | a motive given to a tool or a person ("guessed", "pretends")                                |
| [credit](credit.md)               | PRF2005 | stance    | advise  | a change description that removes or replaces something and says nothing of what it was for |
| [condescension](condescension.md) | PRF2006 | stance    | off     | a word that tells the reader how hard a step should feel or what they should already know   |

## Claims and hedges

| Rule              | Code    | Dimension | Default | Catches                                                                                    |
| ----------------- | ------- | --------- | ------- | ------------------------------------------------------------------------------------------ |
| [claim](claim.md) | PRF3001 | evidence  | advise  | an uncited result, a guarantee drawn from a sample or a direction at odds with its figures |
| [hedge](hedge.md) | PRF3002 | evidence  | advise  | a softener qualifying a claim ("might fix", "could potentially")                           |

## Generated-writing tells

| Rule                                  | Code    | Dimension | Default | Catches                                                                                                                                                                                                                                         |
| ------------------------------------- | ------- | --------- | ------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [filler](filler.md)                   | PRF4001 | economy   | advise  | throat-clearing ("Note that") and filler adverbs ("simply", "basically")                                                                                                                                                                        |
| [wordy](wordy.md)                     | PRF4002 | economy   | advise  | a phrase with a shorter equivalent ("in order to")                                                                                                                                                                                              |
| [signpost](signpost.md)               | PRF4003 | structure | advise  | an announcement standing where the point should be ("Here's the thing", "Let's dive in")                                                                                                                                                        |
| [chatbot](chatbot.md)                 | PRF4004 | stance    | off     | text a chat assistant addressed to its user: an offer, flattery, a knowledge disclaimer                                                                                                                                                         |
| [leak](leak.md)                       | PRF4005 | evidence  | advise  | residue of a tool or a template: a citation marker or an unfilled placeholder                                                                                                                                                                   |
| [buzzword](buzzword.md)               | PRF4006 | economy   | deny    | a word chosen to sound significant rather than to say what is so ("delve", "tapestry")                                                                                                                                                          |
| [buzzword-weak](buzzword-weak.md)     | PRF4007 | economy   | advise  | a buzzword that also has an ordinary sense ("crucial", "landscape")                                                                                                                                                                             |
| [vague](vague.md)                     | PRF4008 | evidence  | deny    | weight or consensus asserted with nothing named ("experts argue", "the stakes are high")                                                                                                                                                        |
| [closer](closer.md)                   | PRF4009 | structure | deny    | a sentence that opens by announcing it restates the text above ("In conclusion,")                                                                                                                                                               |
| [contrast](contrast.md)               | PRF4010 | economy   | off     | a claim made by denying its opposite first ("not just X, it is Y")                                                                                                                                                                              |
| [ing-tail](ing-tail.md)               | PRF4011 | economy   | off     | a participle clause added to claim significance (", highlighting the importance of")                                                                                                                                                            |
| [staccato](staccato.md)               | PRF4012 | structure | off     | three or more consecutive sentences of six words or fewer in one paragraph                                                                                                                                                                      |
| [heading-case](heading-case.md)       | PRF4013 | structure | advise  | a heading whose every word after the first is capitalized                                                                                                                                                                                       |
| [participles](participles.md)         | PRF4020 | economy   | advise  | a text that hangs present participial clauses on its sentences at a generated-writing rate                                                                                                                                                      |
| [nominalizations](nominalizations.md) | PRF4021 | economy   | advise  | a text whose verbs are turned into nouns (validation, agreement, stability) at a generated-writing rate                                                                                                                                         |
| [triad](triad.md)                     | PRF4030 | economy   | off     | a series of exactly three ("X, Y, and Z", three verb phrases such as "reviewed the plan, rewrote the parser and shipped the fix", three parallel short sentences, three parallel bullets) twice in a text, or once in the lead's first sentence |
| [stacked-colon](stacked-colon.md)     | PRF4031 | economy   | off     | two or more clause-introducing colons in one paragraph                                                                                                                                                                                          |
| [restates-diff](restates-diff.md)     | PRF4032 | evidence  | off     | a bullet or paragraph that is a verb and the things touched, with no reason: "Updates foo.go"                                                                                                                                                   |
| [roundabout](roundabout.md)           | PRF4033 | economy   | advise  | a purpose infinitive of telling followed by a wh-clause ("to say only what", "to describe when"), and "a separate X to V"                                                                                                                       |

## House style

| Rule                                            | Code    | Dimension   | Default     | Catches                                                                                                                                 |
| ----------------------------------------------- | ------- | ----------- | ----------- | --------------------------------------------------------------------------------------------------------------------------------------- |
| [terms](terms.md)                               | PRF5001 | conventions | off (house) | a spelling the glossary replaces ("sub-agent")                                                                                          |
| [dash](dash.md)                                 | PRF5002 | conventions | off (house) | an em dash, an en dash or a spaced double hyphen in prose                                                                               |
| [ascii](ascii.md)                               | PRF5003 | conventions | off (house) | a curly quote, an ellipsis character or an emoji in prose                                                                               |
| [tense](tense.md)                               | PRF5004 | conventions | off (house) | a claim in the future tense                                                                                                             |
| [attribution](attribution.md)                   | PRF5005 | conventions | off (house) | credit to a tool or an agent, or an account of how the work was produced                                                                |
| [banned-word](banned-word.md)                   | PRF5006 | conventions | off (house) | a word this repository bans, in a stylesheet comment                                                                                    |
| [date-format](date-format.md)                   | PRF5007 | conventions | off         | dates in more than one style in one text: 2026-10-13, Oct 2026, October 2026, 10/13/2026, or Sep beside Sept                            |
| [local-path](local-path.md)                     | PRF5008 | conventions | off (house) | a path only the author's machine holds: a home directory, `$HOME`, a temp directory or a drive letter                                   |
| [local-branch](local-branch.md)                 | PRF5009 | conventions | off (house) | a branch that exists only on the author's machine, from the names the caller passes                                                     |
| [emphasis](emphasis.md)                         | PRF5010 | conventions | off (house) | a bold or italic span in a pull request description or a review                                                                         |
| [bare-symbol](bare-symbol.md)                   | PRF5011 | conventions | off (house) | a code name outside backticks: a call, a dotted name, a lowerCamel or a snake_case word                                                 |
| [provenance](provenance.md)                     | PRF5012 | conventions | deny        | a date, a pull request or issue number, a commit hash or an incident in a code comment                                                  |
| [doc-path](doc-path.md)                         | PRF5013 | conventions | deny        | a code comment citing docs/design, docs/decisions, an ADR number or a Markdown file                                                     |
| [comment-caps](comment-caps.md)                 | PRF5014 | conventions | deny        | an ordinary word in capitals for emphasis in a code comment                                                                             |
| [comment-first-person](comment-first-person.md) | PRF5015 | stance      | deny        | I, me, my, we, us or our in a code comment                                                                                              |
| [change-actor](change-actor.md)                 | PRF5016 | conventions | off (house) | a first-person account of a change on a page: "I fixed", "we added", "our patch"                                                        |
| [bare-date](bare-date.md)                       | PRF5017 | evidence    | off (house) | a date or a word for when in a working session something happened, in a signed text, with no link, record, issue or run in its sentence |

## Doc comments

| Rule                                              | Code    | Dimension   | Default     | Catches                                                                          |
| ------------------------------------------------- | ------- | ----------- | ----------- | -------------------------------------------------------------------------------- |
| [comment-block](comment-block.md)                 | PRF6001 | economy     | off (house) | a doc comment over 250 words                                                     |
| [comment-sentence](comment-sentence.md)           | PRF6002 | economy     | off (house) | a doc comment sentence over 60 words                                             |
| [aside](aside.md)                                 | PRF6004 | conventions | off (house) | a spaced hyphen spelling an em dash in a doc comment                             |
| [history](history.md)                             | PRF6005 | conventions | off (house) | a doc comment phrase narrating the change rather than the code ("used to")       |
| [docstub](docstub.md)                             | PRF6006 | economy     | off (house) | a one-line doc comment that only repeats the symbol's name                       |
| [restates](restates.md)                           | PRF6007 | economy     | off (house) | a one-line stylesheet comment that only names the rule or declaration it sits on |
| [comment-budget](comment-budget.md)               | PRF6008 | economy     | off (house) | a stylesheet comment over the lines its place earns                              |
| [block-budget](block-budget.md)                   | PRF6009 | economy     | off (house) | a rule block whose comments, summed, outrun its size                             |
| [code-comment-budget](code-comment-budget.md)     | PRF6010 | economy     | deny        | a code comment block over the words or prose lines its place earns               |
| [code-comment-sentence](code-comment-sentence.md) | PRF6011 | economy     | deny        | a code comment sentence over 25 words                                            |
| [banner](banner.md)                               | PRF6012 | structure   | deny        | a banner line of dashes, equals signs or slashes in a code comment               |
| [comment-history](comment-history.md)             | PRF6013 | economy     | deny        | a code comment that narrates a change rather than the code                       |

## Agent instructions

| Rule                                                            | Code    | Dimension   | Default     | Catches                                                                                                                                     |
| --------------------------------------------------------------- | ------- | ----------- | ----------- | ------------------------------------------------------------------------------------------------------------------------------------------- |
| [terse-sentence](terse-sentence.md)                             | PRF7001 | economy     | off (house) | a sentence of agent instructions over 25 words                                                                                              |
| [terse-paragraph](terse-paragraph.md)                           | PRF7002 | economy     | off (house) | a paragraph or list item of agent instructions over 60 words                                                                                |
| [bare-rule](bare-rule.md)                                       | PRF7003 | conventions | off (house) | "rule" in agent instructions with no mechanism named                                                                                        |
| [template](template.md)                                         | PRF7004 | structure   | off (house) | a skill template that does not render, so neither of its forms can be judged                                                                |
| [ambiguous-ci-word](ambiguous-ci-word.md)                       | PRF7005 | conventions | off (house) | CI in skill prose without a named target or host                                                                                            |
| [compact-filler](compact-filler.md)                             | PRF7010 | economy     | off         | articles, linking verbs, "you", "please", "note that" and "instead" outside code, counted with the tokens dropping them saves               |
| [compact-markup](compact-markup.md)                             | PRF7011 | economy     | off         | a bold or italic marker, or a Markdown table, in compact agent text                                                                         |
| [compact-costly-abbrev](compact-costly-abbrev.md)               | PRF7012 | economy     | off         | an abbreviation that costs more tokens than the word it replaces: k8s, w/, b/c, e.g., i.e., or dropped vowels                               |
| [compact-symbol-negation](compact-symbol-negation.md)           | PRF7013 | evidence    | off         | "!" or a Unicode symbol standing in for "not" or a logic operator                                                                           |
| [compact-line](compact-line.md)                                 | PRF7014 | structure   | off         | a compact line over 21 words that joins clauses with a semicolon or a comma and a conjunction                                               |
| [compact-duplicate](compact-duplicate.md)                       | PRF7015 | economy     | off         | a compact line that restates an earlier one: half or more of its content words and every negation, condition, scope and order word the same |
| [skill-description-budget](skill-description-budget.md)         | PRF7020 | economy     | off         | a skill description over 200 characters                                                                                                     |
| [instruction-position](instruction-position.md)                 | PRF7021 | structure   | off         | a full skill form of 1500 words or more whose first "must" or "never" sits past the middle of its body                                      |
| [skill-set-description-budget](skill-set-description-budget.md) | PRF7022 | economy     | off         | an installed set of skills whose names and descriptions sum past 2400 characters                                                            |

## Review replies

| Rule                                              | Code    | Dimension | Default | Catches                                                                                                      |
| ------------------------------------------------- | ------- | --------- | ------- | ------------------------------------------------------------------------------------------------------------ |
| [reply-opener](reply-opener.md)                   | PRF8001 | stance    | advise  | a sentence of a review reply that opens by contradicting ("No,", "As I said")                                |
| [judgment-as-fact](judgment-as-fact.md)           | PRF8002 | stance    | advise  | a recommendation in a review reply stated as a fact, with no reason given                                    |
| [stacked-hedge](stacked-hedge.md)                 | PRF8003 | stance    | advise  | two softeners in one sentence of a review reply, or an apology before its point                              |
| [long-thread](long-thread.md)                     | PRF8004 | stance    | advise  | a review reply that is its author's fourth or later in a thread                                              |
| [nonspecific](nonspecific.md)                     | PRF8010 | evidence  | advise  | a top-level review comment that judges or asks for a change and names no code, path, line, example or reason |
| [why-opener](why-opener.md)                       | PRF8011 | stance    | advise  | a review reply sentence that opens "Why did you" or "Why would you"                                          |
| [bare-imperative](bare-imperative.md)             | PRF8012 | stance    | advise  | a short command in a review reply that gives no reason anywhere ("Fix this.")                                |
| [all-caps](all-caps.md)                           | PRF8013 | stance    | advise  | words in capitals for emphasis in a review reply ("DO NOT", "NEVER")                                         |
| [repeated-marks](repeated-marks.md)               | PRF8014 | stance    | advise  | a run of question or exclamation marks in a review reply ("??", "!!", "?!")                                  |
| [bold-label](bold-label.md)                       | PRF8020 | structure | advise  | list items or paragraphs of an agent reply that open with a bold label                                       |
| [closing-offer](closing-offer.md)                 | PRF8021 | stance    | advise  | an agent reply whose last paragraph offers more work or asks leave to go on                                  |
| [request-recap](request-recap.md)                 | PRF8022 | economy   | advise  | an agent reply that opens by restating what the person asked                                                 |
| [option-list](option-list.md)                     | PRF8023 | structure | off     | an agent reply that lays out labeled options or alternatives                                                 |
| [unbacked-done](unbacked-done.md)                 | PRF8024 | evidence  | advise  | a claim of done, fixed, verified or passing with no command, output ref, file or link beside it              |
| [short-reply-heading](short-reply-heading.md)     | PRF8025 | structure | advise  | a heading in an agent reply under 300 words                                                                  |
| [agreement-opener](agreement-opener.md)           | PRF8026 | stance    | advise  | an agent reply that opens with praise or agreement ("Great question", "You're right")                        |
| [no-reason](no-reason.md)                         | PRF8030 | evidence  | off     | an inline review comment that asks for a change and gives no reason                                          |
| [nit-label](nit-label.md)                         | PRF8031 | stance    | off     | an inline review comment labeled nit on a blocking demand, or blocking on an optional one                    |
| [empty-request-changes](empty-request-changes.md) | PRF8032 | evidence  | off     | a review requesting changes whose body names nothing blocking and points at no inline comment                |
| [approve-blocker](approve-blocker.md)             | PRF8033 | stance    | off     | an approving review whose body names a blocker ("must fix", "blocking", "before merge")                      |
| [bare-lgtm](bare-lgtm.md)                         | PRF8034 | evidence  | off     | a review summary that only approves: "LGTM", "ship it", "looks good"                                         |
| [deferral-no-link](deferral-no-link.md)           | PRF8035 | evidence  | off     | a review reply deferring to later, a follow-up or a TODO, with no issue link or number                       |
| [decline-no-reason](decline-no-reason.md)         | PRF8036 | stance    | off     | a short review reply declining the change ("won't fix", "No, ...") with no reason                            |
| [impatience](impatience.md)                       | PRF8037 | stance    | off     | a review reply that reads as impatient: "as I said", "for the last time", "obviously"                        |
| [review-length](review-length.md)                 | PRF8038 | economy   | off     | a review text over its word cap: an inline comment over 60 words, a summary over 100, a reply over 80        |

## Messages a program prints

| Rule                                      | Code    | Dimension   | Default | Catches                                                                                                |
| ----------------------------------------- | ------- | ----------- | ------- | ------------------------------------------------------------------------------------------------------ |
| [message-length](message-length.md)       | PRF9001 | economy     | deny    | a message longer than its rune cap, 160 unless the caller names one                                    |
| [message-rationale](message-rationale.md) | PRF9002 | structure   | deny    | a message that joins more than one reason (so, because, a semicolon, ", which")                        |
| [message-commands](message-commands.md)   | PRF9003 | structure   | deny    | a message naming more than one backticked command                                                      |
| [message-tag](message-tag.md)             | PRF9004 | conventions | deny    | a message opening with a component tag ("server: ") or carrying a marker such as "[AGENT]"             |
| [help-sentence](help-sentence.md)         | PRF9010 | economy     | deny    | a sentence of help text over 40 words                                                                  |
| [help-length](help-length.md)             | PRF9011 | economy     | deny    | help text over 240 runes                                                                               |
| [tool-lead](tool-lead.md)                 | PRF9020 | structure   | advise  | a description whose first sentence opens on the tool itself, holds under 4 words or runs past 40 words |
| [tool-boundary](tool-boundary.md)         | PRF9021 | evidence    | advise  | a description that names no case where the tool is the wrong choice and no tool to use instead         |
| [tool-length](tool-length.md)             | PRF9022 | economy     | advise  | a tool or skill description over 1024 runes                                                            |
| [tool-selling](tool-selling.md)           | PRF9023 | stance      | deny    | a word that sells the tool (powerful, seamless, effortless, state-of-the-art) or a buzzword            |
