# Repository scripts

Use the task list to find a script. The directory tables record its effects
and cost. Run a script with `--help` from the repository root for its flags.

```sh
magus buzz hack/dev/bootstrap-checkout.buzz -- --help
```

## By task

| Task | Script |
| --- | --- |
| Prepare a fresh checkout | `hack/dev/bootstrap-checkout.buzz` |
| Prepare to run the full checks | `hack/dev/bootstrap-verification.buzz` |
| Install agent hooks and skills | `hack/dev/bootstrap-harnesses.buzz` |
| List local changes by project | `hack/dev/ls-uncommitted.buzz` |
| Find a failing Go test | `hack/dev/ls-test-failures.buzz` |
| Babysit selected pull requests | `hack/ci/pull-requests.buzz` reads status and handles one authorized action per event. See the [babysitter skill](../.agents/skills/babysit-pull-requests/SKILL.md) for worker checks and handoff. |
| Compare two directories | `hack/dev/diff-dirs.buzz` |
| Check a writing rule | `hack/lint/run.buzz` |
| Look back at a session: what it called, what the guard refused and how often it retried | `hack/dev/summarize-transcript.buzz` for one Claude Code transcript; `hack/dev/show-feedback.buzz` for the guard's own record of any host; `hack/retro/denials.buzz` for the denial texts across sessions |
| Rebuild the timeline of a job or a commit from the guard trail | `hack/retro/trace.buzz` |
| See what a candidate guard rule would have denied, before adopting it | `hack/retro/replay.buzz` |

## dev/

