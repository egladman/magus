### Changed

- **The routing index in MAGUS.md no longer prints a Size column.** Adding one file could tip a
  rounded count such as 2000+ to 3000+ and fail the generate check on a pull request that
  never touched the index. Live counts stay one command away: `magus graph stats`.
