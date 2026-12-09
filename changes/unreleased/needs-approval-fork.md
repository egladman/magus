### Changed

- **`magus job fork` refuses a check its worker could never run because it needs approval.** A `--check`, or a postcondition's check, naming a `needs_approval` target is refused with the declared reason, and the refusal asks for a check a worker may run, not a target that only compiles. Postcondition checks are graded against the guard like the row's own.
