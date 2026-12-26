# Contributing to magus

Thanks for being here. magus is a one-person project, and anyone who takes the time
to try it, file an issue, or send a patch is doing me a favor.

Issues and PRs are both welcome. Replies may be slow, which is about how much time
I have rather than how interested I am. If you're planning something big, open an
issue first so we can talk it through before you spend an evening on it.

## Using AI tools

I use AI assistance to build magus, so it would be strange to tell you not to. Use
whatever you like.

If you're new to the codebase, one suggestion rather than a rule: make your first
couple of PRs without it, and keep them small. A docs fix, a test, a one-line
change. Nothing controversial.

That's less about the tools than about the size of the change. What I'd rather not
get is a big multi-file PR rewriting how something works, from someone who hasn't
had a chance to poke around yet. These tools are about as good as the context of
the person steering them, and when they're wrong they're usually wrong in a way
that still reads fine, which is hard to spot if you're new to a codebase. Doing a
couple of small things by hand is the quickest way past that.

After that, go for it. I'm looking at the change, not at how you made it: can you
explain what it does and why, does it match the conventions below, does
`magus affected ci` pass. You don't need to tell me either way.

And if any of this is unclear, or the setup fights you, please open an issue. I'd
much rather answer a question than have someone give up on it quietly. Friction is
the thing this project exists to remove, so hitting some on the way in is worth
telling me about.

## Build and test

