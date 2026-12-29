### Fixed

- Cross-project target reads now count toward affected projects without imposing
  a build order on unrelated targets. Magus still rejects cycles in build order.
