### Added

- **`http\Options` takes `noTimeout`.** A request with `noTimeout = true` has no overall
  bound, as a Go `http.Client` with no `Timeout` has none. Leaving `timeoutSeconds` at
  zero still means the 30 second default, and setting `noTimeout` beside a positive
  `timeoutSeconds` is an error.
- **`http\Response` carries `headerValues`.** It maps each header name to every value
  the response sent, in order, so a repeated header such as `Set-Cookie` keeps them all.
  Its keys, like those of `headers`, are names as Go canonicalizes them
  (`Content-Type`). `headers` still holds each name's first value.

### Fixed

- **buzzgen keeps Go's HTTP client semantics.** `http.Get`, `http.DefaultClient` and
  `http.Client{}` lower to a request with `noTimeout`, not one that fails after 30
  seconds. `resp.Header` lowers to every value of each header under its canonical name,
  and `Header.Get`, `Set` and `Del` canonicalize the key as Go does, in place of
  upper-casing it.
