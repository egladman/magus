### Changed

- **Breaking: `magus queue` renames `--facts` to `--inspector`.** Update `plan`,
  `validate`, `apply` and `reviews` invocations. The inspector receives the same
  query names and input and returns the same JSON.
