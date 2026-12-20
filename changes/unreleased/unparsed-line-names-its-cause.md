### Fixed

- **A shell line that does not parse now names why.** A stray backtick inside double
  quotes is refused as a backtick substitution, with single quotes or `$(...)` as the fix.
  Any other line that fails to parse is refused with the parser's position and message, where it
  once read "cannot classify".
