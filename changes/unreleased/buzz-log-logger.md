### Added

- **`log\sink` installs a `Logger`.** Declare an `object<log\Logger>` with the methods of
  the free functions and pass one to `log\sink`. `trace`, `debug`, `info`, `warn`, `error`
  and `at` then call it for the rest of the run, in place of magus's own logger. A second
  call replaces the first.
- **An installed logger can forward.** A log call made inside the logger reaches magus's
  own logger, so one can prefix or filter a message and pass it on. The playground and
  the dry run bind `log\sink` as a run does.
