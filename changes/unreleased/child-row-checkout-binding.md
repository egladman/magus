### Fixed

- **A child job can be taken after its parent is bound elsewhere.** A writing child,
  like any job whose fork adopts a checkout, records that checkout's head as its
  authority; a worker's fork keeps its own and says so. A `--read-only` child is no
  longer bound to the parent's checkout.
