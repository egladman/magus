### Fixed

- **A generated output with carve-outs is freed across checkouts.** A live row in another checkout no longer holds `internal/interp/bindings/gen/bridge/*.go`, so unrelated jobs stop taking turns regenerating it. Each branch regenerates its own copy and integration regenerates once. A row hand-editing a carved-out file is held as before.
