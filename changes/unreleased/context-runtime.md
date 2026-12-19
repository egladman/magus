### Added

- **std's host Runtime contract.** A Go host puts `std.Runtime`, the policy,
  runner, network and other capabilities the std modules call, on a context
  with `std.WithRuntime`. `std.ContextRuntime` reads it back and returns
  `std.ErrNoRuntime` when the context carries none. A capability the host left
  nil fails with an error that names it.
