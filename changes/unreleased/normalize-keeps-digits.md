### Changed

- **Breaking: a digit never starts a word in a target, charm, spell or op name.**
  Names split only at separators and case changes, so `test_jsonv2` is `test-jsonv2`,
  not `test-jsonv-2`. A name spelled with a digit after a letter answers only to its
  new canonical form, and `build2` and `build-2` are two names. The tag pages' URLs
  change with the rule.
- **Breaking: `strings\kebabCase`, `snakeCase`, `camelCase` and `pascalCase` break
  words where target names do.** `strings\snakeCase("testJsonv2")` is `test_jsonv2`,
  not `test_jsonv_2`.
- **Breaking: `IPv6Check` and `ipv6Check` now name one target.** Both normalize to
  `ipv6-check`, so a magusfile exporting both fails to load with an error naming both
  spellings; rename one.
