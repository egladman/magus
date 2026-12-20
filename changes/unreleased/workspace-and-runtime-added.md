### Added

- **The activity log records job changes and failed writes.** Each entry identifies
  the operation, the acting lease and the target job. A committed write stays
  marked as such even if a later step failed. Entries contain no job payload.
- **Allow job record transforms and dry runs.** The guard permits redirected record transforms and supported job input pipes. Bound workers can preview job forks and applications without changing their lease.
- **A job claims what it deletes with `paths.remove`.** An entry may be a project root
  or a magusfile, so neither MGS3018 nor MGS3036 refuses it. Fork derives an absent
  postcondition per entry and refuses an entry meeting another live job's path. The
  lease lets its holder remove or move out what is there, never edit it.
- **`hack/dev/show-restructure-options.buzz` shows restructure options for a directory.**
  Given `--scope`, it reads the import graph and prints fold, move and break-cycles
  proposals with before and after trees, importers rewritten, a cycle check, and
  alternatives with one line for and against. `-o json` gives stable ids.
- **`layout.Branch` carries a `Change` and a `Tag`.** A change (added, removed or moved)
  is drawn as `+`, `-` or `~` in a one-column gutter. A tag (cycle or repeat) is a word
  after the label. A moved branch names the other side in its `Note` or prints
  `(moved)`.
- **`layout.PathNodes` and `layout.Diff`.** `PathNodes` builds branches from slash
  paths under their common directory. `Diff(before, after)` marks what changed between
  two path trees and returns `layout.TreeDiff{Before, After}`, which are printed one above
  the other. Moves are matched by base name and a content key the caller passes.
