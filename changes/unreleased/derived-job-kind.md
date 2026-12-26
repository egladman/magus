### Added

- **A job has a kind: `read`, `write` or `integrate`.** It is read off the row: a
  read-only row reads, a row that names branches to merge integrates, and any other
  writes. `job fork`, `job apply` and `describe job` print it beside the model tier. A
  model tier request carries it as `kind`, and a job outcome records it, so the tier
  history keeps one record per tier, kind and evidence. An outcome recorded before this
  carries no kind and keeps a record of its own.