| script | effect | cost |
| --- | --- | --- |
| [`hack/dev/rename-symbol.buzz`](dev/rename-symbol.buzz) | renames a code symbol at every occurrence the index verifies; dry run by default | needs the code index |
| [`hack/dev/issue-release.buzz`](dev/issue-release.buzz) | asks which modules to release and by how much, shows the `release` target's dry-run checks as a table, asks once, then runs `release:cd`; every choice is a flag and a missing one fails naming it; `--embedded` is for the imported `releases` module; tags locally and never pushes | one dry run, which builds the release commit in a scratch clone |
| [`hack/dev/issue-rebuild-advisory.buzz`](dev/issue-rebuild-advisory.buzz) | drafts the advisory that tells every agent session to bring its checkout onto a revision and rebuild `./magus`, and prints the `magus session advise` line, with `--expect` on the bootstrap command, for a person to run at their own terminal; the revision defaults to the local `origin/main` and is never fetched; refuses a reason that would not fit the message limit; posts nothing, since advise needs the terminal a nested magus never has | one commit lookup |
| [`hack/dev/rename-gate-to-verification.buzz`](dev/rename-gate-to-verification.buzz) | renames the decided gate words to their verification names wherever `magus refs --text` finds them, skipping generated files, history fixtures, frozen schemas and the retired URLs, and rewraps a comment the rename pushes past 80 columns; dry run by default, and a second run changes nothing | one `magus refs --text` per word and one write per changed file |
| [`hack/dev/rename-goal-to-postcondition.buzz`](dev/rename-goal-to-postcondition.buzz) | renames the job's goal, and the proto's `CompletionGate`, to postcondition wherever `magus refs --text` finds them, skipping generated files, release notes, the ADRs, the training sets and the files and phrases that use goal as plain English; dry run by default, and a second run changes nothing | one `magus refs --text` per word and one write per changed file |
| [`hack/dev/split-into-branches.buzz`](dev/split-into-branches.buzz) | splits the working change into stacked branches, one per owning project or packed by changed declaration; dry run by default, never pushes | grows with tree size; `--by symbols` also reads the symbol index once per changed symbol |
| [`hack/dev/merge-job-branches.buzz`](dev/merge-job-branches.buzz) | merges job branches, named branches or a split-into-branches stack in a temporary worktree, settling generated files by regenerating; dry run by default, never pushes | a temporary worktree and one merge per branch; `--apply` also regenerates once, `--verify` runs every merged job's checks |
| [`hack/dev/reclaim-disk-space.buzz`](dev/reclaim-disk-space.buzz) | plans which git worktrees and agent branches can go, largest first, with every reason a kept one stays, and with `--caches` trims each cache to the budget its spell declares, keeping files inside `--keep-within` (24h); dry run by default; at a terminal, with something removable and no `--apply`, it prints the plan and asks once before removing | a git status and rev-list per worktree, one lsof, and a du per removable worktree |
| [`hack/dev/reclaim-lost-work.buzz`](dev/reclaim-lost-work.buzz) | lists work no branch names (stashes, preserved checkpoints, checkouts whose directory is gone); with an item id, keeps it on a `recover/` branch; only creates branches, so a second run changes nothing; at a terminal with no id it asks which restorable item to keep | a few git reads, plus one status read per worktree |
| [`hack/dev/prune-changelog-fragments.buzz`](dev/prune-changelog-fragments.buzz) | plans which unreleased changelog fragments are superseded, obsolete or duplicate from the history of the lines their commits wrote; dry run by default | a git blame per changed path, then a nested magus diff of about 13s per duplicate candidate |
| [`hack/dev/prune-comment-baseline.buzz`](dev/prune-comment-baseline.buzz) | lowers each proofread baseline count in a project's `analyzers.yaml` to what its file holds now, dropping a rule at zero and a row with none left, keeping the file's comments and flow style; never raises a count, which only a person does; dry run by default | one proofread run per project with a baseline |
| [`hack/dev/resolve-conflicts.buzz`](dev/resolve-conflicts.buzz) | lists a file's merge conflict hunks, or resolves the chosen ones and prints the diff; refuses an empty result or stray markers, writes through a same-directory rename, and only with `--apply`; at a terminal it asks for a missing `--file` (among the unmerged files) and a side per hunk when no `--take` or `--text` is given, then shows the diff and asks before writing | none; reads and writes one file |
| [`hack/dev/land-commits.buzz`](dev/land-commits.buzz) | refuses a branch name taken locally or on origin, switches to it from a fresh origin/main, cherry-picks the commits, makes the checkout ready to verify, runs the pr-title, pr-description, pr-changelog and pr-decisions targets, then pushes and runs `gh pr create`; stops at the first failed step, never enables auto-merge; `--dry-run` prints the steps; at a terminal it asks which commits when `--from` is left off and confirms once before the push and pull request | a fetch, four targets, a push |
| [`hack/dev/merge-base-into-branches.buzz`](dev/merge-base-into-branches.buzz) | fetches the bases and the branches origin holds, refuses when a branch has diverged from origin, and fast-forwards one origin is ahead of. Then per branch in order: merges in the worktree that has it checked out, else in a detached worktree under `$XDG_CACHE_HOME/magus/checkouts/merge-base` (from `fs\scratchCheckoutDir`, which mise trusts) (removed after the merge), so no checkout switches branch; makes it ready to verify, runs `magus vcs resolve --against` `--base` (default origin/main), commits the merge and pushes only with `--push`. The branches are independent by default, each merging the base; `--stack` makes each merge the branch before it instead. Works on local branches origin lacks. Stops at the first source conflict, lists the files and keeps the tree; a rerun commits a settled merge left in progress. Refuses a checked-out tree holding tracked changes, naming it; untracked files do not count, and git itself refuses a merge that would overwrite one. Every failed git call prints its stderr. At a terminal it asks for a missing `--branches`, whether they are a `--stack`, and whether to `--push`; with no terminal a missing `--branches` is an error naming it | one merge and one regeneration per branch, and a push each with `--push`; a branch no worktree holds also pays for a fresh worktree and its build |
| [`hack/dev/rebase-branches-onto-base.buzz`](dev/rebase-branches-onto-base.buzz) | for branches still carrying a squash-merged pull request's commits: finds the newest merged head the first branch carries (a branch origin lacks is read from its local ref, left out of the fetch and pushed new with `-u`) (`gh pr list --state merged`), forks a `job fork --checkout` row, and per branch runs `git rebase --onto` the base (the first) or the rebased branch below, takes the replayed side of a generated conflict, makes the checkout ready to verify, runs `magus affected ci` with the checkout's own `./magus` and the local bounded repair for declared writers, commits declared outputs on success and, only with `--push`, pushes with `--force-with-lease` and ends the job; without it the branches are rebased in the checkout, the push each would run is printed, and the checkout and job are kept; stops at the first source conflict, aborts the rebase and lists the files; `--dry-run` prints the gate command and repair mode. `--verify-only` adds `--no-default-charms` and stops if verification leaves changes. A failed gate or changes outside declared outputs leave the branch in its checkout for review. At a terminal it asks for a missing `--branches` and whether to `--push` | a fetch, a gh query, then a rebase and the gate per branch, and a push each with `--push` |
| [`hack/dev/example-odd-sum.buzz`](dev/example-odd-sum.buzz) | Run `magus buzz --record hack/dev/example-odd-sum.buzz -- claim.yaml` to prove a formula for the sum of the first n odd numbers. Write the coefficients of n², n and 1 as `[1, 0, 0]` in the file. Try `[1, 1, 0]` to see why n² + n fails the induction step. | reads one small file |
| [`hack/dev/example-typed-results.buzz`](dev/example-typed-results.buzz) | read-only: typed Buzz examples for reading and projecting magus results without reparsing `-o json` | needs the code index |
| [`hack/dev/ls-uncommitted.buzz`](dev/ls-uncommitted.buzz) | read-only: uncommitted files by owning project and declared role | grows with tree size |
| [`hack/dev/ls-worktrees.buzz`](dev/ls-worktrees.buzz) | read-only: every worktree with its uncommitted files, unpushed commits and job; `--dirty` lists only the worktrees with something to lose, `--unaccounted` lists instead what the work ledger says nothing accounts for | grows with the number of worktrees |
| [`hack/dev/ls-test-failures.buzz`](dev/ls-test-failures.buzz) | read-only: a failed Go test run as `file:line: message` lines | none |
| [`hack/dev/ls-waiting-work.buzz`](dev/ls-waiting-work.buzz) | read-only: the finished rows' work waiting off the base, one place at a time: its rows, its commits, and the `magus job apply --stdin` records that would set those rows aside; applies nothing | one placement of every finished row's head |
| [`hack/dev/show-import-meet.buzz`](dev/show-import-meet.buzz) | Show which Go packages import both named packages and whether either depends on the other. | Reads the import graph. |
| [`hack/dev/show-interrupted-session.buzz`](dev/show-interrupted-session.buzz) | read-only: a session that hit a usage limit or crashed, its checkout's state, and the commands that carry its work here | none |
| [`hack/dev/show-restructure-options.buzz`](dev/show-restructure-options.buzz) | Compare package moves using the import graph. | Reads the symbol index. |
| [`hack/dev/show-memory-kills.buzz`](dev/show-memory-kills.buzz) | read-only: the processes the OS killed or suspended under memory pressure in a window, and the swap state around them | none; reads the OS log |
| [`hack/dev/count-symbols.buzz`](dev/count-symbols.buzz) | read-only: a project's code symbols by kind and by the first word of their names | needs the code index |
| [`hack/dev/count-refusals.buzz`](dev/count-refusals.buzz) | read-only: this checkout's recurring guard refusals by rule | none |
| [`hack/dev/check-guard-blocks.buzz`](dev/check-guard-blocks.buzz) | writes nothing in the tree: replays a canonical set of tool calls through the hooks each host `magus describe harness` names (claude-code, codex, cursor) wires here, in that host's own event and reply format, and reports per host every call the guard answered weaker than expected; every case runs, a host with nothing wired is a row, and it exits non-zero at the end on any weak row | one hook process per call per host, about a second each |
| [`hack/dev/show-feedback.buzz`](dev/show-feedback.buzz) | read-only: one session's guard feedback, ten labeled rows a page: refused, advised, unguarded command shapes, served nexts not taken; each page ends with the command for the next | every checkout's trail that changed in the window |
| [`hack/dev/update-magus-module-calls.buzz`](dev/update-magus-module-calls.buzz) | rewrites each call of a flat magus member or a deleted namespace onto the root constructors; a file changed since HEAD takes only the rules a rewrite cannot match again, so a second run changes nothing | reads every tracked .buzz, .md and Go file once |
| [`hack/dev/mark-feedback.buzz`](dev/mark-feedback.buzz) | records a verdict on feedback rows under their stable ids in the per-repository store; dry run by default | as show-feedback |
| [`hack/dev/count-feedback.buzz`](dev/count-feedback.buzz) | read-only: every mark across sessions folded into a ranked guard backlog | none |
| [`hack/dev/show-session-diagram.buzz`](dev/show-session-diagram.buzz) | read-only: a session's job hierarchy as a summary and the console link that explores it; `-o svg` prints the figure for you to redirect | every checkout's trail that changed in the window, and the job store |
| [`hack/dev/bootstrap-worktree.buzz`](dev/bootstrap-worktree.buzz) | places the orchestrator's ./magus (builds one only under `--build-from`), builds the graph, then takes the job's lease; refuses unless the row names this worktree and its checkpoint. `--from` (default: the main checkout) names the checkout whose ./magus it copies, only when no Go build input differs from the commit that binary was built at; otherwise it refuses and prints the one build to run in the root. `--build-from` runs `<checkout>/magus --root <checkout> run go-build .` first and is refused under a job lease, except to the holder of a live integration row building in that row's own checkout. Gotcha: refusing the integrator's build routes every rebuild through the root's context, so keep that exception. When the job's holder already holds its lease, a run that placed ./magus prints the lease state on stderr and exits 0; any other failure exits non-zero. Gotcha: a success that exits 1 teaches people to ignore the script's exit status. `--into <dir>` runs from the root on the root's binary and never runs `<dir>`'s stale ./magus: a plain `go build` stamps the tree, a stamped relink is placed as `<dir>/magus`, and the row is pinned; for a checkout whose contract moved. `--check` prints that verdict and writes nothing | a graph build; seconds for the copy |
| [`hack/dev/bootstrap-verification.buzz`](dev/bootstrap-verification.buzz) | readies the checkout to gate and prints what it did: builds ./magus only when its version is not HEAD, runs `./magus server stop --pools`, removes each untracked skill install under `.claude/skills`, `.agents/skills` or `.opencode/skills` that `magus agent install` stamped (never a tracked file), then `./magus graph build` and `./magus run symbol-digest-generate .`; idempotent. rebase-branches-onto-base, merge-base-into-branches and land-commits run it before they gate. | a Go compile of magus when ./magus is stale, a graph build |
| [`hack/dev/bootstrap-checkout.buzz`](dev/bootstrap-checkout.buzz) | builds ./magus in a job's checkout at the checkout's own revision, for a fork made at a checkpoint no built binary matches: runs `GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus run go-build --no-cache .` there and checks that `<dir>/magus version` names its HEAD; refuses a checkout holding uncommitted changes. It builds in the current checkout or `-C <dir>`, and keeps a ./magus already at HEAD unless `--force`. `--restart` stops and starts the daemon with the new binary and checks `version` names HEAD. It runs `mise trust <dir>/mise.toml` first when that file exists and mise is on PATH The guard lets the root and the job holding that checkout run it | two Go compiles of magus |
| [`hack/dev/bootstrap-harnesses.buzz`](dev/bootstrap-harnesses.buzz) | installs the wired harnesses' skills, then merges each one's host config as `magus describe harness` plans it (content written whole, a fragment deep-merged or written new); prints a line per file changed or `no change`; refuses, naming the files, while `libs/spell/harness/`, `docs/guides/integrations/agents/` or `hack/policy/` differ from HEAD | one skill install and a plan read per harness |
| [`hack/dev/issue-mandate.buzz`](dev/issue-mandate.buzz) | run by the person, never an agent (ADR 0019): `issue` appends a mandate for the named rows until the end time, refusing a tolerance above the policy's ceiling or one already in force; `revoke` ends it; `report` is read-only and lists the rows held for review with their proven tier, integrated and left, the attention entries, and the person-only steps | one job-store read; `report` also assesses each held row's change |
| [`hack/dev/show-job.buzz`](dev/show-job.buzz) | read-only: a job's spec for its worker, or with `--result` the result its holder filed, rendered as markdown from the typed record, never stored | two job-store reads |
| [`hack/dev/summarize-transcript.buzz`](dev/summarize-transcript.buzz) | read-only: a Claude Code transcript's calls per tool and tokens, with the session's refusals by rule, retries and followed suggestions read from the guard's record, not the transcript's text | grows with transcript size, plus one read of the guard trail |
| [`hack/dev/summarize-docs.buzz`](dev/summarize-docs.buzz) | read-only but for `out.json`: proofread's Shape and rule counts per docs page, with totals per kind | two proofread runs per kind |
| [`hack/dev/summarize-root-cost.buzz`](dev/summarize-root-cost.buzz) | read-only: the cost section of `magus session show` rolled up across the sessions this checkout loaded, each total saying how many sessions measured it | none |
| [`hack/dev/diff-dirs.buzz`](dev/diff-dirs.buzz) | read-only: two trees compared file by file, declared outputs left out | grows with tree size |
| [`hack/dev/show-review-context.buzz`](dev/show-review-context.buzz) | read-only: a change's per-symbol review context (callers, callees, tests, the path to the API, cited diagnostics) and what it does to projects, dependencies and vocabulary | needs the code index; about six graph reads per carded symbol |
| [`hack/dev/show-dependency.buzz`](dev/show-dependency.buzz) | read-only in the tree: a package's docs ranked, and its local source directory at the version the lock pins, with the integrity check against `go.sum` or `pnpm-lock.yaml`. `--fetch` downloads an absent source into the module cache or this script's state directory and refuses one the lock does not match. Never builds, runs or indexes it | one graph read and a go env; `--fetch` downloads one module or tarball |
| [`hack/dev/host-schemas.buzz`](dev/host-schemas.buzz) | named before the verb rule: `verify` reports the vendored agent-host schemas that moved upstream, `fetch` rewrites them | network |

