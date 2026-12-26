### Added

- **A job has a kind: `read`, `write` or `integrate`.** A read-only row reads, a row
  that names branches to merge integrates, and any other writes. `job fork`, `job apply`
  and `describe job` print it. A model tier request carries it, and tier history keeps
  one record per tier, kind and evidence.
