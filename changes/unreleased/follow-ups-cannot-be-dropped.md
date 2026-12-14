### Changed

- **A failed run leaves a follow-up.** `job exit` refuses a result that cites a failed run
  and files no `follow_ups`, naming the ref. The result shape prints `follow_ups` beside
  `unresolved_risks`, and the docs say which list is which. A follow-up dismissed with only
  a reason now shows in the session brief.
