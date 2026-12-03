### Changed

- **Breaking: every output ref line names the run that made it.** A passing `magus run -s`
  prints one line per ref, `[pass] lint libs/conventions  oute1d40e978ba1`, grouped by
  target, in place of the flat `refs  out… out…` line. The default output's ref line
  reads `ref  <target> <project>  <ref>`, and failed lines put the target first.
- **`magus run -o json` and `magus affected -o json` carry `refs`.** Each entry names the
  target, project, status and ref of a result the run recorded, dependencies included.
