### Changed

- **Breaking: a voice file that can't judge the text now fails the run.** A voice file
  from an earlier proofread, one that doesn't read, or one with no reference for the kind
  judged exits 2 and names the command that rebuilds it. Before, proofread printed a
  notice and judged with the voice rules off, so a commit-message-only voice passed every
  pull request description. With `--voice default` and no file at all, the text is still
  judged with no voice and stderr says so.
- **`proofread voice build` names every voice kind.** Its summary says which kinds it
  built and from how many texts of each, which it kept from the file, and which had no
  texts, with the command that builds them. A build keeps the kinds the file already
  holds, so commit messages and pull request text can come from separate runs.
