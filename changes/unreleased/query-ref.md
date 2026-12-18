### Changed

- **Breaking: `magus query ref` reads every ref kind, and `query output` reads runs
  only.** A `grd`, `mcp`, `tok` or `policy` ref given to `query output` is refused
  with the `query ref` command. `query ref --kinds` lists the registry: each prefix,
  its store, retention and reader.
