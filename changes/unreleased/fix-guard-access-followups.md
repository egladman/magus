### Changed

- **Breaking: names and the string re-casers keep letters of any script.** Target
  names, `strings\kebabCase`, `snakeCase`, `camelCase` and `pascalCase` keep
  non-ASCII letters, so `kebabCase("café")` is `café`. `strings\words` splits where
  they do, keeping a digit in its word: `parseHTTPResponse2` is `parse`, `HTTP`,
  `Response2`.
