### Changed

- **Breaking: gopherbuzz caps all nesting at 1024 levels, not parentheses at 200.**
  Lists, maps, objects, prefix operators, `if`, `match`, functions, blocks, types and
  operator chains share one counter, which interpolation holes continue. A deeper source
  is refused with `expression nested too deeply (limit 1024)` and the construct, instead
  of overflowing the Go stack.
