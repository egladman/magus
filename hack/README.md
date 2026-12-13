# hack/

Buzz scripts for working on this repository, one directory per caller. Run a script
with `magus buzz`, passing its flags after `--`:

```sh
magus buzz hack/dev/<script>.buzz -- --help
```

| directory | holds | who calls it |
| --- | --- | --- |
| `dev/` | scripts for working in a checkout | a person or an agent |
| `remote/` | prefixes that run a command somewhere else | a person or an agent |
| `bench/` | measurements of magus itself | a person comparing two builds |
| `ci/` | workflow steps, and the scripts that act on pull requests and the repository | CI, the merge queue, a maintainer |
| `../magusfiles/` | modules for build, quality and release targets | the root magusfile |
| `lib/` | modules a script's `main` imports and no magusfile, hook or target may | the scripts in `dev/`, `remote/` and `bench/` |
| `lint/` | this repository's file linter: `run.buzz` and one file per rule | the root `conventions` target |
| `policy/` | this repository's guard rules | `magus guard`, through the root magusfile |
| `docs/` | the committed screenshots' capture | a person refreshing them |
| `retro/` | retros built from the audit records and the graph: `trace.buzz`, `tests.buzz`, `denials.buzz` | a person or an agent starting a retro, judging tests or reviewing denial text |
| `testdata/`, `testdata-upstream/` | the fixtures the scripts' tests read | the tests |

A script's name starts with what running it does. `ls`, `show`, `count`, `diff`,
`summarize` and `example` only read. `render` only prints. `time` runs what it names and
reports how long, writing nothing in the tree. `check` replays calls through what the
workspace wires and reports what was not refused, writing nothing in the tree. `rename`, `split`, `mark`, `prune`,
`merge` and `resolve` print a plan and write only with `--apply`. `bootstrap` prepares the checkout it
runs in, writing there and to its job's row only. `issue` records a decision only the person
makes, at once, and the guard denies it to agents. `on-<where>` runs the command after it
somewhere else. The first line a
script prints says what it did, and the first line of `--help` says what it costs.
`hack/lint/hack-scripts-start-with-a-verb.buzz` holds every script to that and this file
to listing each one; `hack/lint/magusfile-modules-have-no-main.buzz` keeps modules and
scripts in their directories; `hack/lint/hack-scripts-parse-argv-with-flags.buzz` has every
script read its argv with `flags\parse`.

Each script's work is an exported, typed function that `main` only calls, so the
scripts are also reference to copy: read one before reaching for python, sed or jq.

## By task

Find the script by what you are doing; each row's flags are in its row under `dev/`.

