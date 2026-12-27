### Added

- **A session files a question from plain text and reads the answer back.**
  `magus session notify --outcome waiting` now opens a request from plain text and prints
  its id, keyed on the caller's job, else on the checkout, which it says.
  `magus session attention --all` lists answered requests with the reason each was
  disposed with.
