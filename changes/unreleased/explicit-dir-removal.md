### Changed

- **`splice\remove` takes a directory the same plan empties.** As with Go's `os.Remove`,
  the plan must remove or move away every entry under it, untracked ones included, and
  remove each nested directory by name. Otherwise it refuses with
  [MGS1083](https://eli.gladman.cc/magus/reference/codes/magusfile/MGS1083/), naming up to
  five entries. `removesDirs` lists them, deepest first.
- **A refusal carries its own code.** `Refusal.code` names a refusal a caller can catch in
  `plan.refused`, and `splice\apply` fails with that code when every refusal shares it.
- **Breaking: removing an absent path is refused.** `splice\remove` of a missing path is
  refused with [MGS1084](https://eli.gladman.cc/magus/reference/codes/magusfile/MGS1084/).
  `RemoveOptions{ allowMissing = true }` keeps the old answer, reported in `already`.
- **Breaking: `Plan.pruned` is gone.** The implicit prune was never built, and nothing
  removes a directory a plan does not name. `removesDirs` takes its place.