| you want to | run |
| --- | --- |
| babysit open pull requests to main: action, ready, refresh, gate, land | `hack/ci/pull-requests.buzz`, then `hack/dev/bootstrap-verification.buzz`, `hack/dev/rebase-branches-onto-base.buzz` or `hack/dev/merge-base-into-branches.buzz`, `./magus affected ci`, `hack/dev/land-commits.buzz` (the `babysit-pull-requests` skill) |
| ready a checkout to verify: `./magus` at HEAD, pools, stale skill installs, graph, symbol digest | `hack/dev/bootstrap-verification.buzz` |
| run the gate and see what failed | `hack/dev/bootstrap-verification.buzz`, then `./magus affected ci`; bound it with `./magus job exec --timeout <duration> -- ./magus affected ci` |
| read a failed Go test run as `file:line: message` | `hack/dev/ls-test-failures.buzz` |
| free disk, clear finished worktrees, or trim spell caches | `hack/dev/reclaim-disk-space.buzz`; the prompt hook, `magus job fork` and `magus run` start one bounded reclaim on their own |
| find work no branch names, and keep it on a branch | `hack/dev/reclaim-lost-work.buzz` |
| see every worktree, its uncommitted files and unpushed commits | `hack/dev/ls-worktrees.buzz` |
| see uncommitted files by owning project | `hack/dev/ls-uncommitted.buzz` |
| merge job branches or a split stack | `hack/dev/merge-job-branches.buzz` |
| open a pull request from commits, with CI's hygiene checks run first | `hack/dev/land-commits.buzz` |
| bring branches up to date by merging the base into each (independent by default, `--stack` chains them) | `hack/dev/merge-base-into-branches.buzz` |
| recover a pull request whose base pull request squash-merged | `hack/dev/rebase-branches-onto-base.buzz` |
| split the working change into stacked branches | `hack/dev/split-into-branches.buzz` |
| settle a file's merge conflict hunks | `hack/dev/resolve-conflicts.buzz` |
| learn the `splice` module: create, replace, remove, template, plan, diff, apply | `std/examples/splice/*.buzz`, one fragment per built method; `scaffold-a-command-from-a-template-and-register-it.buzz` is a whole pattern with `test` blocks (`./magus buzz -t --embedded <file>`) |
| build `./magus` in a checkout, seed its symbol index from the checkout that placed it, or restart the daemon on it | `hack/dev/bootstrap-checkout.buzz` |
| rebuild ./magus in a checkout your row moved | hack/dev/bootstrap-checkout.buzz |
| set up a job's worktree | `hack/dev/bootstrap-worktree.buzz` |
| install the wired harnesses' skills and config | `hack/dev/bootstrap-harnesses.buzz` |
| rename a symbol everywhere | `hack/dev/rename-symbol.buzz` |
| read a worker's brief, or a session's cost, transcript or diagram | `hack/dev/show-job.buzz`, `hack/dev/summarize-root-cost.buzz`, `hack/dev/summarize-transcript.buzz`, `hack/dev/show-session-diagram.buzz` |
| resume a session that hit a limit or crashed | `hack/dev/show-interrupted-session.buzz` |
| see what the guard refused, and mark the verdicts | `hack/dev/count-refusals.buzz`, `hack/dev/show-feedback.buzz`, `hack/dev/mark-feedback.buzz`, `hack/dev/count-feedback.buzz` |
| check the hooks still block what they should | `hack/dev/check-guard-blocks.buzz` |
| judge whether a word or type reused across packages has meanings that meet: whether A reaches B, B reaches A, and which packages import both | `hack/dev/show-import-meet.buzz -- [-o text\|json] <package> <package>...` |
| see which processes the OS killed under memory pressure | `hack/dev/show-memory-kills.buzz` |
| start a retro: trace a commit, trail record, job, or path and time back through the guard trail and job store, with each line's record and every link no record holds | `hack/retro/trace.buzz -- (--commit <rev> \| --record <ref> \| --job <id> \| --path <file> --at <time>) --trail <checkout>` |
| see which tests reach a symbol, file or package by directed calls, their layer signals, the statements the coverage profile says never ran, and a worklist to judge through magus-test-design | `hack/retro/tests.buzz -- (--symbol <name>... \| --file <path> \| --package <dir>) [--profile <coverage profile>]` |
| check that each guard denial's say, why and fix sit in their fields: mechanical faults by kind, and a worklist to judge through magus-local-development | `hack/retro/denials.buzz -- [--trail <checkout>]... [--since <duration>] [--per-rule <n>] [--limit <n>] [--jsonl]` |
| review a change with its callers, callees and tests | `hack/dev/show-review-context.buzz` |
| read a dependency's docs and its source at the locked version | `hack/dev/show-dependency.buzz` |
| compare two trees | `hack/dev/diff-dirs.buzz` |

## dev/

