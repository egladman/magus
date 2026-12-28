### Fixed

- **A handed-on judge no longer names `--recover`.** A checkout's `./magus` that judges
  on its clean stamp told a session to rebuild it from uncommitted changes. That build
  carries no stamp, so the session's binary stopped handing it calls and every write was
  refused. The deny now says a person commits or restores the changes first.
