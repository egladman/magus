### Changed

- **Go callers of `libs/image` now supply the document identity.** Pass an
  `image.SBOM` with `NamespacePrefix` and `Tool` before the output path in
  `WriteSBOM`. Set `Provenance.BuildType` when calling `WriteProvenance`.
  Magus supplies the same values it used before. The Buzz API is unchanged.
