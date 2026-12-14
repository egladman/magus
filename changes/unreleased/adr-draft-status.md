### Changed

- **A decision record is `draft` until it is decided, and a stable release refuses a draft.**
  The ADR statuses are draft, accepted, rejected and `superseded (ADR NNNN)`; `proposed` reads
  as draft. The `pr-decisions` target freezes a record that shipped in a stable release,
  except for dated amendments and superseding it.
