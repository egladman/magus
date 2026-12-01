### Changed

- **Breaking: a digit never starts a word in a target, charm, spell or op name.**
  Names split only at separators and case changes, so `test_jsonv2` is `test-jsonv2`,
  not `test-jsonv-2`. A name spelled with a digit after a letter answers only to its
  new canonical form, and `build2` and `build-2` are two names. The tag pages' URLs
  change with the rule.
- **Breaking: `strings\kebabCase`, `snakeCase`, `camelCase` and `pascalCase` break
  words where target names do.** `strings\snakeCase("testJsonv2")` is `test_jsonv2`,
  not `test_jsonv_2`. The four, `strings\words` and target names keep letters and
  digits of any script, so `kebabCase("café")` is `café`, and `strings\words` splits
  where they do, so `parseHTTPResponse2` is `parse`, `HTTP`, `Response2`.
