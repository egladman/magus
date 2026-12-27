### Added

- **`log\sink` installs a `Logger`.** Declare an `object<log\Logger>` with the methods of
  the free functions and pass one to `log\sink`. `trace`, `debug`, `info`, `warn`, `error`
  and `at` then call it, in place of magus's own logger. A second call replaces the first.
- **A sink belongs to the session that received the call.** A child session installing
  one leaves its parent's functions untouched. It lasts until that session is released: a
  pooled worker session that installs one inside a target keeps it for the targets it runs
  afterwards. Install it where the run starts, until a run has a boundary.
- **An installed logger can forward.** A log call made inside the logger reaches magus's
  own logger, so one can prefix or filter a message and pass it on. The playground and
  the dry run bind `log\sink` as a run does.
