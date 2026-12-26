### Added

- **`magus\change().base()` resolves the base once.** It returns `{ref, commit, source}`: the ref as resolved, its merge base with the change's head, and where the ref came from. A base that resolves to no commit is an error naming the ref. Only git finds a merge base; other backends decline by name.
- **`magus\change()` lists, diffs and reads from that base.** `files()` lists each changed path with its status. `patch(paths)` is the zero-context unified diff of the paths the globs match. `read(path)` is a file's text at the base, null when the base lacks it. Each returns a `result\Result`. Renames are not detected yet, so `files().renames` is false.

### Changed

- **Breaking: `magus\Change`'s fields are `since`, `hunks` and `digests`.** They were `base`, `patch` and `files`, which are now the methods above. In Go, `types.Change` has `Since`, `Hunks` and `Digests`, and its JSON keys match.
