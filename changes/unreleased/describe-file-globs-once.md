### Changed

- **`magus describe file` over many files is about 3 times faster.** It builds each
  project's globs once per call instead of once per file. The output is unchanged.
