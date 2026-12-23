### Fixed

- **An unread file's commands name its reader, even one that writes outputs.**
  `workspace().unverified` left out a test target that writes a coverage report,
  so a push was refused with no command that could clear it. Such a target is now
  named, after those that write nothing.
