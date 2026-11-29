### Changed

- **A merge-queue gate runs with the broker off.** Each candidate's box sets
  `MAGUS_BROKER=off`, and a nested magus inherits it, since a broker bound inside
  a box would outlive it. Each gate says once that host capacity is not
  arbitrated there, instead of warning about a failed dial. A top-level run with
  `broker: off` now also says so once.

### Fixed

- **A nested magus under a sandbox keeps its own state.** On Linux, a magus
  started by `magus\cmd` under a sandbox could not open its sealing key or write
  its session store or guard policy snapshot, and no broker could bind beside it.
  Only the nested process gets read and write there; its own Buzz and steps stay
  denied them.
