### Changed

- **Breaking: a function or method name may not end in `At`, `To`, `From`, `For` or `Of`.**
  `libs/conventions/namewords/refused-words.yaml` lists each word with its reason.
  `namewords` drops its `suffixes` setting. A method is exempt only when an interface
  outside the `module` setting requires its name. `namewords.baseline` in each project's
  `analyzers.yaml` holds today's offenders and only shrinks.
- **`names-say-what-not-where` judges Buzz names against the same table.** It judges each
  `fun`, `extern fun` and object method `buzz\parse` finds, generated Buzz included. A
  name holding an underscore is dispatched by string and is not judged.
