### Fixed

- **A magus nested in a sandboxed run no longer warns that it has no bytecode store or
  policy snapshot.** The sandbox withholds the sealing key on purpose, and the parent now
  says so in `MAGUS_STATE_WITHHELD`. A state directory that is unreadable for any other
  reason still warns, as
  [MGS3061](https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3061/) or
  [MGS3063](https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3063/).
