### Changed

- **Breaking: `libs/apiversion` is `libs/reagent/object`.**
  The import path is `github.com/egladman/magus/libs/reagent/object`.
  `apiversion.APIVersion` is `object.Version`, `TypeMeta` is `Header`,
  `Metadata` is `Meta`, `Object` is `Document` and `NewObject` is `New`.
  magus is pre-1.0, so no alias stays behind.
