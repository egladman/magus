### Changed

- **The lease on a `JudgeCommand`, `JudgeWrite` or `Judge` context is a claim.** The job
  the store binds the session to now outranks it, and `lease_from` then reads
  `contested`. A session bound to no job is still judged under the lease it passes, and
  `lease_from` reads `environment` where it read `flag`.
