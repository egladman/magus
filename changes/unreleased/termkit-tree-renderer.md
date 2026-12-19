### Added

- **`layout.Branch` carries a `Change` and a `Tag`.** A change (added, removed or moved)
  is drawn as `+`, `-` or `~` in a one-column gutter. A tag (cycle or repeat) is a word
  after the label. A moved branch names the other side in its `Note` or prints
  `(moved)`.
- **`layout.PathNodes` and `layout.Diff`.** `PathNodes` builds branches from slash
  paths under their common directory. `Diff(before, after)` marks what changed between
  two path trees and returns `layout.TreeDiff{Before, After}`, which are printed one above
  the other. Moves are matched by base name and a content key the caller passes.

### Changed

- **Breaking: `layout.Tree` draws a whole tree.** `Tree(branches, ascii, guide)` takes a
  pre-ordered list of `layout.Branch` values and returns one `termkit.Line` per branch.
  The one-glyph `Tree(i, n, ascii)` is removed, with no replacement: a caller that lays
  out its own rows takes its prefix from `layout.UnicodeGuides` or `layout.ASCIIGuides`, picked by locale. In Buzz,
  `layout\tree(i, n: 3, ascii: true)` becomes
  `layout\tree(layout\pathNodes(paths), ascii: true, guide: termkit\sgr_dim())`.
- **Every tree magus draws uses one 4-column glyph set.** It is `├── ` `╰── ` `│   ` in
  Unicode and `|-- ` `` `-- `` `|   ` in ASCII. The band's failure and wait trees widen by
  two columns, and `magus graph --tree` and the server status tree close a branch with
  `╰──` instead of `└──`.
- **The band draws its trees in ASCII outside a UTF-8 locale.** It already did so for its
  spinner.
- **`magus graph --tree` names why it stops.** A project reached again ends in `(cycle)`
  when it is its own ancestor and `(repeat)` otherwise, in place of `(visited)`.
