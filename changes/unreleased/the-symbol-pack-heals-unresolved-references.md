### Fixed

- **The Go symbol index heals a reference it could not resolve.** A package indexed while
  it or an import failed to load is stored with a gap naming each error and indexed again
  next run. A package that gains a symbol re-indexes its importers. Before, `refs` could
  call a used symbol unused until its own file changed.

