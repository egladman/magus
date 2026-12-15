### Changed

- **Merging the base no longer makes a job rerun its tests.** `magus job wait` asks for
  a derived check only when the job changed a source in that check's project. Files a
  clean merge of the base brought in do not count. An edit made inside the merge does, and
  a check the job's author declared is still owed.
