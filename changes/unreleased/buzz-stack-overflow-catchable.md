### Fixed

- **A Buzz call stack overflow is catchable on every path.** Direct recursion, and
  recursion through a callback, `CallValue`, a fiber or a collector, all stop at the
  1000-frame cap with one error, `vm.ErrStackOverflow`. A script `catch` binds its message;
  uncaught, the host gets it. No recursion reaches the Go stack.
