### Changed

- **A comment limit that is too high no longer fails lint.** A file holding fewer comment
  findings than its `analyzers.yaml` row allows is printed with both numbers and the
  command that lowers the row. A file over its limit still fails, and so does a row for a
  file that is gone.
