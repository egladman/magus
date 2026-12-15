# Changing proofread

## How a rule gets its default

A rule is Go code. Calibration measures how often it flags the right text
on examples the author has never used for tuning. That evidence determines
whether the rule starts as `off`, `advise`, or `deny`.

## Where things live

| Path                                    | Holds                                                                                                   |
| --------------------------------------- | ------------------------------------------------------------------------------------------------------- |
| `proofread.go`                          | the `Rule`, `Kind` and `Decision` types, the check table and the core rules                             |
| one file per family                     | each family's rule constants, checks, texts and judges: `tone.go`, `slop.go`, `review.go`, `density.go` |
| `catalog.go`                            | the PRF code families, the dimensions and the merge of every family's texts                             |
| `text.go`                               | the readers: Markdown and plain text into prose lines, and the platform text blanked before any rule    |
| `evidence.go`                           | `evidenceCeiling`: the strictest decision each rule's labeled evidence supports                         |
| `internal/calibrate/`                   | the case loader, the precision tally, Wilson, Krippendorff and the shape separation                     |
| `internal/calibrate/cases/<rule>.txtar` | the labeled cases: regression tests and the tuning set                                                  |
| `internal/wordclass/`                   | the word-class tagger the grammar measures read, and its model trained by `proofread-train train`       |
| `train/`                                | the `proofread-train` module: the tagger's trainer, the case replay and the labeling rounds             |
| `testdata/guideline.md`                 | the labeling guideline every round is frozen with                                                       |
| `testdata/rounds/roundN.json`           | one record per labeling round: counts, scores and gates, no text                                        |

## Add a rule

1. Pick its family file, or start one beside `help.go` if no family fits. Declare the
   `Rule` constant there, its `check` (the kinds it judges, any kind it only advises
   on, and `house` if it encodes one repository's conventions), and its `ruleText`:
   the next free PRF code in its family (`catalog.go` lists them), a dimension, a
   one-line `catches` and a `why` that says what the rule protects and what measured
   it.
2. Write the judge. Read the prose the reader hands you; never re-parse Markdown.
   Leave quoted words, code and platform text alone: they are not the author's.
3. Add table tests beside the judge, both directions: what fires and what must not.
4. Add `internal/calibrate/cases/<rule>.txtar` with at least one `hit/` and one `pass/` section
   (`TestLabeledCasesAgreeWithTheRules` requires both). Write the texts yourself.
5. Add the rule to `evidenceCeiling` at `DecisionOff`, unless it is a house rule,
   which ships off anyway. No rule ships on before a frozen round measures it.
6. Run `magus run test libs/proofread`, then `magus affected generate:rw` for the
   rule's reference page, and add a changelog fragment.

## Add a kind

1. Declare the `Kind` in its family file, or in `proofread.go` beside the others.
2. Route it in `judgeText` (`text.go`) to a reader, an existing one if the text is
   Markdown or plain text, a new one if it is not, as `judgeStylesheet` reads CSS.
3. Decide rule by rule which rules judge it, by adding the kind to each check's kind
   list. A rule written for running prose usually does not suit fragments.
4. Add it to `everyKind` (`suppress.go`) and, if the text is read from files, to the
   CLI's subcommand table in `cmd/proofread/main.go`.
5. Document the kind in [the user guide](../../docs/guides/proofread.md).

## Earn a default

A rule's default moves only on a frozen labeling round, run with
`proofread-train calibrate round`; [the round guide](../../docs/guides/proofread-calibration.md)
walks through it step by step. In short:

| Step       | What happens                                                                                                |
| ---------- | ----------------------------------------------------------------------------------------------------------- |
| sample     | seeded, deterministic firings from text no earlier round or committed case holds, at least 10 per source    |
| freeze     | the rule commit, seed, gates, guideline digest, binary sha256 and every source's sha256 are recorded first  |
| label      | two labelers, alone, a note on every label                                                                  |
| adjudicate | someone who never tuned the rule settles each disagreement                                                  |
| score      | precision, Wilson lower bound, alpha and the per-source gate; a rule file changed since the freeze voids it |
| pool       | a deny weighs two frozen rounds on different sources                                                        |

A round that labels 30 or more of a rule's firings gives it a weight, the Wilson 95%
lower bound on its precision, recorded in `evidence.go`'s `weights`; until then a rule
that ships off stays in `unmeasured`. The gates: advise needs a Wilson 95% lower bound of 0.70 over 30 or more firings, on
the worst source with 10 or more, with at most one disagreement per 10 firings (or
alpha 0.80) and a note on every one. A rule's repeat attempt is frozen with z = 2.24,
so trying again cannot pass by luck. Deny needs two rounds on different sources,
pooled to 60 firings with at most 1 wrong, both passing agreement. A rule that passes
gets 10 of its agreed-correct labels spot-checked by a person before its
default moves.

## Keep evaluation data separate

Tune on the committed cases. Once you use a round to change a rule,
measure the fix on a fresh round. Leave held-out examples and sealed sets
untouched.

When a fix stops flagging a false positive, move the case from `fp/` to
`pass/` and add `was=fp:<round>:<id>` to its section header. This preserves
the original judgment for the next evaluation.
