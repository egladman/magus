### Added

- **A job claims what it deletes with `paths.remove`.** An entry may be a project root
  or a magusfile, so neither MGS3018 nor MGS3036 refuses it. Fork derives an absent
  postcondition per entry and refuses an entry meeting another live job's path. The
  lease lets its holder remove or move out what is there, never edit it.
