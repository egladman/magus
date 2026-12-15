### Changed

- **`reply-blocks` refuses a handed shell script.** A block that runs a shell script file,
  or holds several commands, is refused and names `magus buzz <script> [-- args]`. This
  repository's policy also refuses new `.sh` writes and names its scripts for gh calls the
  guard cannot classify. A gh api GET of a job log is a read.
