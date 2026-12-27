### Added

- **`Session.Conforms(v, protocol)` asks whether a Buzz value declared conformance to a
  protocol.** `protocol` is the qualified name, `shapes\Drawable`. It reads the object's
  declaration only. An object that shares the protocol's name or methods does not conform,
  nor does a non-object, and a released session answers false. `vm.Value.Conforms` is the
  same test without a session.

### Changed

- **Breaking: gopherbuzz matches protocol conformance by the module that declared the
  protocol, as upstream Buzz does.** Two modules may each declare a `Named`, and
  `object<cats\Named> Cat` conforms to that one alone. The checker refuses it where
  `dogs\Named` or the program's own `Named` is expected, and `is`, `as?` and a
  `<dogs\Named>` match arm answer false. Before, a protocol of the same bare name in any
  module matched. A script that relied on that names the protocol it means in `object<...>`.
- **A protocol is known at run time as `qualifier\Name`.** The qualifier is its module's
  `namespace`. Without one it is the import path a host registered the module's
  declarations under, with `\` for `/`, and for a file a digest of its source. An entry
  program's protocol keeps its bare name. Two modules that declare one namespace and one
  protocol name share a protocol, as upstream interns them.
- **The bytecode format is version 24.** A chunk stored by an older build compiles again.

### Fixed

- **An object read back from the bytecode store keeps its declared conformance.** The
  chunk codec dropped the `object<P>` list, so `is P` and `as? P` answered false for an
  object of a module loaded from the store.
