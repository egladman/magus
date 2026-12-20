### Security

- **Breaking: Buzz FFI requires `buzz_ffi: true` in `magus.yaml`.** Undeclared `zdef` calls fail with BZZ2003. Native calls bypass sandbox checks and can crash the process. Only magusfiles and `magus buzz` can opt in. Spells keep FFI off. GopherBuzz replaces `WithoutFFI` with `WithFFI`, which the standalone Buzz CLI enables.
