### Added

- **magus's general lint rules ship as an importable catalog.** A workspace borrows them
  from one `analyzers.buzz` that imports the `magus/analyzer/*` modules, and the go spell
  takes magus's golangci config as its default. Rules only magus needs stay in its own
  `hack/lint`.
- **`generated-code-lives-in-gen` refuses generated Go outside a `gen/` directory.** It
  joins the catalog beside the rules it moved.
