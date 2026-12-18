### Fixed

- **A comment between declarations is reported as such.** A top-level comment with no declaration
  under it was counted and named as a comment inside a body. It keeps that budget, and a
  finding now says it is between declarations.
