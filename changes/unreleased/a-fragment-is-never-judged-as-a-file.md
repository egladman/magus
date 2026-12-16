### Fixed

- **An edit the guard cannot place is not judged as if it were the file.** When an edit's old
  text is not in the file, or the file is not on disk, or a moved file's source cannot be read,
  the write-time comment check says it did not run and why, where before it graded the edit's
  fragment alone and could refuse a doc comment as sitting inside a body.
