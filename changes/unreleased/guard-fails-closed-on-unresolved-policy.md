### Fixed

- **The guard holds state-changing calls when the committed policy does not resolve.** A
  commit, push, write or spawn waits, naming the error and the `checkout.bootstrap`
  repair. Reads and policy edits still run. A snapshot left unwritten for that reason
  names the failure, not the cache.
