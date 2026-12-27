### Changed

- **A rule file nothing runs fails conventions.** Every file under `hack/lint` must be
  reached by `analyzers.buzz`, the root magusfile or CI, directly or through a rule that is,
  and every `hack/` script a skill names must exist. `hack/lint/types-hold-domain-types.buzz`,
  which nothing ran, is deleted; ADR 0096 records where a unit lives.
