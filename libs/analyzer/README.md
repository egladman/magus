# analyzer

This library runs lint checks written in Buzz. For example,
[the lockfile check](lockfiles-are-sorted.buzz) finds entries in the wrong
order. The [runner](runner.buzz) decides which files the check sees and
reports each problem with a location and a fix.

## Add a check

1. Start with [a small check](markdown-carries-no-mermaid.buzz). Give the
   check a name, file patterns, and a fix. Set its scope to a project or
   the whole workspace.
2. Register it in the workspace's [plan](../../analyzers.buzz). A pattern
   that matches no files causes a finding, so check it against a real project.
3. Cover a failure and a passing case in [the tests](analyzer_test.buzz).
   [The catalog fixture](../../cmd/magus/testdata/script/analyzer_catalog.txtar)
   shows how another workspace imports the checks.

Run `magus buzz analyzers.buzz -- --only <name>` to try one check.

## Suggest an edit

Keep the human-readable `fix` and set `Finding.suggestion` when the check
knows the exact change. Import [fix](fix.buzz) as `fix`. For example, to
replace the first three bytes of `source`, call
`fix\replace("a.md", source: source, start: 0, stop: 3, replacement: "new")`.
The helper returns `null` for a reversed range or an offset outside the file.
If it returns an edit, include it in `fix\Fix{ edits = [edit] }`.

Use workspace-relative slash paths and zero-based byte offsets at UTF-8
boundaries. The end is exclusive. The helper hashes the original file and
derives the expected text and one-based line and byte columns. Serialize
the suggestion with `json\stringify` to propose all edits together.
The runner never applies them.

## Watch a run

The runner logs to stderr as each check finishes, with its time and file
count. Add `-v` to see each check start too:
`magus -v buzz analyzers.buzz`. A passing target's output is withheld under
`magus run`, so set `MAGUS_LOG_STREAM=1` there. `MAGUS_LOG_SILENT=true`
hides all of these lines. Under `magus run`, ask for the starts with
`MAGUS_LOG_LEVEL=debug`.

## Configure a project

The [policy reader](policy.buzz) reads `analyzers.yaml` from the project root.
The runner passes the named check its `settings`. The check interprets its
own `baseline` and `exits`. A project without a file uses the strict defaults.

For Go checks that need type information, see [conventions](../conventions/).
