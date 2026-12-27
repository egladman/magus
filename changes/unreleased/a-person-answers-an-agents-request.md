### Changed

- **Breaking: `magus session dispose` is removed; a person answers with `magus session attention answer <id> <text>`.**
  The text may be one of the request's options. `magus session attention ls --all`
  lists closed requests, each with its answer or its withdrawal, and a request raised
  again keeps its earlier answer. `-o json` prints nested records: `summary`, `job`,
  `origin`, `answer`, `withdrawal`.
