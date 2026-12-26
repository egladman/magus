### Fixed

- **An unread push is never `denied again`.** A push the guard could not finish checking
  is refused in full on every try, sets no repeat marker, and names the command that
  finishes the same read with no hook deadline.
