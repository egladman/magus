### Fixed

- **A buzz test or check run of the checkout bootstrap script is no build.** The guard
  read `magus buzz -t` and `--check` of that script as the placement run and refused it
  under a worker lease. It now reads the buzz flags and lets a run that executes no main
  through. A real run, or a flag set that does not parse, is still refused.
