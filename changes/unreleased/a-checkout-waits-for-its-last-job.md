### Fixed

- **A job checkout stands until the last job using it ends.** A checkout a fork made is
  removed once no live job names it, whether the others made or adopted it. Ending the
  last of them through `job exit` now removes it, where before it waited for a later
  `job wait`, and a kept checkout names the job still using it.
