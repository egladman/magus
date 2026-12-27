### Added

- **A host function can take a Buzz protocol as a parameter.** `std.Arg.Protocol` names one
  of the module's `Protocols`, and the generated declaration types the parameter with it,
  so the checker refuses any other object. Validation refuses a protocol the module does
  not declare, and one on an argument whose Go type is not `any`.
- **A protocol method declares its Go signature.** Each `std.Protocol` method holds a nil
  func value in `Extern`, which its argument and return types are read from. Validation
  refuses a method without one.
