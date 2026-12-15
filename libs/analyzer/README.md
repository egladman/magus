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

## Configure a project

The [policy reader](policy.buzz) reads `analyzers.yaml` from the project root.
The runner passes the named check its `settings`. The check interprets its
own `baseline` and `exits`. A project without a file uses the strict defaults.

For Go checks that need type information, see [conventions](../conventions/).
