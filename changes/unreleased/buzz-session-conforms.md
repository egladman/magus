### Added

- **`Session.Conforms(v, protocol)` asks whether a Buzz value declared conformance to a
  protocol.** `protocol` is the qualified name, `shapes\Drawable`. It reads the object's
  declaration only. An object that shares the protocol's name or methods does not conform,
  nor does a non-object, and a released session answers false. `vm.Value.Conforms` is the
  same test without a session.
