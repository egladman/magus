### Fixed

- **The guard loads the committed policy without a process per missing import.** One listing
  of the revision answers every import path it lacks. A policy of 50 modules started 172 git
  processes and now starts 3. A listing that fails refuses the load; it used to read as a file
  the revision does not hold.
