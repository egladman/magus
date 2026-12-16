### Fixed

- **buzzgen keeps Go's HTTP client semantics.** `http.Get`, `http.DefaultClient` and
  `http.Client{}` lower to a request with `noTimeout`, not one that fails after 30
  seconds. `resp.Header` lowers to every value of each header under its canonical name,
  and `Header.Get`, `Set` and `Del` canonicalize the key as Go does, in place of
  upper-casing it.
