### Fixed

- **The knowledge graph keeps long attribute values whole.** A value stays whole up to
  64 KiB, where it was cut at the 256-byte label cap, an op's argv, a marker's arguments and
  a file's last author included. One cut past 64 KiB is named in the `cut_attrs` attribute
  of its node or edge.
