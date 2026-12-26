### Changed

- **Breaking: `bounded`, `design` and `frontier` move up one rank in the default
  tiers.** A row forked before the upgrade records its old rank, which no longer
  matches the declaration, so re-fork any row that is live across the upgrade.
  Recorded outcomes keep their old ranks and fold apart from the new ones.
- **Breaking: a job store's `SpawnCeiling` reader is `RuleSetting`,** which takes the
  rule's name, and `guard.SpawnCeilingSetting` is `guard.RuleSetting`.
