### Added

- **A `bulk` model tier sits between `routine` and `bounded` in `magus/modeltiers`.**
  It caps a worker at 400000 tokens of context and loads the full skill bodies, so
  mechanical work too large for routine's 100000-token cap runs on the routine model.
- **The name `bulk` was picked over `sweep`, `wide`, `broad`, `standard`, `extended`,
  `long` and `chore`.** `sweep` is the job sweep, `wide` and `broad` read as lease
  widening, `standard` is a retired tier, `extended` and `long` name the context
  rather than the work, and `chore` says nothing of size.
- **`magus job fork` judges a job's scope against its tier's context cap
  (`model-tier-scope`).** The scope is the bytes of the instructions and write files,
  and one within the cap in bytes fits. Past that, the median context per byte
  recorded at the tier predicts the tokens. It advises by default; `deny` refuses a
  predicted overrun.
- **A tier no harness row names runs the model of the tier below, and says so.**
  `magus describe job` names the shared model and the missing row.
- **A job outcome records `scope_bytes`,** the bytes of its instructions and write
  files when it ended, which the prediction reads.
