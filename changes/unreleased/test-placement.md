### Changed

- **Find an existing home for code and tests.** The architecture and
  test design skills now show how to query owners, paired files and
  candidate suites, then decide whether an existing case already
  checks the behavior. At job fork and scope expansion, the planner
  runs the embedded test selection on the existing graph and points
  new tests to an existing suite when one is known. On request the
  lookup compares declared test pairs, static references and unknown
  relationships for the same suites at two pinned revisions.