[ADR 0083](https://github.com/egladman/magus/blob/main/docs/decisions/0083-test-the-behavior-at-its-own-boundary.md) explains
where to test a change and when to extend an existing case.

```sh
git clone https://github.com/egladman/magus
cd magus
go build ./cmd/magus
go test -race ./...
```

Integration tests sit behind `//go:build integration` and are named
`TestIntegration*`, in a file of their own such as `claim_integration_test.go`;
the `testpair` linter refuses either half alone. `go test ./...` runs the unit
tests. Run `magus run test:integration` to include integration tests as CI does.
The root suite also needs the native xz and zstd development libraries, Bash,
and PowerShell for codec and completion tests.

Lint and the vuln check run as pinned binaries from `mise.toml`, so the linter's
large dependency tree stays out of magus's module graph entirely:

```sh
magus run lint
```

They deliberately do not go through `go tool`. That compiles the tool from source
with whichever `go` leads `PATH`, which is how CI once built golangci-lint with a
different toolchain than the one it analyzed with, and panicked. `mise install`
gets you both binaries at the pinned versions.

## Agent integrations

After placing a source-built `./magus`, prepare the checkout with:

```sh
./magus buzz hack/dev/bootstrap-checkout.buzz
```

Bootstrap installs every harness declared in `magusfile.buzz`, including its
skills, hooks, prompts and runtime assets. To refresh only these integrations:

```sh
./magus buzz hack/dev/bootstrap-harnesses.buzz
```

Commit canonical sources under `libs/spell/*/harness/`, `hack/policy/`, and `.agents/`,
plus the shared `AGENTS.md`. The installed `.claude/`, `.codex/`, `.cursor/`,
`.opencode/` and `opencode.json` stay local and ignored. Existing personal config
is merged; conflicting authored skill links or loop files are reported without
being removed. Bootstrap refuses uncommitted canonical wiring.

Repository installation does not activate a plugin in your user account. Follow
the chosen host's guide for that step; `magus doctor` reports personal activation
separately from missing repository files.

## Adding to the public interface

magus promises that a magusfile which works today keeps working, and there is no
plan for a 2.0. [docs/concepts/compatibility.md](https://github.com/egladman/magus/blob/main/docs/concepts/compatibility.md)
is the promise itself; this is how to work inside it.

Before adding a field, try the example in
[Designing a public spec](https://github.com/egladman/magus/blob/main/docs/design/principles/clear-is-better-than-clever.md#designing-a-public-spec).
Could someone new to magus tell where the field belongs and who writes it?

### MCP is an adapter, not another magus API

The [MCP tool inventory and boundary](https://github.com/egladman/magus/blob/main/docs/guides/integrations/mcp.md#the-boundary-and-the-fallback)
lists the currently exposed tools and their CLI fallbacks. Before adding one,
identify the existing domain operation it adapts and explain why an agent cannot
use an existing MCP tool for the same job. Put the declaration on `std.Magus`;
`internal/handler/mcp` translates the request and result, and the registry is
generated. Do not implement a second graph query, VCS search, build runner or
permission model in a handler.

`buzz` is for JSON-to-JSON transforms of data the caller supplies. Its
worker does not register the `magus` module. Workspace reads and actions belong
to the Magus MCP tools; full-host Buzz scripting belongs to the CLI. A new host
module in the CLI does not automatically become an MCP transform capability.

**Add, never substitute.** A new `magus\project` key goes beside the existing
ones, a new protobuf field takes a new number, a new flag joins the current set.
If you find yourself changing what an existing name means, that is the thing the
promise forbids, and the answer is a second name rather than a redefinition.

**Four compatibility gates catch a break before review does**, one per public interface:

| Interface      | Gate                                                                                                                                                  |
| -------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------- |
| CLI            | `internal/commands/testdata/api.lock`, a drift-gated snapshot of every subcommand, flag, config key, and operand                                      |
| protobuf       | `buf breaking`, composed into `lint`                                                                                                                  |
| magusfile keys | the `required_version` floor, plus doctor's check that the floor is accurate                                                                          |
| Go SDK         | `internal/commands/testdata/api-go.lock`, a drift-gated snapshot of every exported declaration of the root package, `types`, `libs/testkit` and `std` |

A diff to `api.lock` is the signal to read carefully: a line removed there is a
removed part of the public interface. Regenerate it with `magus run man-generate .`
after an intentional addition, and treat a deletion as a question rather than a
regeneration.

`api-go.lock` reads the same way, one line per function, type, field, method, constant and
variable with its full signature, so a changed line is a changed signature for every program
that imports magus. Regenerate it with `magus run go-api-generate .`. The package list lives in
`publicGoPackages` in `cmd/magus-utils/public_api.go`; add a package there when it becomes public.

**A fifth public interface is `std/` host-module method names.** `Method.Name` in a
`std/` module is run through `std.CamelCase` and becomes the identifier every
magusfile calls, so renaming it breaks them. `std/gen/std-api.lock` pins every
member, one `<module>.<member>` line each, and `TestStdAPILocked` fails naming each
added and each removed one. Regenerate it with `magus run magusfile-api-generate .`
after an intentional change; the lock is written only by that target. The `magus.*`
names have their own lock, `internal/interp/bindings/testdata/magus-api.lock`.

The lock catches a rename but does not soften it: MGS1025's removed-API table covers
only `magus.*`, and it is a friendlier error rather than a working alias either way.
A deliberate rename belongs under **Breaking** in the changelog with the old and new
spellings, and every in-repo caller must move with it: `magusfile.buzz`, `spells/`,
`docs/**/*.buzz`, `hack/`, testdata scripts, and the `.txtar` fixtures under
`cmd/magus/testdata/`.

The same descriptor's `Doc:` string is not documentation either: it is codegen
input, reaching the generated `.d.ts`, `docs/reference/buzz/*.md`, and editor
hover text. A wrong `Doc` teaches every Buzz author the opposite of the contract,
which is how three `fs` and `vcs` methods came to promise a `false`/zero/empty
return while their bodies raised.

**A new key means the workspace needs a newer magus.** Additive changes are safe
for existing users and unsafe for the repo's own magusfile, which CI runs against
a pinned release. The rule is release-first: if `magusfile.buzz` starts needing a
feature no release contains, cut the release before the magusfile depends on it.
When you hit this locally the symptom is a load error from the pinned binary,
which is the mechanism working rather than a problem to route around.

Raise `required_version` in `magus.yaml` **in the same commit that adds the key**,
naming the release that will carry it. Doctor's floor check asserts the two agree,
so a floor left behind is caught rather than remembered.

This used to say the opposite: raise it in the release commit, because a floor
naming an unreleased version would reject a source build of the very commit that
raised it. Between releases a build describes itself from the last tag, so a tree
42 commits past `v0.3.0` reports `v0.3.0-42-gabc` and compares as 0.3.0. That
hazard is gone. `ward.CheckRequiredVersion` exempts dev builds outright, and
`types.IsDevMagusVersion` counts anything carrying a `-g<sha>` suffix, which is
every build from source. The floor is enforced only against a clean release tag,
which is exactly who it is for.

Two things follow from raising it early, and both are the mechanism working:
`audit.yaml`'s `compat` job pins the newest release and fails until the one
you named ships, and a released binary meeting the workspace gets
[MGS1021](https://github.com/egladman/magus/blob/main/docs/reference/codes/magusfile/MGS1021.md)
naming the version it needs. The alternative is worse: a floor that still admits
the old release lets it load far enough to fail on whichever key it happens to hit
first, which reads as a typo rather than a version problem.

**Before 1.0, renaming is on the table; after, it is not.** magus is pre-1.0, so a
badly chosen name can still be fixed, and the changelog records it under
**Breaking**. That window closes at 1.0. If you are adding a name you are not sure
about, say so in the pull request; it is much cheaper to argue about it now than
to keep it forever.

**Deprecating** means "there is a better way now", not "this stops working". Keep
the old behavior working, point at the replacement where someone meets it rather
than only in the changelog, and list it under **Deprecated**.

## Adding a provider

A provider is the spell a magusfile selects for one contract
([glossary](https://github.com/egladman/magus/blob/main/docs/glossary/provider.md)).
A skill whose steps differ per product keeps each product's part at
`provider/<vendor>/<product>/`, the same path as the spell
([ADR 0087](https://github.com/egladman/magus/blob/main/docs/decisions/0087-skills-nest-provider-parts.md)).
The `skill-provider-parts` lint and a guard policy directory per vendor are planned
there; until they land, steps 3 and 6 are done by hand. For a vendor with products
`review` and `ci`:

1. Write the spells `libs/spell/<vendor>/review/spell.buzz` and
   `libs/spell/<vendor>/ci/spell.buzz`, whose `mgs_getName()` return `<vendor>-review` and
   `<vendor>-ci`. `libs/spell/gitlab/ci` is a worked contract.
2. Wire them where they are used: `magus\review.provider(...)` in the root magusfile,
   the CI key in `magus.yaml`, and `CI_PROVIDER: <vendor>-ci` in the pipeline file.
3. Run the `conventions` target. `skill-provider-parts` lists each skill that has a
   provider directory and no part for the names now stated.
4. In each, copy the nearest part, such as GitHub's review part, to
   `provider/<vendor>/review/`. Keep the exported names in `calls.buzz` and replace each
   body. Rewrite `steps.md` in the product's own words.
5. Add one row to the skill's provider script.
6. Put the guard rules for the vendor's CLI in that vendor's guard policy directory, as
   ADR 0087 plans it.
7. Put Buzz the vendor's pipeline runs beside its pipeline file, such as `.gitlab/`.
8. Add `libs/spell/x/` to `ALLOWED_DIRS` in `hack/lint/provider-io-is-buzz.buzz`.
9. Run the parts' tests: `magus run buzz-test .`.

Steps 3 to 5 touch no generic prose and no script logic. If one does, the fence leaked:
move the provider word into a part.

## Performance changes need evidence

This is the rule I care about most. Any change that claims to be faster ships
with a checked-in `Benchmark*` and the benchstat numbers behind it. No
speculative micro-opts.

Capture a baseline, make the change, then compare:

```sh
go test -run=^$ -bench=. -benchmem -benchtime=2s -count=10 ./PKG > before.txt
# ... your change ...
benchstat before.txt after.txt
```

Put the benchstat rows in the commit message, not the tree. Leave an inline
`optimization:` comment at the hot path, in the form used in
[`internal/cache/mtime.go`](https://github.com/egladman/magus/blob/main/internal/cache/mtime.go):

```go
// optimization: <what changed in one line>.
//   measured: <BenchmarkName> <delta> (benchstat, n=N).
//   trade-off: <legibility/portability cost>.
//   assumes: <platform/kernel/build constraint>.
```

so the trade-off is reviewable without re-running the bench. Per-OS fast paths
(see [`internal/cache/reflink/`](https://github.com/egladman/magus/tree/main/internal/cache/reflink/)) always keep a portable
fallback; never gate behavior on a fast path.

## Docs site

The docs site under `docs/` renders into `docs/gen/`, which is **not** committed.
`.github/workflows/cd.yaml` renders it on every push to `main` and publishes
that. To look at your change, use the dev server rather than opening a file:

```sh
magus run build docs
magus run build console
magus run serve .
```

`serve` is the workspace-root loop for both deployables at once. It hosts one
server with the GitHub Pages layout: `/` is `docs/gen`, `/console/` is
`console/gen`, and re-renders the affected tree when you edit a source, so a
reload shows the change with no restart. It refuses to start until both `gen/`
trees exist, which is what the two builds above are for; a docs-only change
still needs the console one, once.

Reach for `magus run generate docs` when you want the drift gate and the
integrity, orphan, and abandoned-URL checks rather than a preview. It is the
slower path, and it is what CI runs.

It was committed for years. The reason it no longer is: every page embeds the
commit that last touched its source, so committing a source change immediately
staled the rendered output committed beside it. That bought a second "refresh
generated metadata" commit after every real one, and amending could not escape
it, because the new hash restales the footer it just recorded. Rendering at
deploy time knows the final commit already.

What still gates on drift is the generated Markdown that _is_ tracked:
`MAGUS.md`, `docs/src/gen`, and the derived pages under
`docs/reference/`. A plain `magus run generate docs` fails if any of those was
left un-regenerated, so CI still catches a forgotten regen for everything a
reader can find in the repository.

One thing under `docs/` stays tracked on purpose:

- `docs/active.urls.lock` is the ledger proving a previously published URL never
  starts 404-ing. That gate only works if the ledger outlives a single build.

The playground wasm used to be a third, vendored because CI had no TinyGo to
rebuild it. CI's stock Go builds it now, so it is ordinary render output under
`gen/` (`magus run build-playground docs`).

Pages use extensionless URLs (`/magus/documentation/`, served from
`docs/gen/documentation/index.html`). If you rename or move a page, keep the old URL alive
by listing it under `aliases:` in the page's frontmatter, so external links do
not die:

```yaml
---
title: Download
aliases: [install] # clean, gen-root-relative old paths
---
```

The build emits a redirect stub at each alias and fails if an alias collides with
a real page or is claimed twice.

## Dogfooding: how magus builds magus

CI runs the pipeline twice, in series, because there are two questions.

**From source, and it gates.** The `plan` job and the `ci` shards build magus from the
commit under test and run the workspace with it. Only this pass can answer "does this
change work", because a magusfile needing a new host binding has no released binary able to
load it. A failure blocks the PR.

**From the previous release, and it informs.** The `compat` job runs the newest
published magus against the same workspace: can the binary users already have still
drive it? `continue-on-error`, deliberately. A failure means the magusfile now depends
on something unreleased, so the remedy is to cut a release, not patch the PR. Gating on
it would redden every such change until an unrelated release happened.

Expect `compat` to fail when you add a flag, target, or host-binding shape the
magusfile uses. That is the release-first signal working. Do not move a job off the
released binary to clear it; that deletes the check instead of answering it.

A source build resolving a `git-ref` must be reachable from `main`; an unverified build
would otherwise run with the job's permissions. `source-path` skips that gate by
construction, since the caller checked the tree out itself.

### Your worktree's merge driver resolves with your own build

The rule above is about CI. Locally there is one place where "the released
binary" is the wrong answer, and it used to cost an afternoon.

`magus init` registers the git merge driver as whichever `magus` leads PATH.
That is correct for someone _using_ magus, because the registration survives an
upgrade-in-place. In a magus worktree it is backwards: PATH holds a release, and
the merge driver is part of what you are changing. A rebase then resolves every
generated conflict with the release, not with your tree.

That is not a theoretical gap. A released driver regenerated the whole docs site
once per conflicted file, so a rebase over a handful of generated files looked
exactly like a hang, while the version in the tree resolved the same file in
under a second. Worse, it was silent: git reads a driver that exits non-zero as
"could not merge", so a broken driver and no driver look identical.

Nothing to run. A workspace that has built its own `./magus` registers that as
its driver, and `magus doctor` fails if the registered one cannot read this
workspace. To pin a specific build instead (so a long rebase cannot have the
driver rebuilt under it), register one by hand and it sticks:

```sh
git config --worktree merge.magus.driver "$PWD/magus vcs merge-driver %O %A %B %L %P"
```

`git config --worktree` keeps the override local to that checkout. `.git/config`
is shared by every linked worktree, so an absolute path there would aim all of
them at one checkout's binary.

## Where a rule lives

A rule has one home. Writing it in two places leaves two copies that drift, and a
rule kept only in prose holds about half the time. Before choosing where to
describe a rule, check whether a program can enforce it. Ask the questions in
order and stop at the first yes.

1. Can a program check it? Then it is an enforcement point, and prose only links
   to it.
2. Does it need judgment? Then it is a sentence for a reader. Pick the reader by
   how often they must see it.
3. Is it a decision someone may be tempted to reverse? Then it is a record.

### Mechanical rules

| the rule is                                                       | home                                                                    | example here                                                                                                                                                                                                                            |
| ----------------------------------------------------------------- | ----------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| a call that cannot be undone                                      | compiled guard rule that denies                                         | a whole-tree `git reset --hard` destroys a concurrent agent's work ([The guard](https://github.com/egladman/magus/blob/main/docs/guides/integrations/agents/guard.md))                                                                  |
| a call a later command can redo, where a command answers it       | compiled guard rule that denies and serves that command                 | `stage-all` refuses `git add -A` and serves `magus vcs ls-files`                                                                                                                                                                        |
| a call this repository refuses and a user's task runner would not | a rule in `hack/policy/*.buzz`, wired in the root magusfile             | `brief-builds-magus` and `worker-builds-magus` in `hack/policy/builds.buzz`                                                                                                                                                             |
| a property of files, checked at the gate                          | a lint rule in `hack/lint/` or a test                                   | `banned-words`, `provider-io-is-buzz` and `typescript-never-throws` in `hack/lint/`; `adr-template` in `docs/lib/adr.buzz`                                                                                                              |
| a flag bound by hand outside `gen/`                               | a lint rule in `hack/lint/`, landing with its sweep                     | not built yet; the rule fails on a hand-bound flag outside `gen/`                                                                                                                                                                       |
| a `throw` below the top-level entry                               | a lint rule in `hack/lint/` whose counts may only fall                  | `no-throw` in `hack/lint/`, counted in each project's `analyzers.yaml`                                                                                                                                                                  |
| a touched function over change risk 10                            | a lint rule in `hack/lint/`, refusing only functions the change touches | built, not run yet: `touched-functions-keep-change-risk-under-10` ([ADR 0023](https://github.com/egladman/magus/blob/main/docs/decisions/0023-touched-functions-meet-change-risk-and-their-mutants.md)); change risk takes no exception |
| a name that must keep resolving                                   | a drift test                                                            | every command path in a hint is walked against the registry ([Hints belong in `hint`](#hints-belong-in-hint))                                                                                                                           |
| a refusal by the verb that owns the decision                      | a coded error that names the next step                                  | a budget magus cannot fit is refused with MGS3009                                                                                                                                                                                       |
| structure the tool reads                                          | a magusfile declaration                                                 | a target declares its outputs, and CI runs the target ([Workflow targets, not inline logic](#workflow-targets-not-inline-logic))                                                                                                        |

Choosing among them:

- Deny, and name a remedy the caller can take now
  ([ADR 0013](https://github.com/egladman/magus/blob/main/docs/decisions/0013-the-guard-denies.md)). A rule whose remedy does
  not clear it is a notice, which states the fact and never refuses.
- A guard fires at the moment of the edit; a lint or test fires at the gate. Use
  the guard when the author must not finish the wrong work, and the lint when
  finding it at CI is soon enough.
- The verb that owns a decision refuses it. A skill sentence that says "do not
  pass X to this verb" is a missing error.
- `ask` is for consent to a costly or publishing act, never for waving a denial
  through. The push gate asks an unleased session before it publishes a commit no
  passing gate covers, and a host that cannot prompt gets a deny. A rule whose
  denial a person might want to clear still denies; the person changes the rule
  ([A record of refusals](https://github.com/egladman/magus/blob/main/docs/design/refusals.md)).

### Rules that need judgment

| the rule is                                          | home                                                                                                 | example here                                                                                                                     |
| ---------------------------------------------------- | ---------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------- |
| needed on every edit by every session                | a line in `AGENTS.md`                                                                                | "Before fixing behavior that looks wrong, find the test that pins it."                                                           |
| needed for one kind of task, about how to use magus  | a shipped `magus-*` skill                                                                            | `magus-vcs-hygiene` before a commit                                                                                              |
| needed for one kind of task, about this repository   | the local `magus-local-development` skill                                                            | triaging a review finding against magus's own Go                                                                                 |
| a decision with alternatives and a built consequence | an ADR in `docs/decisions/`                                                                          | ADR 0001 records what it rejected "so they are not re-proposed"                                                                  |
| a measured decision not to build, or to remove       | a row in [A record of refusals](https://github.com/egladman/magus/blob/main/docs/design/refusals.md) | the `cd` guard rule, deleted: 207 of 238 denies already passed                                                                   |
| a standing principle about how the tool behaves      | a page in `docs/design/` that names its mechanism                                                    | [A refusal carries its reason](https://github.com/egladman/magus/blob/main/docs/design/judgment/a-refusal-carries-its-reason.md) |
| an explanation for someone using magus               | a docs page                                                                                          | [The guard](https://github.com/egladman/magus/blob/main/docs/guides/integrations/agents/guard.md)                                |

Choosing among them:

- Reach decides between a line and a skill. A skill loads when a brief names it
  or a hook demands it, so a rule that must hold on every edit goes in
  `AGENTS.md`, which every session reads. Every line there costs every session
  and is deleted when a tool starts saying it. The measured reach of a skill is
  in the [record of refusals](https://github.com/egladman/magus/blob/main/docs/design/refusals.md).
- A shipped skill teaches a stable procedure, so it never names this repository.
  A rule true only here goes in the local skill, stamped with its evidence and a
  retire-when condition ([`magus-workspace-rules`](https://github.com/egladman/magus/blob/main/.claude/skills/magus-workspace-rules/SKILL.md)).
- A skill covers what a lint cannot see; it does not restate what the lint
  teaches on its first failure. The ADR template is the lint's. Whether
  Alternatives holds real options with reasons is the `idiomatic-adrs` skill's.
- Consult before you propose. Before adding a flag, rule or check, or reopening
  a removed one, search the records:
  `magus query "kind=docsection id=~decisions/ <terms>"` and the refusals table.
- An ADR records a decision that landed. A refusal row records one line of
  evidence for something not built, and links to an ADR when one decision has
  several.
- A design page without an enforcing mechanism is a debt and is listed as one.
  Edit the page in the same commit that changes the behavior.

### Shipped or only this repository

magus ships whatever lives in the binary: compiled guard rules, error text, the
shipped skills and their hints. It never ships `hack/`, `libs/conventions`, the
local skill or `AGENTS.md`. A person who only wants a task runner meets the first
kind and must never be annoyed by it, so a shipped rule needs all of:

- a case for it that does not depend on magus's own data;
- a correctness property or a documented tool norm, not a taste;
- near-zero false positives on three repositories that are not this one;
- a denial that names a remedy the caller can take now, or a notice when there is none;
- a default that a workspace can change by name with `magus\guard.builtins`.

A rule that fails any of these is repository policy: write it in `hack/lint`,
`hack/policy` or `.golangci.yml`, and the root magusfile applies it here. Policy
that proves itself on other trees can graduate into the binary later; the
reverse never happens by default.

### Where this repository's own files go

A file sits by what reaches it
([ADR 0077](https://github.com/egladman/magus/blob/main/docs/decisions/0077-hack-is-emptied-before-it-is-judged.md)):

- A file a target imports or runs goes under `magusfiles/`. The root magusfile splits
  into top-level `magusfiles/*.buzz` target files plus a `workspace.buzz` beside them, which
  declares no target. Guard rules go in `magusfiles/guard`, analyzer rules in
  `magusfiles/analyzer`, and other imported code in `magusfiles/shared`.
- A script goes in a skill's `script/` when that skill is how an agent reaches it
  ([ADR 0087](https://github.com/egladman/magus/blob/main/docs/decisions/0087-skills-nest-provider-parts.md)).
  Any other script a person or an agent runs locally goes in `hack/`, in a directory
  named for its subject. Two directories read with their file names as one sentence:
  `hack/needs-a-person/to-<verb>-<object>` and `hack/runs-elsewhere/on-<where>`. Another
  directory opts in to that pattern with a row in `analyzers.yaml`.
- Buzz a workflow runs goes under `.github/actions/`, never in `hack/`.
- Directory names under `hack/` and `magusfiles/` are singular, as Go package names are.
  A file under `hack/` is a verb phrase that never repeats its directory's noun, singular
  or plural: `symbol/rename`, not `symbol/rename-symbol`. The two clause directories are
  the exception.

The layout is built in stages, each one change with main green after it, so the paths
named elsewhere on this page, such as `hack/policy/` and `hack/lint/`, hold until the
stage that moves them. Analyzer rules enforce the layout, starting from baseline rows
that may only fall.

Rules for a user's own workspace use the same homes with different owners.
[Where guidance belongs](https://github.com/egladman/magus/blob/main/docs/guides/integrations/agents/skills.md#where-guidance-belongs)
and the `magus-workspace-rules` skill cover that case.

### Rolling out a stricter rule

The person who adds a rule, or tightens one, pays its cost in the same change. After
that, a change answers only for what it did.

| Tier | What it covers | Arrives with | Where old findings live |
| --- | --- | --- | --- |
| mechanical | a rule whose fix needs no knowledge of the code | enforcement everywhere, and the sweep | nowhere: the sweep removed them |
| measured | a rule whose fix is a refactor anyone can do | a baseline listing every item already past it | a named row in `analyzers.yaml`, which only shrinks; a magnitude is read against the base |
| judgment | a rule whose fix needs knowledge of the code, or a taste | nothing: it advises and never fails | not listed: advice shows what the change brought, and `magus doctor` lists the rest |

A measured rule's baseline only shrinks. `magus run format .`
deletes the items that no longer violate and follows an item through a rename or a
move when its recorded shape names exactly one candidate, so nobody edits it to keep a
passing change passing. `format` leaves the comment counts alone: one that is too high
is printed and passes until a person runs `hack/dev/prune-comment-baseline.buzz`.

A later editor is never charged for old findings. Touch charging is banned: a rule may
not charge a change for a finding in code the change edited but did not make worse.

Declare the rollout tier once when registering the analyzer. In `analyzers.buzz`,
pass the `analyzer\Tier` value through the `tier` parameter.

## Naming

Names are the API most people meet first, so they get decided deliberately
rather than by whatever the file was called. From the outside the results can
look arbitrary (`go` lives in `libs/spell/golang/`, `ls` and `describe` both list
things), so here is the reasoning, which is not arbitrary.

### Source layout and registered identity are independent

A spell's directory and the name it registers answer different questions, and
they are allowed to differ.

The **directory** is where a contributor finds the code. The **registered name**
(`mgs_getName`) is the identity users type and every listing prints.

```text
spells/golang/          <- idiomatic directory name for Go source
  registers "go"        <- the language's actual name
```

Both are right. `golang` is the conventional directory spelling; `go` is what
the language is called. Forcing one to match the other would make one of them
wrong. Do not "fix" a mismatch on sight; check which question each is
answering first.

### A registered name has to stand alone

The registered name appears in `magus describe spells`, in diagnostics, and in
error text, always without the directory around it to supply context. So it must
be unambiguous on its own:

- **Name the thing, not the job it does here.** The S3 backend registers
  `aws-s3`, not `s3-cache`. Its siblings are named for products, and a
  capability name reads as a different kind of entity in the same list.
- **Qualify when the bare word names nothing.** `libs/spell/github/actions/`
  registers `github-actions`, not `actions`: "GitHub Actions" is the product's
  real name, and `actions` alone identifies nothing.
- **Never take a word the core model already owns.** `libs/spell/gitlab/ci/` used to
  register `ci`, which collides with the `ci` _target_ that `magus affected ci`
  anchors on. A listing then showed a `ci` spell beside a `ci` target meaning
  entirely different things. It registers `gitlab-ci`.

### One verb, one job

Subcommands are split by the question they answer, not by the noun they touch,
so two verbs never differ only in verbosity:

- **`ls` enumerates.** Breadth. What exists here, what can I run. Everyday.
- **`describe` explains one thing fully.** Depth. A definition plus the complete
  record. Occasional.

That is why `magus ls` shows targets but not source globs: the globs are the
full record, which is `magus describe project`'s job, and printing them in both
would make the boundary mush. When adding output, ask which question it answers
and put it in exactly one place.

Prefer a **noun on an existing verb** over a new subcommand. `magus ls targets`
rather than `magus targets`, because the latter invites `magus spells`, then
`magus charms`, and the CLI becomes a pile of noun-commands with no rule to
learn. One verb, a noun that says what.

Enumeration is spelled `ls` everywhere: `magus ls`, `magus run ls`,
`magus notes ls`, never `list`.

### Package names mirror the contract they serve

Where a package exists to serve one wire contract, it takes that contract's name,
so the two are correlated by reading rather than by grep. A wire-mapping
subpackage `internal/handler/<name>` owns the over-the-wire concerns of the
protobuf package `magus.<name>.v1`:

```text
proto/magus/graph/v1     <->  internal/handler/graph
proto/magus/status/v1    <->  internal/handler/status
proto/magus/viewer/v1    <->  internal/handler/viewer
```

Adding `proto/magus/foo/v1` means adding `internal/handler/foo`, same name, no
exceptions for the wire packages. Two subpackages there are deliberately not
proto-backed and so are not part of the mapping: `mcp` is a protocol adapter and
`activityrpc` is a transport concern.

[`internal/handler/README.md`](https://github.com/egladman/magus/blob/main/internal/handler/README.md) is the authority and
carries the full table plus what does and does not belong in the layer; keep the
rule there rather than restating it per package.

### Hints belong in `hint`

A command path printed inside output goes through
`internal/hint`, never a string literal. A drift test walks every
registered command and asserts it still resolves, so a rename cannot leave a
hint pointing at a command that no longer exists. That has already happened once:
a failing target printed `magus query <ref>` long after the command became
`magus query output <ref>`.

### Notices use one vocabulary

Use lowercase labels and plain ASCII. State the current fact in the present tense;
use an imperative for an action. Short status lines have no trailing period.
Keep names and quoted output intact rather than changing their case at render time.

- `note:` adds context; `hint:` suggests an action; `warning:` names a degraded
  condition. A warning must remain distinguishable from a note without color.
- A subsystem such as `console` belongs in the sentence when reporting its state.
  A `console:` field is for a console address, not a second kind of warning.
- `next:` holds commands that act on the condition. `details:` holds a command
  that opens the stored explanation, for both guard denials and advice.
- The same fact has the same wording for a person and an agent. Do not invent an
  `Agent note:` category. Host-specific envelopes carry decisions, not another
  prose style.

The guard's `shapeDeny` and `shapeAdvice` tests pin the shared `details:` layout;
the `job_people_solo` CLI fixture pins the console notice and its `next:` command.
Structured decision, severity and reference fields keep their own meanings.

## Generated files in this repository

The general rules are in [Generated files and your toolchain](https://egladman.github.io/magus/concepts/generated-files/): linters never
gate on generated output, formatters cover it as long as the generator emits
formatter-normal output, and the scope for both derives from `ctx.writesFiles` rather
than a hand-maintained ignore list. What follows is how that lands here.

| Language   | Formatter                 | Generated output         | Why                                                                     |
| ---------- | ------------------------- | ------------------------ | ----------------------------------------------------------------------- |
| Go         | `gofmt`, via `go-fmt`     | covered                  | `internal/generate/emit` gofmts before writing, so the check is a no-op |
| TypeScript | Biome, via `biome-format` | excluded (`!src/gen/**`) | bundler and protobuf output is not Biome-normal and never will be       |
| Markdown   | dprint                    | excluded (`dprint.json`) | generators do not emit dprint-normal output yet; see below              |

One thing worth knowing before you change any of it:

- **Markdown formatting is dprint, and generated Markdown is excluded from it.** That
  exclusion is the documented fallback, not the goal: it stays until each Markdown
  generator emits dprint-normal output, at which point its entry comes out of
  `dprint.json`. dprint over prettier because it needs no Node in the format path, and
  over Biome because Biome does not read Markdown at all. `.prettierignore` was deleted
  when prettier stopped being installed; it had outlived the tool by long enough that
  six of its seven paths no longer existed.

- **The console lint target conflates formatting with linting, and should not.** The
  typescript spell exposes `biome-check` and `biome-format` as separate ops precisely so
  a target can compose them independently, but `console/magusfile.buzz` calls
  `proc\exec("pnpm", ["exec", "biome", "check", "src"])` directly, and `biome check`
  reports formatting as lint findings. That is the exact blur the concepts page argues
  against, in our own tree. Route it through the spell ops when you next touch it.

Byte-stability is the one rule with no exceptions, and this repository has paid for it
more than once. Every instance was a real bug in a generator, never a reason to relax
the rule:

- The knowledge store merged shards in Go's randomized map order, so which shard
  supplied a node's `source` changed run to run. Node and edge counts never moved, so
  it surfaced only as `magus run generate` failing its drift gate on provenance lines.
  Fixed by sorting shard names before the merge (`internal/graph/knowledge/store.go`).
- `catalog_fingerprint` identifies the binary, not the graph, so two builds of one
  source produced different values and a regeneration that changed no node and no edge
  still rewrote the file and failed CI with the fingerprint as the entire diff. It is
  excluded from `graph export --reproducible` for that reason.
- The `@runtime` shard put locally observed diagnostics into `MAGUS.md`'s anchor
  ranking, so the committed index depended on which codes that machine had tripped.
  `Routing()` now excludes runtime edges.

`Graph.Output` and `writeShard` both sort before emitting, and both say why in a
comment. Do the same in any new generator.

When you add a generated artifact here, follow the five-step checklist in the concepts
page. The magus-specific part is that the root `generate` target already drift-gates
every generated file in the workspace, so a per-artifact drift test in Go is redundant
and drifts from the real `//go:generate` directive.

## Coverage badges are published, never committed

The README shows three language badges: Go, Buzz, and TypeScript. None of them lives in
the tree. On every push to main, CI's `coverage` job (`.github/workflows/ci.yaml`)
measures all three with `magus run test console` and `magus run coverage-measure .`,
whose suites replay from the cache the shards just filled, and uploads the profiles.
The CD site job (`.github/workflows/cd.yaml`) follows that run, downloads them, renders
the SVGs with `magus run coverage-render .`, and publishes them with the docs site under
`assets/`. CD runs no suite, and a run with no profiles fails naming the CI run. Nothing
to refresh, nothing to commit.

To render the badges locally, run `magus run coverage-measure .`, `magus run test
console` and `magus run deploy-generate .` first.

A committed badge cannot be gated consistently. Go coverage differs by platform, and
Node's line coverage moves with its patch version, so a badge measured on one machine is
stale on the next. What stays local is a floor per language, each a threshold on the
figure the suite that just ran measured:

- Go: 70%, in the root `test` target, over this module with generated files removed.
- Buzz: 62%, in `buzz-test`.
- TypeScript: 67%, in `console`'s `test`, merged across the console and `libs/textsearch`.

Lower a floor deliberately, in the change that explains why.

The published Go figure is a different number from the floor on purpose: it spans the
whole Go codebase, and no single machine compiles all of that. 119 non-test files sit
behind `//go:build` constraints, so macOS and Linux read 67.6% and 66.9% for the same
commit. The published figure is therefore split in two.

The **denominator** is static. Which statements exist does not depend on where you
stand, so `magusfiles/quality/coverage.buzz` enumerates every statement block of every Go
file in every module by running `go tool cover -mode=set` over one file at a time. That instruments
syntactically, resolving no import and consulting no build context, so a Windows-only
file yields its block table on a Mac and lands in the denominator at zero. Verified
against a real profile: over the 418 files both a `go test -coverprofile` run and this
pass covered, the block sets were identical.

The **numerator** is what the CD job's Linux run entered, across every Go module's suite.
A file only another platform compiles stays in the denominator at zero, so the published
figure can only understate coverage, never overstate it.

## Pull requests

Pull requests are squash merged, so the title becomes the commit subject main
records. `.github/workflows/pr.yaml` runs three checks on every pull request, and one
push reports all three:

- The title is a conventional commit subject, `<type>(<scope>): <description>`,
  with the scope and a `!` optional. The types are `build`, `chore`, `ci`, `docs`,
  `feat`, `fix`, `perf`, `refactor`, `revert` and `test`. The description keeps
  the lowercase imperative this repository writes, with no trailing period, in 100
  bytes at most. `fix(proofread): keep the key stable` passes; `Add git hooks.`
  does not. Check one with `magus run pr-title . -- "<title>"`.
- A scope names projects the change affects, joined by commas with no spaces:
  `fix(proofread,embed): ...`. A project is named by its last path segment, the
  root as `magus`, or by its whole path when two projects end alike. A title names at
  most three, then `...` for the rest, and the description says what changed in each
  one the title left out. A change that affects every project takes `kitchen-sink`
  alone. Leave the scope out otherwise.
- The title and description follow the proofread rules (`pr-description`). The description
  opens with what the change set out to do and why, says what it changes in meaning
  rather than files, gathers what a reviewer should weigh under Considerations (three
  bullets at most), lists unfinished work as `- [ ]` tasks under a closing Next section
  that holds nothing else, keeps its claims next to their evidence, and describes the situation rather than a person or the earlier code.
  The guard's `pull-request-text` rule runs the same checks when a description is posted.
  The shape, the claim and tone rules, and the decisions they take are in [Writing rules](https://github.com/egladman/magus/blob/main/docs/conventions.md#writing-rules),
  and each rule has a [page](https://github.com/egladman/magus/blob/main/docs/reference/proofread/index.md). Check a draft with
  `magus run pr-description . -- "--title=<title>" "--body=<body>"`.
- A changelog fragment belongs to a change a magus user notices. One is owed
  when the diff changes a public API lock (`internal/commands/testdata/api.lock`,
  `internal/commands/testdata/api-go.lock`, `std/gen/std-api.lock`,
  `internal/interp/bindings/testdata/magus-api.lock`) or a page under
  `internal/config/gen/` or `docs/reference/codes/`, and when the title is marked
  breaking with `!`. Any other change may carry a fragment and never owes one;
  most add none. Check a branch with
  `magus run pr-changelog . -- "<title>"`.

**Fragments.** The entry is its own file, `changes/unreleased/<branch>.md`: a
`### <group>` heading and one entry, exactly as it reads in the changelog.
There is no changelog file to edit: concurrent pull requests add different files
and never touch a shared one. The docs changelog page renders the fragments and
the release manifests (`magus run changelog-page docs`), and cutting a release
folds the fragments into its manifest. `changes/README.md` has the format, and
`magusfiles/release/changelog.buzz` is its one parser; a malformed fragment or an unknown
group fails the check.

Your branch's own commits are squashed away, so they keep the lowercase
imperative style with no prefix. The guard judges an agent's commit subject, and
applies the title rule only to commits made directly on `main`. No git hook runs
on your own commit. `magus run git-hooks-remove:rw .` deletes the `commit-msg`
shim an earlier checkout installed. To add a hook, see
[Your own hooks, in Buzz](https://eli.gladman.cc/magus/guides/integrations/git/#your-own-hooks-in-buzz).

## Workflow targets, not inline logic

The GitHub Actions workflow files are intentionally thin. Every meaningful
CI operation lives in a target in `magusfile.buzz` or in magus itself, not
in a workflow YAML step. The workflow orchestrates: it sets up the
toolchain, calls magus, carries magus's output to where the host wants it,
and uploads artifacts.

Concretely:

- **The workflow YAML** names jobs and steps, sets env vars, uploads
  artifacts, and holds thin provider glue: a few lines that redirect what
  magus printed into a file the host reads, such as `>> "$GITHUB_OUTPUT"`
  or `>> "$GITHUB_STEP_SUMMARY"`. Glue moves bytes. It never decides
  anything: no conditionals, loops, parsing or string
  building. If a step needs one of those, the work belongs in magus or a
  target, and magus should print the finished bytes.
- **magus and the magusfile targets** hold the actual work: which projects
  to fan out over, what to render, how to interpret drift. What a host
  consumes is rendered by magus in a provider-neutral shape, with `-o`
  choosing the encoding, `-o template=...` included.
- **A target that wants host-specific behavior** declares it via a charm
  (`gha`, `cd`, `rw`) rather than by sniffing the environment it runs in.

Why glue in the workflow rather than a target: the file names
(`$GITHUB_OUTPUT`, `$GITHUB_STEP_SUMMARY`) belong to the host, and a
redirect is the host's own interface for them. A target that wrote those
files had to read stdin, detect whether it was on a terminal, skip the
cache, and turn a charm into a write switch, and it made the plan job's
two magus invocations contend for one project lock. The CI plan step
(`.github/workflows/ci.yaml`) is the worked example: it computes the plan
once with `magus affected ci --plan`, renders it twice with `magus run
--stdin --dry-run -o 'template=...' < plan.json`, and redirects each render.
magus never learns either file's name, so a port to another CI system
rewrites the redirects and nothing else.

## Workspace references: the bare path

A project reference is a workspace-relative path written bare. That is the only
canonical spelling, in and out:

```sh
pkg/foo               # a nested project, measured from the workspace root
.                     # the project the cwd is in
./pkg/foo  ../foo     # measured from the cwd
```

Every command that takes a project argument accepts those, and every command that
prints a project prints the bare path, rendered via `types.ProjectLabel`, which reads the root
as the workspace directory's name rather than a bare `.`. What magus prints is
what magus takes, so nothing has to be rewritten between the two.

`project:pkg/foo` is a different grammar, not a second path syntax: it is the
kind-prefixed node reference the graph commands (`explain`, `query`, `path`)
use where kinds mix, alongside `target:` and `spell:`.

The `workspace://pkg/foo` scheme is DEPRECATED. It still parses, with a warning
(`internal/file/resolve.go`), so a ref written against it keeps resolving; it is
not taught or printed any more, and it never bought a reading the bare path did
not already have. Nothing renders it; `ProjectLabel` routes through
`types.ProjectRef{Path, Dir}`, so new rendering rules go on the struct's methods.

## Release-signing key rotation

magus trusts a KEYRING, not a key: `internal/selfupdate/release-keys.json` lists
every Ed25519 public key a signature may come from, each with a state. Signing
uses exactly one; verification accepts any that is not revoked. The ring has
reviewable copies in `docs/gen/install`, the setup action, and the download
guide. `TestReleaseTrustAnchorMatchesInstallerAndCI` fails CI when the installer
or the action disagrees with the ring, and the docs project's `conventions`
target when the guide does not publish the active key. Never put a private Ed25519 seed in the repository or a release
artifact.

| state     | signs | verifies |
| --------- | ----- | -------- |
| `active`  | yes   | yes      |
| `standby` | no    | yes      |
| `retired` | no    | yes      |
| `revoked` | no    | no       |

The fingerprint is derived from the key (`KeyID`, the first 16 hex digits of its
SHA-256), never written down, so an entry cannot name a key it does not hold.

**A planned rotation, which is why the ring exists.** The old procedure was a
chain: ship a compatibility release signed by the current key that embeds the
replacement. It only worked for someone who passed THROUGH that release, and
`SelectRelease` takes the newest by default, so anyone a version or two behind
jumped straight to a signature their binary had never been told to trust and was
stranded with no in-band way back. The rotation was correct on paper and skipped
exactly the people who most needed it.

Instead, ship the replacement as `standby` long before it signs anything:

1. Generate the keypair. Add the public half to `release-keys.json` as `standby`,
   and to the installer and setup action. Run the trust-anchor test.

   Rebuild with `--no-cache`. `release-keys.json` is embedded but matches none of
   the go spell's source globs, so an ordinary `magus run build` reports `cached`
   and leaves a binary carrying the old ring. Shell completions have the same gap.
2. Release normally, more than once. Every binary in the field now trusts a key
   that has signed nothing.
3. When you are ready, flip `standby` to `active` and the old entry to `retired`,
   and move the `MAGUS_SIGNING_KEY` secret to the replacement private key.
4. Run the **Release index** workflow. The served index is signed with the same
   key, so until it is re-signed `docs/gen/public/release/index.json.sig` still
   carries the old signature and `magus self update` refuses it. That workflow is
   manual precisely for this: a rotation, a corrected manifest, and a yank are the
   moments the index must change without a version being cut.
5. Drop a `retired` entry entirely once nothing you still need to verify was signed
   by it.

**Revoking a compromised key.** Set its state to `revoked` and delete it from the
installer and the setup action, then run the Release index workflow. Its
fingerprint is published in the signed index's `revoked[]`, and a client refuses
any signature from a listed key.

This is worth stating precisely, because it is easy to overclaim. Revocation only
works because the revoking index is signed by a DIFFERENT key (the standby one)
which an attacker holding the compromised key does not have. Signing a revocation
with the revoked key would prove nothing, so the client refuses an index that
revokes its own signer.

What it does NOT fix: an attacker holding the `active` key signs whatever they
like, and binaries trusting that key accept it until they see a revocation. The
residual hole is that the attacker can keep serving an OLD index carrying no
revocation. `expires_at` is what bounds that: past it the client refuses the file
rather than trusting a stale one, converting an indefinite compromise into a
denial of service, which is the right trade. It is 180 days, and nothing
republishes on a timer: `magus doctor` warns as the deadline approaches and the
Release index workflow is the remedy.

If the compromise is real, treat it as an incident rather than a procedure: stop
using the signing secret, publish the replacement binary and public key through an
independent trusted channel, and ask affected users to reinstall manually. Do not
describe that path as an automatic update.
