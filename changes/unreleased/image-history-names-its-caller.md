### Changed

- **Breaking for SDK callers: `libs/image` takes history names from its caller.**
  `Spec.CreatedBy` is required. `ProcessCreatedBy` takes the command first, refuses
  an empty one and returns `(string, error)`. Image errors no longer name magus, and
  history written by magus is unchanged.
