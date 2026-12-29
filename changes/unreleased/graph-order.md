### Fixed

- **Cross-project target reads no longer cause false build cycles.** Magus
  follows these reads when selecting affected projects and still rejects
  cycles in the declared build order.
