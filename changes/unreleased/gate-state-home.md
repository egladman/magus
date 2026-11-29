### Changed

- **A merge-queue gate runs with the broker off.** Each candidate's box sets
  `MAGUS_BROKER=off`, and a nested magus inherits it, since a broker bound inside
  a box would outlive it. Each gate says once that host capacity is not
  arbitrated there, instead of warning about a failed dial. A top-level run with
  `broker: off` now also says so once.
