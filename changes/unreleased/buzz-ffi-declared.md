### Security

- **Breaking: Buzz FFI (`zdef`) is off unless magus.yaml declares `buzz_ffi: true`.** A
  magusfile or `magus buzz` script could call any C function, outside the bindings, the
  guard and the sandbox, and a bad argument killed the process. Undeclared, `zdef` fails
  with BZZ2003 naming the key. Spells and every other Buzz session magus opens keep it
  off. gopherbuzz drops `WithoutFFI` for `WithFFI`: a session has no `zdef` unless its host
  passes it. The `buzz` CLI passes it, as upstream Buzz has `zdef` on.
