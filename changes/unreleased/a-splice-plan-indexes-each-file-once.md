### Changed

- **A splice plan indexes each file once.** `splice\plan` builds one line index and one
  text copy per file, not one per site and per change. 128 changes to an 8192-line file
  plan in 29ms, down from 69ms, and one change at 2048 sites in 2.7ms, down from 20ms.
  Plans and refusals are unchanged (out427c088f2a36 before, out375fe51b8a96 after).
