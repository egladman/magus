### Fixed

- **The guard lets an agent run `magus graph build`.** A stale-index refusal names it as
  the fix, yet the authoring rule refused it (MGS3067). It writes only magus's own index, so
  it passes now, with or without `--no-sessions`. `magus session attention answer`,
  named by refusals, writing only the session store, passes that rule but stays a
  person's to run.
