### Fixed

- **The knowledge graph keeps long attribute values whole, and names every cut.** A value
  stays whole up to 64 KiB, where it was cut at the 256-byte label cap, an op's argv, a
  marker's arguments and a file's last author included. A node's or edge's new `cut` list
  names each value a cap cut, its label, doc and source included. An attribute cut past
  64 KiB puts MGS7008 on its node.

### Changed

- **Breaking: a graph node's codes move from the `diagnostic` attribute to a
  `diagnostics` list.** A node can carry more than one code, such as MGS7001 and MGS7008.
  Read `diagnostics` where a reader read `attrs.diagnostic`.
