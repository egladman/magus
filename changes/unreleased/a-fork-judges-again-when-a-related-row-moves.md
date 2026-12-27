### Fixed

- **`magus job fork` judges again when a related row moves.** It used to refuse with "fork it
  again" and drop the new checkout. It now judges up to three rounds, naming the row and
  round. A problem found refuses the fork. It still refuses when its own row moved.
