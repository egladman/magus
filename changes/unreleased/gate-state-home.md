### Changed

- **A merge-queue gate runs with the broker off.** Each candidate's box hands its
  hook `MAGUS_BROKER=off`, whatever the queue runs under, since a broker bound
  inside a box would outlive it. A queue run says once that host capacity is not
  arbitrated in its gates, instead of warning about a failed dial. A top-level
  run with `broker: off` also says so once.
