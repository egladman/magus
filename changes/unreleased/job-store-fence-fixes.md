### Fixed

- **An upgrade over a live job names the magus that finishes it.** A job store upgrade
  refused while a job runs now names the store's last writer by version and commit, with
  one line to get it: install that release, or run the workspace's `checkout.bootstrap`
  script at that commit. A header that records no writer says so.
- **A stale magus appends to no job log.** The contract check that refused a stale
  binary's row write now runs before every write to the job store, so recording an
  attempt, a grant, a revocation or a grade is refused too, with every file unchanged.
