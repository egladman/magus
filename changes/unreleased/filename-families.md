### Added

- **The Go `filenames` analyzer** flags a new name such as `policy_index.go` when no sibling shares `policy` and the file declares no `PolicyIndex`. Removing the last sibling also triggers the check. Set `families: true` without a `base` to audit existing names.