A pull request's patch reads the same way: `gh pr diff <n> | magus buzz hack/dev/show-review-context.buzz -- --patch -`.

## retro/

Scripts for looking back at what the guard and the jobs did. They read the guard
trail of each `--trail` checkout (default: this one) and write nothing.

| script | effect | cost |
| --- | --- | --- |
| [`hack/retro/trace.buzz`](retro/trace.buzz) | a timeline of one job, commit, trail record or path, from the guard trail, the job store and one `git show` | the trail window, the job store |
| [`hack/retro/replay.buzz`](retro/replay.buzz) | the recorded calls whose verdict a candidate checkout changes, the calls it cannot replay, and a count per rule | each trail window, both job stores, one `./magus` process per call per side |
| [`hack/retro/denials.buzz`](retro/denials.buzz) | the guard's denial texts by rule and site, with the faults in each (a missing fix, a rationale that tells the reader to act) | `magus describe rules`, the guard and policy sources, the trail |
| [`hack/retro/rule-precision.buzz`](retro/rule-precision.buzz) | how precisely each guard rule fires, against labelled firings and findings | the firings, labels and findings files, the trail, one `git show` per recorded commit |
| [`hack/retro/refused-then-passed.buzz`](retro/refused-then-passed.buzz) | command lines an agent was refused that later passed from a terminal with no commit between, and lines a refused job asked a person to run | run records and outputs of each `--trail` checkout, every worktree's guard trail, one commit read per passing revision |
| [`hack/retro/tests.buzz`](retro/tests.buzz) | the tests that reach a symbol, file or package, through the graph and a coverage profile | one graph neighborhood per symbol, one explain per test |
| [`hack/retro/cursor-audit.buzz`](retro/cursor-audit.buzz) | one-shot: this checkout's guard trail tallied by preview, action and outcome | the trail file |

