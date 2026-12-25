### Added

- **A `bulk` model tier sits between `routine` and `bounded` in `magus/modeltiers`.**
  It caps a worker at 400000 tokens of context and loads the full skill bodies, so
  mechanical work too large for routine's 100000-token cap runs on the routine model
  instead of the bounded one. This repository maps it to Haiku, the routine model.
  The other names weighed were `sweep` (already the job sweep that ends rows),
  `wide` and `broad` (read as lease widening), `standard` (a retired tier name),
  `extended` and `long` (they name the context, not the work) and `chore` (says
  nothing of size).
- **`magus job fork` judges a job's scope against its tier's context cap
  (`model-tier-scope`).** The scope is the bytes of the instructions and the write
  files. A scope within the cap in bytes is never judged, since a byte costs at most
  one token. Past that, the median context per byte of the jobs recorded at the tier
  predicts the tokens, and the advice names the cheapest tier above whose cap holds
  them. It advises by default; `deny` refuses a fork predicted past the cap.
- **A job outcome records `scope_bytes`,** the bytes of its instructions and write
  files when it ended, which the prediction reads.

### Changed

- **Breaking: `bounded`, `design` and `frontier` move up one rank in the default
  tiers.** A row forked before the upgrade records its old rank, which no longer
  matches the declaration, so re-fork any row that is live across the upgrade.
  Recorded outcomes keep their old ranks and fold apart from the new ones.
- **Breaking: a job store's `SpawnCeiling` reader is `RuleSetting`,** which takes the
  rule's name, and `guard.SpawnCeilingSetting` is `guard.RuleSetting`.