| script | effect | cost |
| --- | --- | --- |
| `magus buzz hack/dev/rename-symbol.buzz -- --symbol <name> --to <new> [--apply]` | renames a code symbol at every occurrence the index verifies; dry run by default | needs the code index |
| `magus buzz --embedded hack/dev/issue-release.buzz -- [--module <key>]... [--bump <key>=<patch\|minor\|major>]... [--yes]` | asks which modules to release and by how much, shows the `release` target's dry-run checks as a table, asks once, then runs `release:cd`; every choice is a flag and a missing one fails naming it; `--embedded` is for the imported `releases` module; tags locally and never pushes | one dry run, which builds the release commit in a scratch clone |
| `magus buzz hack/dev/issue-rebuild-advisory.buzz -- [--revision <rev>] [--reason "<why>"]` | drafts the advisory that tells every agent session to bring its checkout onto a revision and rebuild `./magus`, and prints the `magus session advise` line, with `--expect` on the bootstrap command, for a person to run at their own terminal; the revision defaults to the local `origin/main` and is never fetched; refuses a reason that would not fit the message limit; posts nothing, since advise needs the terminal a nested magus never has | one commit lookup |
| `magus buzz hack/dev/rename-gate-to-verification.buzz -- [--apply]` | renames the decided gate words to their verification names wherever `magus refs --text` finds them, skipping generated files, history fixtures, frozen schemas and the retired URLs, and rewraps a comment the rename pushes past 80 columns; dry run by default, and a second run changes nothing | one `magus refs --text` per word and one write per changed file |
| `magus buzz hack/dev/rename-goal-to-postcondition.buzz -- [--apply]` | renames the job's goal, and the proto's `CompletionGate`, to postcondition wherever `magus refs --text` finds them, skipping generated files, release notes, the ADRs, the training sets and the files and phrases that use goal as plain English; dry run by default, and a second run changes nothing | one `magus refs --text` per word and one write per changed file |
| `magus buzz hack/dev/split-into-branches.buzz -- [--by project\|symbols] [--base <rev>] [--prefix <branch>] [--budget <lines>] [-o json] [--apply]` | splits the working change into stacked branches, one per owning project or packed by changed declaration; dry run by default, never pushes | grows with tree size; `--by symbols` also reads the symbol index once per changed symbol |
| `magus buzz hack/dev/merge-job-branches.buzz -- (--jobs <id,...> \| --branches <name,...> \| --stack <file\|->) [--base <rev>] [--into <branch>] [-o json] [--apply] [--verify]` | merges job branches, named branches or a split-into-branches stack in a temporary worktree, settling generated files by regenerating; dry run by default, never pushes | a temporary worktree and one merge per branch; `--apply` also regenerates once, `--verify` runs every merged job's checks |
| `magus buzz hack/dev/reclaim-disk-space.buzz -- [--keep-recent <duration>] [--base <rev>] [--caches] [--keep-within <hours>] [-o json] [--apply]` | plans which git worktrees and agent branches can go, largest first, with every reason a kept one stays, and with `--caches` trims each cache to the budget its spell declares, keeping files inside `--keep-within` (24h); dry run by default; at a terminal, with something removable and no `--apply`, it prints the plan and asks once before removing | a git status and rev-list per worktree, one lsof, and a du per removable worktree |
| `magus buzz hack/dev/reclaim-lost-work.buzz -- [<item>]` | lists work no branch names (stashes, preserved checkpoints, checkouts whose directory is gone); with an item id, keeps it on a `recover/` branch; only creates branches, so a second run changes nothing; at a terminal with no id it asks which restorable item to keep | a few git reads, plus one status read per worktree |
| `magus buzz hack/dev/prune-changelog-fragments.buzz -- [-o json] [--apply]` | plans which unreleased changelog fragments are superseded, obsolete or duplicate from the history of the lines their commits wrote; dry run by default | a git blame per changed path, then a nested magus diff of about 13s per duplicate candidate |
| `magus buzz hack/dev/prune-comment-baseline.buzz -- [--apply]` | lowers each proofread baseline count in a project's `analyzers.yaml` to what its file holds now, dropping a rule at zero and a row with none left, keeping the file's comments and flow style; never raises a count, which only a person does; dry run by default | one proofread run per project with a baseline |
| `magus buzz hack/dev/resolve-conflicts.buzz -- --file <path> [--take <n\|all>=ours\|theirs\|both\|base]... [--text <n>=<file>]... [--apply]` | lists a file's merge conflict hunks, or resolves the chosen ones and prints the diff; refuses an empty result or stray markers, writes through a same-directory rename, and only with `--apply`; at a terminal it asks for a missing `--file` (among the unmerged files) and a side per hunk when no `--take` or `--text` is given, then shows the diff and asks before writing | none; reads and writes one file |
| `magus buzz hack/dev/land-commits.buzz -- --branch <name> --from <sha,...\|ref> --title <text> --body-file <file> [--dry-run]` | refuses a branch name taken locally or on origin, switches to it from a fresh origin/main, cherry-picks the commits, makes the checkout ready to verify, runs the pr-title, pr-description, pr-changelog and pr-decisions targets, then pushes and runs `gh pr create`; stops at the first failed step, never enables auto-merge; `--dry-run` prints the steps; at a terminal it asks which commits when `--from` is left off and confirms once before the push and pull request | a fetch, four targets, a push |
| `magus buzz hack/dev/merge-base-into-branches.buzz -- --branches <a,b,c> [--base <ref>] [--stack] [--push] [--dry-run]` | per branch in order: switches to it here (or, when another worktree has it checked out, works in that worktree), makes it ready to verify, runs `magus vcs resolve --against` `--base` (default origin/main), commits the merge and pushes only with `--push`. The branches are independent by default, each merging the base; `--stack` makes each merge the branch before it instead. Works on local branches origin lacks. Stops at the first source conflict and lists the files; a rerun commits a settled merge left in progress. Refuses a tree holding tracked changes, naming it; untracked files do not count, and git itself refuses a merge that would overwrite one. Every failed git call prints its stderr. At a terminal it asks for a missing `--branches`, whether they are a `--stack`, and whether to `--push`; with no terminal a missing `--branches` is an error naming it | one merge and one regeneration per branch, and a push each with `--push` |
| `magus buzz hack/dev/rebase-branches-onto-base.buzz -- --branches <a,b,c> [--base <ref>] [--push] [--dry-run] [--verify-only]` | for branches still carrying a squash-merged pull request's commits: finds the newest merged head the first branch carries (a branch origin lacks is read from its local ref, left out of the fetch and pushed new with `-u`) (`gh pr list --state merged`), forks a `job fork --checkout` row, and per branch runs `git rebase --onto` the base (the first) or the rebased branch below, takes the replayed side of a generated conflict, makes the checkout ready to verify, runs `magus affected ci` with the checkout's own `./magus` and the local bounded repair for declared writers, commits declared outputs on success and, only with `--push`, pushes with `--force-with-lease` and ends the job; without it the branches are rebased in the checkout, the push each would run is printed, and the checkout and job are kept; stops at the first source conflict, aborts the rebase and lists the files; `--dry-run` prints the gate command and repair mode. `--verify-only` adds `--no-default-charms` and stops if verification leaves changes. A failed gate or changes outside declared outputs leave the branch in its checkout for review. At a terminal it asks for a missing `--branches` and whether to `--push` | a fetch, a gh query, then a rebase and the gate per branch, and a push each with `--push` |
| `magus buzz hack/dev/example-typed-results.buzz -- [--file <path>] [--query <terms>] [--symbol <name>]` | read-only: typed Buzz examples for reading and projecting magus results without reparsing `-o json` | needs the code index |
| `magus buzz hack/dev/ls-uncommitted.buzz` | read-only: uncommitted files by owning project and declared role | grows with tree size |
| `magus buzz hack/dev/ls-worktrees.buzz -- [--dirty \| --unaccounted]` | read-only: every worktree with its uncommitted files, unpushed commits and job; `--dirty` lists only the worktrees with something to lose, `--unaccounted` lists instead what the work ledger says nothing accounts for | grows with the number of worktrees |
| `magus buzz hack/dev/ls-test-failures.buzz -- [--ref <output-ref>]` | read-only: a failed Go test run as `file:line: message` lines | none |
| `magus buzz hack/dev/show-interrupted-session.buzz -- [--host <host>] [--session <id>]` | read-only: a session that hit a usage limit or crashed, its checkout's state, and the commands that carry its work here | none |
| `magus buzz hack/dev/show-memory-kills.buzz -- [--since <duration\|timestamp>] [--until <timestamp>] [--name <substring>] [--all]` | read-only: the processes the OS killed or suspended under memory pressure in a window, and the swap state around them | none; reads the OS log |
| `magus buzz hack/dev/count-symbols.buzz -- [--project <path>] [--kind <kind>]` | read-only: a project's code symbols by kind and by the first word of their names | needs the code index |
| `magus buzz hack/dev/count-refusals.buzz` | read-only: this checkout's recurring guard refusals by rule | none |
| `magus buzz hack/dev/check-guard-blocks.buzz` | writes nothing in the tree: replays a canonical set of tool calls through the hooks each host `magus describe harness` names (claude-code, codex, cursor) wires here, in that host's own event and reply format, and reports per host every call the guard answered weaker than expected; every case runs, a host with nothing wired is a row, and it exits non-zero at the end on any weak row | one hook process per call per host, about a second each |
| `magus buzz hack/dev/show-feedback.buzz -- [--session <id>] [--since <duration\|RFC3339>] [--until <RFC3339>] [--page <n>] [-o json]` | read-only: one session's guard feedback, ten labeled rows a page: refused, advised, unguarded command shapes, served nexts not taken; each page ends with the command for the next | every checkout's trail that changed in the window |
| `magus buzz hack/dev/update-magus-module-calls.buzz -- [--dry-run] [path...]` | rewrites each call of a flat magus member or a deleted namespace onto the root constructors; a file changed since HEAD takes only the rules a rewrite cannot match again, so a second run changes nothing | reads every tracked .buzz, .md and Go file once |
| `magus buzz hack/dev/mark-feedback.buzz -- --verdict should-deny\|should-advise\|wrong-deny\|fine [--note <text>] [--session <id>] [--since ...] [--until ...] [--apply] <label\|id>...` | records a verdict on feedback rows under their stable ids in the per-repository store; dry run by default | as show-feedback |
| `magus buzz hack/dev/count-feedback.buzz -- [--since <duration>] [-o json]` | read-only: every mark across sessions folded into a ranked guard backlog | none |
| `magus buzz hack/dev/show-session-diagram.buzz -- [--session <id>] [--since ...] [--all] [-o svg] [--theme light\|dark] [--console <base>]` | read-only: a session's job hierarchy as a summary and the console link that explores it; `-o svg` prints the figure for you to redirect | every checkout's trail that changed in the window, and the job store |
| `magus buzz hack/dev/bootstrap-worktree.buzz -- (--job <id> [--from <checkout> \| --build-from <checkout> \| --into <dir>] \| --check --from <checkout>)` | places the orchestrator's ./magus (builds one only under `--build-from`), builds the graph, then takes the job's lease; refuses unless the row names this worktree and its checkpoint. `--from` (default: the main checkout) names the checkout whose ./magus it copies, only when no Go build input differs from the commit that binary was built at; otherwise it refuses and prints the one build to run in the root. `--build-from` runs `<checkout>/magus --root <checkout> run go-build .` first and is refused under a job lease, except to the holder of a live integration row building in that row's own checkout. Gotcha: refusing the integrator's build routes every rebuild through the root's context, so keep that exception. When the job's holder already holds its lease, a run that placed ./magus prints the lease state on stderr and exits 0; any other failure exits non-zero. Gotcha: a success that exits 1 teaches people to ignore the script's exit status. `--into <dir>` runs from the root on the root's binary and never runs `<dir>`'s stale ./magus: a plain `go build` stamps the tree, a stamped relink is placed as `<dir>/magus`, and the row is pinned; for a checkout whose contract moved. `--check` prints that verdict and writes nothing | a graph build; seconds for the copy |
| `magus buzz hack/dev/bootstrap-verification.buzz -- [-C <dir>] [--restart]` | readies the checkout to gate and prints what it did: builds ./magus only when its version is not HEAD, runs `./magus server stop --pools`, removes each untracked skill install under `.claude/skills`, `.agents/skills` or `.opencode/skills` that `magus agent install` stamped (never a tracked file), then `./magus graph build` and `./magus run symbol-digest-generate .`; idempotent. rebase-branches-onto-base, merge-base-into-branches and land-commits run it before they gate. | a Go compile of magus when ./magus is stale, a graph build |
| `magus buzz hack/dev/bootstrap-checkout.buzz -- [-C <dir>] [--restart \| --force]` | builds ./magus in a job's checkout at the checkout's own revision, for a fork made at a checkpoint no built binary matches: runs `GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus run go-build --no-cache .` there and checks that `<dir>/magus version` names its HEAD; refuses a checkout holding uncommitted changes. It builds in the current checkout or `-C <dir>`, and keeps a ./magus already at HEAD unless `--force`. `--restart` stops and starts the daemon with the new binary and checks `version` names HEAD. It runs `mise trust <dir>/mise.toml` first when that file exists and mise is on PATH The guard lets the root and the job holding that checkout run it | two Go compiles of magus |
| `magus buzz hack/dev/bootstrap-harnesses.buzz -- [--id <harness>]` | installs the wired harnesses' skills, then merges each one's host config as `magus describe harness` plans it (content written whole, a fragment deep-merged or written new); prints a line per file changed or `no change`; refuses, naming the files, while `spells/harness/`, `docs/guides/integrations/agents/` or `hack/policy/` differ from HEAD | one skill install and a plan read per harness |
| `magus buzz hack/dev/issue-mandate.buzz -- issue --until HH:MM --tolerance <tier> --rows a,b \| revoke \| report` | run by the person, never an agent (ADR 0019): `issue` appends a mandate for the named rows until the end time, refusing a tolerance above the policy's ceiling or one already in force; `revoke` ends it; `report` is read-only and lists the rows held for review with their proven tier, integrated and left, the attention entries, and the person-only steps | one job-store read; `report` also assesses each held row's change |
| `magus buzz hack/dev/show-job.buzz -- --job <id> [--result]` | read-only: a job's spec for its worker, or with `--result` the result its holder filed, rendered as markdown from the typed record, never stored | two job-store reads |
| `magus buzz hack/dev/summarize-transcript.buzz -- [--match <pattern>] <file>...` | read-only: a session transcript's calls per tool, refusals by rule, retries, followed suggestions and tokens | grows with transcript size |
| `magus buzz hack/dev/summarize-root-cost.buzz -- [--all]` | read-only: the cost section of `magus session show` rolled up across the sessions this checkout loaded, each total saying how many sessions measured it | none |
| `magus buzz hack/dev/diff-dirs.buzz -- --a <dir> --b <dir> [--unified]` | read-only: two trees compared file by file, declared outputs left out | grows with tree size |
| `magus buzz hack/dev/show-review-context.buzz -- [--rev <base>...<head> \| --patch <file\|-> \| --from <diff.json\|->] [--baseline <graph.json>] [--budget <n>] [--lens architecture\|code\|all] [-o json]` | read-only: a change's per-symbol review context (callers, callees, tests, the path to the API, cited diagnostics) and what it does to projects, dependencies and vocabulary | needs the code index; about six graph reads per carded symbol |
| `magus buzz hack/dev/show-dependency.buzz -- --package <name> [--manager gomod\|npm] [--fetch]` | read-only in the tree: a package's docs ranked, and its local source directory at the version the lock pins, with the integrity check against `go.sum` or `pnpm-lock.yaml`. `--fetch` downloads an absent source into the module cache or this script's state directory and refuses one the lock does not match. Never builds, runs or indexes it | one graph read and a go env; `--fetch` downloads one module or tarball |
| `magus buzz hack/dev/host-schemas.buzz -- verify \| fetch` | named before the verb rule: `verify` reports the vendored agent-host schemas that moved upstream, `fetch` rewrites them | network |

