### Fixed

- **A shard plan counts the slots each target holds.** `magus affected --plan` ran
  `ci.machine.cores` targets at once on a shard, so four targets that each take every slot
  looked as fast on one runner as on four. A target now holds its declared `slots`, and
  its declared `memory_mb` stands in for a peak the history lacks.
