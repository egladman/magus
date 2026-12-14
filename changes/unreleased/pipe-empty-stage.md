### Fixed

- **A record stage no longer misses the magus stage its shell has yet to fork.** A shell
  holds the pipe's read end between forking `a` and `b` of `magus run a | magus run b`;
  `a` now waits out that gap, so `b` gets records instead of running nothing. A stage
  that gives up waiting after 3s says so.
