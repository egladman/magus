### Changed

- **Breaking: a job that names no `max_claims` takes `jobs.max_claims` from `magus.yaml`, 10 by default, instead of a fixed 3.** `jobs.max_claims` is still the most a job's own `max_claims` may name. A `magus job apply` refused past the cap names which one set it, the job's `max_claims` or `jobs.max_claims` (and whether that is magus's default), and how to raise it. The guard's automatic claims now read the workspace's `jobs.max_claims` too, so they stop at the same cap. Forks no longer get advice to keep `max_claims` at 5 or fewer.
