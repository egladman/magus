### Added

- **A workspace may declare `checkout.fallback` in magus.yaml.** Each line is the
  build that links a checkout's first magus, with `{checkout}` for its path. The
  guard passes a declared line while that checkout has no binary, and offers it as
  a repair line when the running binary cannot load magus.yaml.
