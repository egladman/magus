# proofread

proofread checks writing against rules for its audience. The first argument
selects a kind of text. For example, a guide needs steps a reader can follow,
while a reference page needs terms a reader can look up.

## Try it

From the repository root, build the CLI and check a file.

```sh
magus run proofread-build libs/proofread
libs/proofread/gen/proofread reference README.md
```

The [user guide](https://eli.gladman.cc/magus/guides/proofread/) covers
installation, hooks, custom kinds, and rule settings. Use
`proofread explain <rule>` to see why a rule fired.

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
