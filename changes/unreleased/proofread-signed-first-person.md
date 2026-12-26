### Changed

- **Breaking: a pull request, commit or review can say "I" now.** `tense` only flags
  "will". Its "I fixed" half is `change-actor`, which runs on pages and never on signed
  text. Descriptions, issues and reviews share one voice, so rebuild yours with
  `proofread voice build`; a voice file that no longer reads is a notice, not an error.
- **`bare-date`, a new proofread house rule.** I kept dating decisions to conversations
  nobody else saw ("On 12-23 I ruled it out"), so this flags a date in signed text unless
  the run, issue or record that holds it sits beside it. It's off by default; this
  repository denies it.
