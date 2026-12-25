---
title: "ADR 0092: a signed text speaks as its author"
order: 92
description: A pull request, commit, issue, changelog entry or review is published under its author's name, so it speaks as that author. Proofread's third-person rule refuses the author's name, and a designator such as "the person" stating a decision, in those kinds. The caller passes who the author is; the guard and the pr-description check read it from the head commit.
tags: [adr, decision, proofread, writing]
status: accepted
date: 2026-12-25
supersedes: authorVoiceProblems in hack/policy/commits.buzz
---

# ADR 0092: a signed text speaks as its author

## Context

Pull request descriptions published under the author's name kept carrying lines
such as "The person ruled X on 12-23" and "a gamble the person ruled out". An agent
copies the designator its directives use for the author into text the author
signs, and the reader takes "the person" for someone else.

The defect is person deixis: a signed text refers to its own author as a third
party. It is not lexical, since "the person" is the right word in AGENTS.md, a
skill or a decision record, and it is not syntactic, since every such sentence is
grammatical. The appeal to authority ("ruled" where a reason belongs) is the
second half of it.

Before this record, `authorVoiceProblems` in `hack/policy/commits.buzz` refused the
local `user.name` in a commit subject and a pull request title. It never read a
description body, did not know "the person", and read a name that differs between
a laptop and CI. `voice-drift` ([ADR 0037](0037-proofread-judges-a-text-against-its-author.md))
measures first-person rates but abstains under 200 words and cannot refuse a
sentence. No surveyed style checker (Vale, proselint, write-good) takes the
author's identity as input.

## Decision

| item                                                                                                                                                                                                                                                   | State |
| ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ----- |
| D1. A house rule, `third-person` (PRF1007, dimension `stance`), sits beside `first-person` and `second-person`.                                                                                                                                        | done  |
| D2. The caller names the author: `WithAuthorNames` and `WithAuthorDesignators`, or `--author-names` and `--author-designators` files. With neither, the rule judges nothing. No name or phrase ships in the library.                                   | done  |
| D3. A name counts anywhere in the author's own words. A one-word name that is also a common word, such as Will, counts only in title case.                                                                                                             | done  |
| D4. A designator counts only in a frame of deciding: a strong verb (`ruled`) or noun (`ruling`) anywhere, `per`, a decision verb whose subject heads its clause, and any other verb, passive or genitive of deciding only in a sentence that dates it. | done  |
| D5. The kinds an author signs list the rule: change-description, commit-message, issue, review-summary, review-inline, review-reply and changelog. Pages, agent directives and decision records stay unjudged.                                         | done  |
| D6. This repository denies it, with `the person` and `the user` as designators in `hack/policy/proofread.buzz`.                                                                                                                                        | done  |
| D7. The guard and the `pr-description` check pass the head commit's author name, or the pull request head's under GitHub's test merge, never the local `user.name`.                                                                                    | done  |
| D8. `authorVoiceProblems` and `committerNames` go; the rule judges what they judged.                                                                                                                                                                   | done  |
| D9. `tense` reports the future tense alone. Its first-person half is `change-actor` (PRF5016), which only page kinds list, so a signed text may say "I fixed the retry".                                                                               | done  |
| D10. `bare-date` (PRF5017), a house rule on the signed kinds but changelog, reports a date or a session word ("this morning") with no link, issue, commit, run or record in its sentence. This repository denies it.                                   | done  |
| D11. A voice relaxes `tense` on the future-tense rate alone; the first-person floor goes with the rule it guarded.                                                                                                                                     | done  |

The fix line says to state the reason itself, or to link the decision record that
holds it. A signed text narrates in the first person: "I ruled that out because"
passes, and so does "I fixed the retry". Before D9, `tense` refused the second while
this record and the pull request skill invited it; the house table, the skill and
this record now say the same thing. A date is the other half of the appeal: "On
12-23 I ruled it out" cites a conversation the reader cannot open, which D10
refuses unless the sentence links what holds it.

### Principles checked

- [One source, every door](../design/principles/one-source-every-door.md): the guard and CI run one rule over one author, so they cannot disagree.
- [No silent defaults](../design/judgment/no-silent-defaults.md): an author the guard cannot read is an advise finding that says so, not an empty list.
- [A kind is a reader and its rules](0033-a-kind-is-a-reader-and-its-rules.md): the kinds that list the rule decide where it applies; no judge compares a kind's name.

## Alternatives

**A phrase in the `reply-voice` rule.** It advises at a measured weight, runs on
`agent-brief` where "the person" is right, and a pattern change voids its measured
round. Revisit if reply-voice gains per-kind patterns.

**A word list, as Vale's `FirstPerson` checks.** A list fires on "the person who
runs it" and on product prose, and teams turn such checks off per path. Revisit if
the frames prove too narrow on labeled text.

**Keep `authorVoiceProblems` beside the rule.** Two checks of one defect, one
reading `user.name`, would disagree between a laptop and CI.

**Every designator frame denies, with no date test.** "The user asked for JSON and
got text" describes a product's input. Revisit after a labeling round measures the
saying verbs.

## Consequences

- A commit subject naming the author is now refused by proofread's commit-message
  kind, through the guard's pull-request-text rule, rather than by the commit rule.
  The `pr-title` target no longer refuses a name itself; `pr-description` judges the
  title as line 1.
- A workspace whose agents post under their own identity passes no designators.
- A sentence-initial common-word name in title case ("Will this hold?") still
  fires.

## Open questions

- Should code comments get the same rule? `provenance` covers dates and pull
  request numbers there, not people.
- No labeling round has measured the designator frames over real pull request
  bodies; the cases are hand-written.
