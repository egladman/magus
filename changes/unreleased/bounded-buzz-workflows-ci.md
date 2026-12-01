### Fixed

- **CI can split targets that share a prerequisite when timing history is missing.**
  If a cross-project dependency already requires a first stage, that stage also
  runs any prerequisite that the later shards would otherwise repeat.
