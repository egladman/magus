### Changed

- **Breaking: gopherbuzz matches protocol conformance by the module that declared the
  protocol, as upstream Buzz does.** The checker refuses `object<cats\Named> Cat` where
  `dogs\Named` or the program's own `Named` is expected, and `is`, `as?` and a
  `<dogs\Named>` match arm answer false. Before, the bare name alone matched. A script
  that relied on that names the protocol it means in `object<...>`.
- **A protocol is known at run time as `qualifier\Name`.** The qualifier is its module's
  `namespace`. Without one it is the import path a host registered the module's
  declarations under, with `\` for `/`, and for a file a digest of its source. An entry
  program's protocol keeps its bare name.
- **Two modules that declare one namespace and one protocol name share a protocol, as
  upstream interns them.**
- **The bytecode format is version 24.** A chunk stored by an older build compiles again.
