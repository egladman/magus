# Babysit pull requests

Babysit this repository's open pull requests. Follow the babysit-pull-requests skill.

The host's pull request monitor wakes this session on an event: a CI failure, a merge conflict or a review comment. Nothing wakes it on a timer, and it never polls.

On each event:

1. Run `./magus buzz hack/ci/pull-requests.buzz -- status`, then `-- apply`.
2. For each `{pr,row,tier,checkout}` line `apply` printed, spawn one worker on that row at its tier. Then run `./magus job wait <row>`.
3. When a row passes, push its commit from its checkout: `git -C <checkout> push origin HEAD:<head>`.
4. Never run a `merge` command. Hand each one, and every `for_person` line, to the person.

Stop when every record reads `merged`.
