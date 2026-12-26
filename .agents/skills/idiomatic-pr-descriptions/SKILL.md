---
name: idiomatic-pr-descriptions
description: "Write pull request descriptions and review comments that lead with intent and sound like their author. Use before gh pr create, gh pr edit, gh pr comment, gh pr review or glab mr create. Use when drafting a PR body or review comment for someone to paste. Proofread runs the mechanical checks; this covers judgment."
metadata:
  source: workspace
---

# Pull request descriptions and review comments

What this produces is a draft. If you're the author, tweak it and put it in your own
words before you post it. A reader should hear you, not a template.

## Run proofread first

```bash
printf '%s\n%s\n' "$TITLE" "$BODY" | proofread change-description
printf '%s\n' "$REPLY" | proofread review-reply
```

Fix every `deny`. Read each `advise` and decide. Proofread catches the patterns it can
count, so the rest of this page is what it can't.

## Description shape

Open with intent, no heading: a sentence or two on what you set out to do and why.
Write it as yourself. "I kept hitting cold builds after a rename" is fine; a signed
text says "I".

A one-change pull request may stop there, or add one short paragraph. Reach for
bullets when there are themes to separate: one per theme, the code as subject
("`Evict` drops the oldest entry first"). A theme gathers the changes that serve one
purpose, so a large pull request summarizes instead of listing every change.

Give the evidence once: the output ref, test or path that backs the change. Don't hang
a test name off every bullet.

Don't date a decision. "On 12-23 I ruled it out" points at a conversation the reader
can't open. Say the reason, or link the run, issue or record that holds it.

The guard caps the words after the lead, and the cap grows with each doubling of the
changes. One change earns 110 words, 2 to 3 earn 160, 4 to 7 earn 210, 8 to 15 earn
260, and more earn 300. It's meant to be a little tight, so choose your words.

Considerations is optional and holds three bullets at most: the trade-off taken, a
constraint, the alternative set aside, a risk. Never a reading order ("Start with X");
name a file only with why it matters.

Use `## Next` for substantive work that follows this change.
Name a consumer to migrate or an API to extend. It may use the future tense.
Omit this section when there is no meaningful follow-up.

Add `## Tested` only when someone checked the change by hand, beyond the test targets.
List the commands they ran in a fenced block, and what they saw. Leave it out otherwise;
it is never a default section.

Next is not a checklist for finishing the current pull request. Do not fill it with
monitoring PR checks, requesting review, waiting for approval or merging. State a material
limitation in the implementation description or Considerations instead.

An opinion is welcome ("I'd rather pin it now"). Your own words carry your voice, so
draft from what you said about the change, and keep it casual.

Keep it short. A reviewer reads the diff anyway, so don't restate it. Say what the diff
can't: why, and what's missing.

After the description, load self-review-comments to draft the inline comments the author
may leave on their own draft.

## Voice

Write the way you'd explain it to a teammate at your desk, in plain words, and be candid
about what's rough. Contractions are fine. Watch for these tells:

- lists of exactly three
- stacked colons in one sentence
- "This PR"
- "not X but Y" framing
- signposts like "Honestly," or "The thing is"
- em dashes
- puffery ("robust", "seamless", "significantly")
- bullets that repeat the diff line by line

A claim covers what you measured. If you ran it, give the number. If you did not verify
a material claim, say what remains unknown beside that claim.

## Review comments

Name what you expected against what the code does, then ask. "The doc says `Close`
is idempotent; a second call here panics. Can it return nil?" If you don't know why
something is the way it is, ask.

When you reply to a requested change, say whether you made it.

| Kind               | Words |
| ------------------ | ----: |
| Description intent |    60 |
| Inline comment     |    60 |
| Reply              |    80 |
| Review summary     |   100 |

## Before you post

Read it as someone outside the team would, say a future employer. Take out private
names, internal jokes, profanity, workplace references, how the session went, and any
credit to the tool that helped write it.
