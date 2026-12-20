### Fixed

- **Buzz, MCP and Go SDK job writes now check the checkout and caller.** A stale
  binary refuses the write with MGS1021. An HTTP caller cannot use a conflicting
  checkout binding, and a caller with no lease no longer inherits the daemon's.
