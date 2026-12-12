### Added

- **A spell can supply an environment variable from a command.** `mgs_getSuppliedEnv`
  maps a name to the command whose output is its value. magus removes any inherited
  value and asks when an op of the spell runs, once per project per process. A command
  that fails or prints nothing fails the op with MGS3073, and two spells supplying one
  name to a project refuse at load.

### Fixed

- **Go ops get `GOROOT` from `go env GOROOT`, whatever the caller has set.** The same
  tests passed where a version manager's shim set it and failed where it was unset.
  Nobody needs to set it now. Every project's cache key moves once, because a step's key
  covers the built-in spells' declarations.
