### Changed

- **Breaking: a pine program starts with `pine\run(model, messages: Msg, …)`.** `mount`,
  `Program`, `Effect`, `Request` and every `::<Msg>` are gone. Messages are one enum, and
  `with` holds any value one is about. A `Period` sends one message, `moves`. Work takes one `then`. Elements moved to `import "pine/element"`.
- **Breaking: a pine page must load `pine.js`.** One that starts `pine.wasm` from its own
  script shows an error that says so.
