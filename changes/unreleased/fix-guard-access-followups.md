### Changed

- **Breaking: names and the string re-casers keep letters of any script.** Target
  names, `strings\kebabCase`, `snakeCase`, `camelCase` and `pascalCase` keep
  non-ASCII letters, so `kebabCase("café")` is `café`. `strings\words` splits where
  they do, keeping a digit in its word: `parseHTTPResponse2` is `parse`, `HTTP`,
  `Response2`.
- **Breaking: the members of one `ctx.needs` call run concurrently, in no order.** A
  target that relied on an earlier member finishing before a later one starts, such as
  one writing a file the next reads, now races. Declare that dependency in the later
  target's own `ctx.needs`.
