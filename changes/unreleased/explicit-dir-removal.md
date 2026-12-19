### Changed

- **`splice\remove` takes a directory the same plan empties.** Like Go's `os.Remove`, it
  removes the directory only when the plan removes or moves away every entry under it,
  untracked and ignored ones included, and removes each nested directory by name. A
  directory that would still hold an entry is refused with
  [MGS1083](https://eli.gladman.cc/magus/reference/codes/magusfile/MGS1083/), naming up to
  five of them. The plan lists the directories in `removesDirs`, deepest first, and apply
  checks each again before it writes anything. The workspace root, a `.git` directory and a
  symlink to a directory are refused, and `recursive` stays unbuilt.
- **A refusal carries its own code.** `Refusal.code` names a refusal a caller can catch in
  `plan.refused`, and `splice\apply` fails with that code when every refusal shares it.
- **Breaking: removing an absent path is refused.** `splice\remove` of a path that does not
  exist is refused with
  [MGS1084](https://eli.gladman.cc/magus/reference/codes/magusfile/MGS1084/) where it used
  to stand as already held. Pass `RemoveOptions{ allowMissing = true }` to keep the old
  answer: the plan reports it in `already`.
- **Breaking: `Plan.pruned` is gone.** The implicit prune was never built, and nothing
  removes a directory a plan does not name. `removesDirs` takes its place.
