### Added

- **A worker can claim a path by proof through `magus job apply`.** Send `id` and `claim` with each path proved by `refs:<symbol>`, `test:<file>`, `output:<project>:<target>` or `released`; the store re-proves it and records it on `claims`. `max_claims` caps a job; `jobs.max_claims` in `magus.yaml` (default 10) caps a job that names none and is the most one may name.
