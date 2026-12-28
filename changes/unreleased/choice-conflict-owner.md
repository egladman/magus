### Changed

- **Breaking: Go callers now use `types.ChoiceConflictError`.** When checking an
  error from `magus.Open` with `errors.As`, replace `*magus.ChoiceConflictError`
  with `*types.ChoiceConflictError` from `github.com/egladman/magus/types`.
  The five fields and error messages stay the same.
