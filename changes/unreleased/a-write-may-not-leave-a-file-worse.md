### Changed

- **A write is refused for a comment only when it leaves the file worse.** The write-time
  comment check used to treat any changed line as new, so one changed word in an old
  over-budget comment made the whole comment the writer's. Now a finding on an added line
  costs nothing unless the file holds more findings of that rule than before, or an
  over-budget comment is longer than it was. A comment is paired across the write by the
  declaration it documents, then by its first line; one that pairs with nothing is new.
  The file before the write is judged only when the write would have been refused, so a
  passing write runs the judge once. A refusal names the rule and both counts
  (`1 before, 2 after, code-comment-budget`), and a grown comment both sizes. A file that
  arrives with no text before it and no reported move is still judged as new, and its
  refusal names `splice\move` as the write that passes. proofread's code-comment budget
  finding now carries the comment's `words` and `lines` in its JSON.
