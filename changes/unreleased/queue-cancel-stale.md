### Fixed

- **Fresh main pushes cancel stale queue validation.** A first-attempt push to main
  replaces validation against the previous base, so a newer merge can advance the
  queue promptly. Dispatches and reruns still wait for active validation; active
  apply jobs keep running.
