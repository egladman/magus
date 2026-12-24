### Changed

- **Breaking: a function or method name may not end in `At`, `To`, `From`, `For` or `Of`.**
  `libs/conventions/namewords/refused-words.yaml` lists each word with its reason, and
  `namewords` embeds it; its `suffixes` setting is removed, and a configuration that sets
  it fails to load. `namewords` adds `At` and a `module` setting: a method is exempt only
  when an interface outside that module requires its name. Each project's
  `analyzers.yaml` holds today's offenders under `namewords.baseline`, and a row that no
  longer offends fails.

### Added

- **`names-say-what-not-where` judges Buzz names.** It reads the same table and judges
  each `fun`, `extern fun` and object method `buzz\parse` finds, generated Buzz
  included. A name holding an underscore is dispatched by string and is not judged.