A pull request's patch reads the same way: `gh pr diff <n> | magus buzz hack/dev/show-review-context.buzz -- --patch -`.

## remote/

The command after `--` runs there. Its stdout, stderr and exit code are its own. These two
read their options by hand rather than through the `flags` module: the options come
first and the first word that is not one starts the command, verbatim, which ADRs 0003
and 0004 pin and `flags` cannot express.

| script | runs the command | cost |
| --- | --- | --- |
| `magus buzz hack/remote/on-actions.buzz -- <command>` | on a GitHub Actions runner: proves something on Linux without a pull request | network; pushes a scratch branch and spends CI minutes |
| `magus buzz hack/remote/on-linux.buzz -- <command>` | in a local Linux container, through Podman | a local container, plus an image pull the first time |

## bench/

| script | measures | cost |
| --- | --- | --- |
| `magus buzz hack/bench/time-startup.buzz -- [--binary <path>] [--cases <name,...>] [--count <n>] [--runs <n>]` | cold starts of a release magus against a fresh workspace, as benchstat input | one Go build, then cases x count x runs processes |

## ci/

For GitHub CI failures, select the pull request's current head with `--commit`
or its run with `--run` in `show-failures.buzz`, then pipe its records to
`magus query output --stdin`. PR status summaries and raw job logs do not
isolate the captured output for each failed target. A run without retained
failure artifacts is reported as such; read its raw job logs with
`gh run view <run-id> --log-failed` to diagnose setup failures and jobs or workflows
without target artifacts. Missing artifacts do not mean a passing run.

