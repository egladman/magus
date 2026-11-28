### Fixed

- **A failing cross-project `ctx.needs` member no longer hides the others.** Cross-project
  members ran one at a time while the call was read, and the first failure skipped every
  later member, local ones included. One call now runs every member together after the
  body parks, and reports each failure.
- **A gating failure still runs the advisory members.** Advisory members ran only after the
  gating ones passed; they now run beside them, and their failures still log as advisory.
