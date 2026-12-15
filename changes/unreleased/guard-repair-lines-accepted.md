### Fixed

- **The guard prints only repair lines it accepts.** Over an existing ./magus it names the
  checkout.bootstrap hook, not the bootstrap or fallback it refuses there. After a timeout, use
  `magus --dry-run shell` instead of the earlier `magus shell --dry-run` example.
  checkout.fallback also matches after a `cd` into its checkout and with a quoted path.
