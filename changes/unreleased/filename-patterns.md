### Added

- **Projects can set filename rules by language.** Set the subject and suffix
  order for Go, Buzz or TypeScript under `filename-patterns` in `analyzers.yaml`.
  For example,
  a project can accept `users.service.spec.ts` and flag
  `users.spec.service.ts` without changing another project's conventions.
