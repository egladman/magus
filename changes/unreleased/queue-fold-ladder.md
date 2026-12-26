### Changed

- **A green queue gate covers every change beneath it.** `magus queue validate --only`
  gates its change's whole chain on every unit the chain reaches. A green gate records a
  merge for each change beneath, marked `covered_by`, and apply merges each as its own
  commit once its rebuild matches. A red gate above the first change waits and sends
  nobody back. This repository's queue gates each partition at 1, 2, 4 and on, then the
  last change, so sixteen changes cost five jobs.
