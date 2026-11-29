### Changed

- **Breaking: a digit no longer starts a word in a target, charm, spell or op name.**
  Names split only at separators and case changes, so `e2e` stays `e2e` and
  `test_jsonv2` is `test-jsonv2`, not `test-jsonv-2`. A name spelled with a digit
  after a letter answers only to its new canonical form, and `build2` and `build-2`
  are two names. An acronym keeps a one-letter version marker: `IPv6` is `ipv6`.
- **Breaking: `strings\kebabCase`, `snakeCase`, `camelCase` and `pascalCase` break
  words where target names do.** `strings\snakeCase("testJsonv2")` is `test_jsonv2`,
  not `test_jsonv_2`, and the four keep only ASCII letters and digits.
