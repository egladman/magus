### Changed

- **Breaking: a graph node's codes move from the `diagnostic` attribute to a
  `diagnostics` list.** A node can carry more than one code, such as MGS7001 and MGS7008.
  Read `diagnostics` where a reader read `attrs.diagnostic`. An edge carries the list too.
- **The knowledge graph keeps long attribute values whole and names every cut.** A value
  stays whole up to 64 KiB, where an op's argv, a marker's arguments and a file's last
  author were cut at 256 bytes. A new `cut` list names each value a cap cut. An attribute
  cut past 64 KiB puts MGS7008 on its node or edge.
