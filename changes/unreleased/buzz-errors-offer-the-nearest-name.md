### Changed

- **An unknown Buzz name offers the nearest one.** A missing module, member, field, enum
  case or variable names the closest real one. When nothing is close, a missing module or
  member lists what exists.
- **A Buzz check reports more mistakes in one pass.** `magus buzz --check` reads past the
  three syntax mistakes and reports every missing import at its own line, where the first
  used to stop the check with no position.
- **Buzz parse errors spell keywords and operators.** They say `got '>'` where some printed
  an internal token number.
