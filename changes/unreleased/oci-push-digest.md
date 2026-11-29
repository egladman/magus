### Fixed

- **A blob push refuses bytes that miss their digest before the registry has them all.**
  The OCI client checked the digest only at the end of the stream, after the last byte
  had gone out, so a wrong blob could reach the registry whole and its refusal named a
  bare `400 Bad Request` instead of the digest.
