### Added

- **A spell can supply an environment variable from a command.** `mgs_getSuppliedEnv`
  maps a name to the command whose output is its value. magus drops any inherited value
  and asks when an op runs, once per project per process. A failing or empty answer
  fails the op with MGS3073. Two spells supplying one name are refused at load.
- **Go ops get `GOROOT` from `go env GOROOT`, whatever the caller has set.** The same
  tests passed where a version manager's shim set it and failed where it was unset.
  Nobody needs to set it now. Every project's cache key moves once, because a step's key
  covers the built-in spells' declarations.
