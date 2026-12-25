### Fixed

- **A shard plan counts the slots each target holds.** `magus affected --plan` ran
  `ci.machine.cores` targets at once on a shard, so four targets that each take every slot
  looked as fast on one runner as on four. A target now holds the slots a run claims for
  it, from its `slots` and `memory_mb`.
