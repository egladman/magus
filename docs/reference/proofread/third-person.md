---
title: "third-person"
description: "A house-style rule, off until a decisions table turns it on: it reports a signed text that names its own author, or states a decision through a designator such as \"the person ruled\"."
tags: [proofread, rules, third-person, off]
aliases: [reference/prose/third-person]
---

# third-person

A house-style rule, off until a decisions table turns it on: it reports a signed text that names its own author, or states a decision through a designator such as "the person ruled".

## What it catches

A signed text that names its own author, or states a decision through a designator such as "the person ruled".

## Dimension

`stance`: the text reads as a verdict on a person, or as addressed to someone else. A finding is counted on
the dimension of its rule, the cost it names to the reader.

## Why

House style: a pull request, commit, issue, changelog entry or review is published under its author's name, so a reader takes the author's name or a role phrase for someone else. "The person ruled it out on 12-23" also puts an appeal to authority where the reason belongs: state the reason itself, or link the decision record that holds it. The caller passes the author's names, which count anywhere, and the designators its workspace uses for the author, which count only as the subject of a verb of deciding, a passive agent, a genitive such as "the person's ruling", or after "per". A decision verb such as "picked" counts only where the designator heads its clause, and a verb of saying such as "asked" only in a sentence that dates it, so "the model the user picked" and "the user asked for JSON and got text" pass. A name that is also a common word, such as Will, counts only in title case. Code, quotes, URLs, @mentions and signed trailers are mentions. With no names and no designators, the rule judges nothing.

## Default decision

The code is `PRF1007`. The decision depends on the kind of text judged:

| Kind                 | Default |
| -------------------- | ------- |
| `change-description` | off     |
| `review-summary`     | off     |
| `review-inline`      | off     |
| `review-reply`       | off     |
| `commit-message`     | off     |
| `issue`              | off     |
| `changelog`          | off     |

House style ships `off`: the rule encodes one repository's conventions, not
a rule of plain writing. A repository turns it on in its decisions table.

## Changing it

A decisions table sets this rule to `deny`, `advise` or `off`, for everything judged
or for the files a glob matches. Proofread reads the table from the file its
`-decisions` flag names:

```json
{
  "rules": {"third-person": "deny"},
  "paths": {"blog/**": {"third-person": "off"}}
}
```

`rules` applies to every file. A glob in `paths` applies to the files it matches, and the
last match wins. A rule set to `off` never reports.

## Seeing it

A finding names the rule, its code and the decision that applies, and links here:

```json
{"rule": "third-person", "code": "PRF1007", "decision": "deny", "url": "https://eli.gladman.cc/magus/reference/proofread/third-person/"}
```

`proofread rules` prints this entry with every other rule's.

## See also

- [All proofread rules](index.md) - every rule, grouped by what it checks
- [Writing rules](../../conventions.md#writing-rules) - how the rules apply to this repository's pages and pull requests
- [The findings contract](https://github.com/egladman/magus/blob/main/libs/proofread/README.md#findings) - the fields every finding carries
