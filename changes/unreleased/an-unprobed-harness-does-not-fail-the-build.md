### Fixed

- **A hook the install could not probe no longer fails the build.** A probe that misses its
  10s limit on a loaded machine is reported as unprobed, with the hook's reason and the
  `magus agent harness verify --id <harness>` that probes it again. A hook that was probed
  and is wrong still fails. The bootstrap says the line and goes on.
