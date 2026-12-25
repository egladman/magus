---
title: "bare-date"
description: "A house-style rule, off until a decisions table turns it on: it reports a date or a word for when in a working session something happened, in a signed text, with no link, record, issue or run in its sentence."
tags: [proofread, rules, bare-date, off]
aliases: [reference/prose/bare-date]
---

# bare-date

A house-style rule, off until a decisions table turns it on: it reports a date or a word for when in a working session something happened, in a signed text, with no link, record, issue or run in its sentence.

## What it catches

A date or a word for when in a working session something happened, in a signed text, with no link, record, issue or run in its sentence.

## Dimension

`evidence`: a claim says more or less than what was shown. A finding is counted on
the dimension of its rule, the cost it names to the reader.

## Why

House style: "On 12-23 the cap cut the queue" points at a conversation the reader cannot open, and the date ages the moment it is written, as provenance says of a code comment. The sentence passes with a link, an issue or pull request number, a commit, a run's output ref or a decision record beside the date. A month-day counts only after a word that dates something (on, since, as of, until, ruled, decided), so "4-7 changes" passes; an ISO date counts anywhere. Release notes and changelogs carry dates by design and do not run it. The rule is off unless a decisions table turns it on.

## Default decision

The code is `PRF5017`. The decision depends on the kind of text judged:

| Kind                 | Default |
| -------------------- | ------- |
| `change-description` | off     |
| `review-summary`     | off     |
| `review-inline`      | off     |
| `review-reply`       | off     |
| `commit-message`     | off     |
| `issue`              | off     |

House style ships `off`: the rule encodes one repository's conventions, not
a rule of plain writing. A repository turns it on in its decisions table.

## Changing it

A decisions table sets this rule to `deny`, `advise` or `off`, for everything judged
or for the files a glob matches. Proofread reads the table from the file its
`-decisions` flag names:

```json
{
  "rules": {"bare-date": "deny"},
  "paths": {"blog/**": {"bare-date": "off"}}
}
```

`rules` applies to every file. A glob in `paths` applies to the files it matches, and the
last match wins. A rule set to `off` never reports.

## Seeing it

A finding names the rule, its code and the decision that applies, and links here:

```json
{"rule": "bare-date", "code": "PRF5017", "decision": "deny", "url": "https://eli.gladman.cc/magus/reference/proofread/bare-date/"}
```

`proofread rules` prints this entry with every other rule's.

## See also

- [All proofread rules](index.md) - every rule, grouped by what it checks
- [Writing rules](../../conventions.md#writing-rules) - how the rules apply to this repository's pages and pull requests
- [The findings contract](https://github.com/egladman/magus/blob/main/libs/proofread/README.md#findings) - the fields every finding carries
