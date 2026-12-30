# proofread

Choose the text kind with the first argument. Proofread checks guides
for steps readers can follow and reference pages for terms they can look up.

## Review the project glossary

Pass authored Markdown from one project's base revision and a separate draft.
The keys name sources for the report. Proofread opens no files.
For a `code-comment` draft, set `language` to `go`, `ts` or `buzz`
and put the source code in `text`.

```sh
libs/proofread/gen/proofread glossary --stdin <<'EOF'
{
  "documents": {
    "design.md": "Architecture Review Council (ARC) approves changes.",
    "guide.md": "Ask ARC to turn the train green.\n\nJoin the project chat.",
    "release.md": "We turn the train green before shipping.\n\nJoin the project chat."
  },
  "symbols": { "api.go": ["ARC"] },
  "kind": "reference",
  "text": "ARC can turn the train green."
}
EOF
```

The report finds `ARC` and `turn the train green` in two documents each.
It links the expansion to line one of `design.md`. The copied invitation
counts once, so it stays out of the report.

Supply exported identifiers from the same revision if available. Omit
`symbols` when there is no index. Leave generated files, fixtures, copied
navigation and dependencies out of both inputs.

The report lists exact spellings, independent documents and definitions
with line numbers. Identical passages count once. Phrases of two to five
words need two documents. A shorter phrase seen only inside a longer one
drops out. Ordinary single words need three documents, or two with a heading.
An explicit definition or a matching identifier also qualifies a term.

`matches` links each exact match to its term, rule and zero-based index in
`findings`. It flags competing definitions or spellings. Review these before
considering an exception. Even frequent misspellings can qualify. Readers may still need an acronym explained.
The report keeps every decision, uses the kind's default rules and reads
no private voice profile. A successful report exits zero.

## Try it

From the repository root, build the CLI and check a file.

```sh
magus run proofread-build libs/proofread
libs/proofread/gen/proofread reference README.md
```

The [user guide](https://eli.gladman.cc/magus/guides/proofread/) covers
installation, hooks, custom kinds, and rule settings. Use
`proofread explain <rule>` to see why a rule fired.

## Propose a spelling change

Enable the glossary with `{"rules":{"terms":"deny"}}` in `decisions.json`.
From the workspace root run
`proofread reference --fix --decisions decisions.json docs/page.md`.
Pass one slash-separated relative file path. The command writes a single
Splice Fix as JSON to stdout and leaves the page untouched. It exits 2
with a diagnostic if no term needs changing or any match is ambiguous,
protected, or on a line changed by Markdown processing.

In Go, pass the original UTF-8 file contents. Each edit carries the SHA-256
digest of the whole file, including line endings. Lines and byte columns
start at 1. LF starts a new line. The end is exclusive.

```go
rules := map[proofread.Rule]proofread.Decision{proofread.RuleTerms: proofread.DecisionDeny}
fix, err := proofread.SuggestFix(path, text, proofread.KindReference, proofread.WithDecisions(rules))
```

## Check a runbook

Save this policy as `decisions.json` and run
`proofread runbook --decisions decisions.json runbook.md`.

```json
{
  "kinds": {
    "runbook": {
      "reader": {"format": "markdown"},
      "rules": {"focus": "advise", "digression": "advise", "procedure": "advise", "claim": "advise"}
    }
  }
}
```

The first three checks start off on built-in kinds. Set each decision separately.
The [guide](https://eli.gladman.cc/magus/guides/proofread/) gives examples.

## Compare two short drafts in Go

Fit one model per question and setting. The standalone library collects
no history and leaves CLI grades unchanged. Keep models outside the repo.

```go
// Import "github.com/egladman/magus/libs/proofread".
// Supply selected []proofread.VoiceLabel for one question and setting.
model, err := proofread.FitVoicePairs(labels, 1, 0.7)
if err != nil {
    return err
}
pair := proofread.VoicePair{
    Locale: "en", Setting: "chat",
    A: "Check the door.", B: "Please check the door.",
}
result, err := model.Compare(pair, "more")
if err != nil {
    return err
}
if result.SuggestB {
    fmt.Println(pair.B)
}
```

[See the working example](personal_example_test.go) with synthetic labels.

| Ask                   | Set `Source` to | Choose one question                             |
| --------------------- | --------------- | ----------------------------------------------- |
| The author            | `author`        | `preference`                                    |
| An independent reader | `reader`        | `warmth`, `excitement`, `directness` or `blame` |

Use English and separate chat, review and checklist labels. Verify each
source. Record `A`, `B`, `tie` for both or neither, or `unsure` for missing
context. Scoring requires six decisive pairs with observed differences.
This minimum alone says nothing about accuracy. Freeze the fit with
`encoding/json`. It stores versioned coefficients and counts without drafts.

Here the squared penalty is 1. Advice needs probability 0.7 in the requested
direction. Choose `more`, `less`, `score` for estimates alone or `off`.
`ProbabilityA` estimates the chance of choosing A given a decisive choice.
A missing score means the model abstained. Inspect `Cues` for byte ranges
and signed log odds. The intent check allows narrow request and punctuation
edits. Review suggestions for changes of emphasis.

- `DraftRequest("check the door", "noon", "")` starts an editable line.
  An empty action shows a blank. Keep conditions in the request.
- `PredictAsides` estimates a count over a future batch. Manually label
  optional asides `plain` or `parentheses`. Mark code, citations and required
  conditions `exclude`. Any `unsure` or fewer than ten opportunities
  withholds the range.
- `EvaluateVoicePairs` tests later conversations held out in full. Compare
  unwanted advice and changes of meaning with silence and a fixed phrase
  list. Check coverage, agreement, Brier score and choices by probability
  band. Evaluate short replies separately.

## Findings

The CLI writes a JSON array to standard output. An empty array means the
check found no issues. Exit code 1 means at least one finding blocks the
change. Exit code 2 means the check could not run.

| Field      | Holds                                                                               |
| ---------- | ----------------------------------------------------------------------------------- |
| `node`     | what was judged: the symbol's node, the file argument, or the kind read from stdin  |
| `source`   | where: the symbol's index position, `path:line`, or the path alone for a whole text |
| `kind`     | the kind of text checked                                                            |
| `rule`     | the rule's name                                                                     |
| `code`     | the rule's `PRF` code, from its own domain in `libs/diagnostics`                    |
| `decision` | `advise` or `deny`; `off` never appears                                             |
| `message`  | the fix, with an example where the rule has one                                     |
| `match`    | the offending text, or `""` for a budget                                            |
| `url`      | the rule's page, `https://eli.gladman.cc/magus/reference/proofread/<rule>/`         |
| `weight`   | what the finding costs its text's grade: its rule's weight on `advise`, 0 on `deny` |

## Changing proofread

Start with [the contributor guide](https://github.com/egladman/magus/blob/main/libs/proofread/contributing.md)
to add a rule or kind. The [calibration guide](https://eli.gladman.cc/magus/guides/proofread-calibration/)
explains how labeled examples determine which findings block a change.
