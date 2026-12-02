### Changed

- **Breaking: a job that names no `max_claims` takes `jobs.max_claims` from `magus.yaml`, 10 by default, instead of a fixed 3.** It is still the most a job may name. A refused claim says which one set the cap and how to raise it. The guard's automatic claims stop at the same cap. Forks are no longer advised to stay at 5.
