### Fixed

- **The Go symbol index heals a reference it could not resolve.** A package indexed while
  it or a package it imports failed to load is stored with a gap naming each error, and is
  indexed again on the next run. A package that gains a symbol re-indexes every package
  that imports it. Before, such a reference stayed missing until its own file changed, so
  `refs` and the export-scope measure reported a used symbol as unused. Every Go symbol
  index is rebuilt once.
