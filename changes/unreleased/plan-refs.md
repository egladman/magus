### Fixed

- **Planning a command no longer requires a slot grant.** `magus affected --plan`
  keeps `$MAGUS_SLOTS` in command arguments such as `go vet -p=$MAGUS_SLOTS`.
  The runner fills in the slot count when the step starts.
