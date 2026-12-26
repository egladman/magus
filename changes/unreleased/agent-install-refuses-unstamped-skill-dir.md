### Changed

- **Breaking: `magus agent install` no longer overwrites a skill it did not stamp.** A
  directory under a shipped skill's name whose `SKILL.md` has no magus stamp is refused,
  with or without `--force`. Move your skill to a name of its own.
