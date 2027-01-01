### Changed

- **Breaking: a pine program starts with `pine\run(model, messages: Msg, …)`.** `mount`,
  `Program`, `Effect`, `Request` and every `::<Msg>` are gone. Messages are one enum, and
  `with` holds any value one is about. A `Period` sends one message, `moves`. Work takes one `then`. Elements moved to `import "pine/element"`.
