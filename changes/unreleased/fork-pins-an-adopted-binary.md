### Changed

- **`magus job fork` pins the `./magus` of a checkout it adopts** when that binary was built
  from the checkout's contract and is a clean build at the checkout's base. Otherwise the
  fork says which of those failed and prints the `job pin` line. A leased caller's fork
  pins no binary it did not place.