On a terminal each script here asks for what its flags left out (a run, a pull request,
an issue, a repository, a subcommand) and confirms once before an outward step (`--yes` answers it); a
workflow has no terminal and passes every argument as a flag, so nothing asks there.

| script | does | cost |
| --- | --- | --- |
| `hack/ci/merge-queue.buzz` | the merge queue's workflow steps, one subcommand each | network |
| `magus buzz hack/ci/pull-requests.buzz -- status \| apply \| dashboard` | named before the verb rule: each open pull request's state and the action it needs; `apply` queues and reruns; `queue-apply.yaml` renders `dashboard` into its run summary | network |
| `magus buzz hack/ci/show-failures.buzz -- [--commit <rev>] [--run <id>] \| magus query output --stdin` | read-only: writes the output records of a commit's failed CI targets, from the run's `magus-logs-*` artifacts, to stdout for `magus query output --stdin` to print; exits 3 when the commit has no CI run | network |
| `magus buzz hack/ci/labels.buzz -- [--repo <owner/name>]` | named before the verb rule: prints the `gh label` commands for this repository's label taxonomy | none |

`ci/completion-checks/` holds the shell scripts the root `completion-test` target runs in
each shell's official image.

## Imported modules

Build targets, scripts and guard policies import these modules.

| module | holds |
| --- | --- |
| `hack/policy/model-tiers.buzz` | the model IDs each harness selects for a job tier |
| `magusfiles/quality/advisories.buzz` | advisory scanning that fails only on findings you can act on today |
| `magusfiles/quality/badges.buzz` | the coverage badge SVG, in the GitHub Actions badge's palette |
| `hack/dev/modules/bootstrap-slow-steps_test.buzz` | that bootstrap-checkout names every step past its bound and still finishes, checked by `buzz-test` |
| `hack/dev/modules/bootstrap-timing.buzz` | the warm-cache bound of each bootstrap step and the line a slow one prints; it reports, never refuses |
| `magusfiles/quality/buzz-coverage.buzz` | the `magus buzz -t` runs `buzz-test` makes, one per module, and the LCOV tracefile their fragments join into |
| `hack/dev/modules/branch-stack.buzz` | the typed BranchStack record split-into-branches emits and merge-job-branches reads, with its strict reader, writer and layer ordering |
| `magusfiles/release/blockers.buzz` | the questions a release answers before a tag burns its version: development-only shims and draft decision records |
| `magusfiles/release/changelog.buzz` | the changelog fragments' one grammar and renderer |
| `magusfiles/release/commits.buzz` | the conventional-commit rule the pull request title check and the commit hook share |
| `magusfiles/quality/conformance-ceiling.buzz` | the conformance ceiling policy: which metrics a changed file may not hold more violations of than it held at the base revision |
| `magusfiles/quality/coverage.buzz` | the Go coverage profile filtered to hand-written code, and the static statement count the published figure divides by |
| `magusfiles/quality/coverage_test.buzz` | the coverage module's profile path for a full or narrowed run, checked by `buzz-test` |
| `hack/ci/modules/deviations.buzz` | a gate's ledger of the findings a person permitted |
| `magusfiles/quality/drift.buzz` | drift measured by content, for every generated-file gate |
| `magusfiles/build/harness.buzz` | which committed host config files lack what their wired harness spell renders, and the merge command for each |
| `magusfiles/build/image.buzz` | magus's own container images: the static and dynamic variants, their pinned distroless bases, and the OCI layout image-build assembles |
| `magusfiles/build/image_test.buzz` | the image variants' platforms, tags and layout, checked by `buzz-test` without docker |
| `magusfiles/build/index.buzz` | each project's MAGUS.md routing index, which the root index links |
| `magusfiles/build/slots.buzz` | the workspace slot policy the root magusfile declares, in a module that imports no host module |
| `hack/dev/modules/load-contract.buzz` | which changed paths a magus built before a merge needs to load the merged tree, and why a merged guard policy does not load |
| `hack/dev/modules/mockassert.buzz` | the compile-time assertions that each published mock still satisfies its interface, derived from `.mockery.yaml` |
| `hack/dev/modules/recompose.buzz` | the rewrite of a merged stack into one commit per job branch above the pushed floor, with the merged tree kept byte for byte |
| `hack/ci/modules/regressions.buzz` | which merged pull request turned a check on main red and which open one fixes it; pure logic over the board's gh reads |
| `magusfiles/release/releases.buzz` | which modules version independently, the versions each may move to, release tags, the release signature check and the release-index publish |
| `magusfiles/quality/prose-lint.buzz` | runs Proofread once per Markdown kind and once for Go comments under the project's policy |
| `magusfiles/quality/ruledocs.buzz` | the guard-rule reference: one page per rule the running binary enforces, plus the index |
| `magusfiles/quality/run-golangci.buzz` | the custom golangci-lint build run with the workspace config, and the lib-module lint that shares it |
| `magusfiles/quality/test-packages.buzz` | splits Go packages into two race-test groups by import path and leaves the CLI package for its own run |
| `magusfiles/release/toolchain.buzz` | installed toolchain versions against the ones upstream tagged |
| `magusfiles/release/toolchain-policy.buzz` | the version windows the workspace requires of the binaries its spells drive |

## lib/

A script's `main` imports these. A prompt waits on a person, so nothing a hook, a target
or a bootstrap runs may import them; `hack/lint/prompts-stay-interactive.buzz` holds that.

| module | holds |
| --- | --- |
| `hack/lib/prompt.buzz` | a flag's value, else a prompt on an interactive terminal, else a failure naming the flag; each answer a `result\Result` |

## lint/

`magus buzz hack/lint/run.buzz -- [--rule <name>] [<path>...]` runs every rule, one rule,
or only the findings at the named files. Each other file is a rule named for the sentence
it holds true, except `support.buzz`, which the rules share.

## docs/

`hack/docs/screenshots.sh` assembles the site, serves it and captures each committed
screenshot through `hack/docs/screenshot.mjs`.
