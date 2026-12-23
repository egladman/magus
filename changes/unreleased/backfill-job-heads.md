### Fixed

- **magus pins the job heads that ended before it pinned them.** The next command that
  lists jobs, like `magus job ls`, holds each unlanded head under
  `magus/jobs/<id>`, once. A name that already holds other work stays as it is, and the
  head goes under `magus/heads/<head>`. `magus doctor`'s git lines for `job-heads` now
  refuse to move an existing ref.
