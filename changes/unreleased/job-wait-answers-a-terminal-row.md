### Fixed

- **`magus job wait` on an ended job answers the verdict it ended under.** It no longer
  grades the diff again, so a job whose checkout was removed after it passed is not held
  to the waiter's tree. A pass exits 0 with a note, and any other end names its state.
