### Fixed

- **A worker mid-rebase is judged as the branch it is rebasing.** A paused rebase leaves HEAD detached, which refused `git rebase --continue`, `--abort`, `--skip` and a commit as "no branch checked out". lease-vcs now reads the branch from `rebase-merge/head-name` or `rebase-apply/head-name`. A refusal naming a lease checkout that no longer exists says it was removed and names the `job exec` line that rebinds it.
