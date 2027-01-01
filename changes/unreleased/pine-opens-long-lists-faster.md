### Changed

- **pine opens a long list faster.** A new part of the page is written in one call,
  as a list of steps that is never read as HTML. An app that serves its own `pine.js` has to
  copy it again with `pine.wasm`.