## remote/

The command after `--` runs there. Its stdout, stderr and exit code are its own. These two
read their options by hand rather than through the `flags` module: the options come
first and the first word that is not one starts the command, verbatim, which ADRs 0003
and 0004 pin and `flags` cannot express.

| script | runs the command | cost |
| --- | --- | --- |
| [`hack/remote/on-actions.buzz`](remote/on-actions.buzz) | on a GitHub Actions runner: proves something on Linux without a pull request | network; pushes a scratch branch and spends CI minutes |
| [`hack/remote/on-linux.buzz`](remote/on-linux.buzz) | in a local Linux container, through Podman | a local container, plus an image pull the first time |

## bench/

| script | measures | cost |
| --- | --- | --- |
| [`hack/bench/time-startup.buzz`](bench/time-startup.buzz) | cold starts of a release magus against a fresh workspace, as benchstat input | one Go build, then cases x count x runs processes |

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
| [`hack/ci/pull-requests.buzz`](ci/pull-requests.buzz) | `status` shows the action each pull request needs; `wake` checks a single head and action; `apply` queues and reruns; `queue-apply.yaml` renders `dashboard` into its run summary | network |
| [`hack/ci/show-failures.buzz`](ci/show-failures.buzz) | read-only: writes the output records of a commit's failed CI targets, from the run's `magus-logs-*` artifacts, to stdout for `magus query output --stdin` to print; exits 3 when the commit has no CI run | network |
| [`hack/ci/labels.buzz`](ci/labels.buzz) | named before the verb rule: prints the `gh label` commands for this repository's label taxonomy | none |

`ci/completion-checks/` holds the shell scripts the root `completion-test` target runs in
each shell's official image.

## Imported modules

Build targets, scripts and guard policies import these modules.

| module | holds |
| --- | --- |
| `hack/policy/models.buzz` | the model IDs each harness selects for a job tier |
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
| `magusfiles/release/toolchain.buzz` | installed toolchain versions against the ones upstream tagged |
| `hack/dev/modules/worktrees.buzz` | linked Git checkouts shared by the worktree listing and recovery scripts |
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

`hack/docs/screenshots.sh` builds the console, serves it and captures each committed
screenshot through `hack/docs/screenshot.mjs`.
