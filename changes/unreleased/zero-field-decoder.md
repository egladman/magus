### Fixed

- **A struct with no exported fields now decodes.** The boundary decoder generator emitted an unused variable for such a struct, which did not compile. It now reads the value through the type's own `UnmarshalJSON` and refuses a type with none.
