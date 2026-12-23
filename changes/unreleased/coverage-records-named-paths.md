### Changed

- **Breaking: a run records the paths its `--` args named in its own tree, and the push
  check reads those.** A stale checkout no longer widens a run's scope. Coverage lines and
  job-row runs recorded earlier count for nothing, so their checks rerun. The job store
  moves to `safetyscissors.job/v1alpha12`, which an older magus refuses.
