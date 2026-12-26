### Changed

- **Breaking: a job outcome's `kind` is now `evidence`, and its value `prose` is
  `findings`.** Go's `types.JobKind` is `types.JobEvidence`. Buzz reads `evidence` on a
  model tier request and history record. The run history moves to
  `magus.forecast-history/v1alpha2`, and the first read converts an older file in place.
