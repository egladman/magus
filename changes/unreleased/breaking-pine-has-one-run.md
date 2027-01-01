### Changed

- **Breaking: a pine program starts with `pine\run(model, messages: Msg, …)`.** `mount`,
  `Program`, `Effect`, `Request` and every `::<Msg>` are gone. Messages are one enum, and
  `with` says what one is about. Work takes one `then`. Elements moved to `import "pine/element"`.
