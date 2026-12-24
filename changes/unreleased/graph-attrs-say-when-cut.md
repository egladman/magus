### Fixed

- **The knowledge graph no longer cuts attribute values without saying so.** A value stays
  whole up to 64 KiB, where it was cut at the 256-byte label cap. One cut past that is
  named in the `cut_attrs` attribute of its node or edge.
