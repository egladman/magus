### Fixed

- **The guard lets an agent run `magus graph build`.** A stale-index refusal names it as
  the fix, yet the authoring rule refused it as a program whose writes it could not
  classify (MGS3067). It writes only magus's own index, so it passes now, with or
  without `--no-sessions`. `magus session dispose`, which a refusal also names and which
  writes only the session store, passes too.
