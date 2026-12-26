### Changed

- **Breaking: a voice file that can't judge the text fails the run.** A stale or
  unreadable voice file, or one with no reference for the kind judged, exits 2 and names
  the rebuild. It used to switch the voice rules off, so a commit-message voice passed
  every pull request description. With no default file at all, stderr says so.
- **`proofread voice build` names every voice kind.** Its summary says which kinds it
  built from how many texts, which it kept, and which had no texts, with the command that
  builds them. A build keeps the kinds the file already holds, so commit messages and pull
  request text can come from separate runs.
