### Fixed

- **The docs and console service workers leave other apps' caches alone.** Activating a new
  version of either worker deleted every cache on the origin, including those of other apps
  hosted there. Each now deletes only its own old caches, and answers only from its own
  cache.
