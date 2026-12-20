### Changed

- **Server stop drains accepted work.** The process API replaces
  `/proc/v1/shutdown` with `/proc/v1/drain`. For an older server, pause
  submissions, inspect `magus server status`, and use its original build to
  stop it after work finishes. If a forwarded command loses its reply after
  dispatch, check the job before retrying. Magus no longer runs it again locally.
- **Job store upgrades wait for active jobs.** Starting with store version 11,
  finish live jobs with the original build before migrating the store.
  Drain older writers before upgrading. A compatible update keeps the same
  ledger format.

- **Breaking: job results use `unresolved.risks`.** File `safetyscissors.job-result/v1alpha2` with `{"unresolved":{"risks":[]}}`. Go callers use `Unresolved.Risks` on results and verification status. Follow-ups stay separate. The console API reserves the former field number.

- **Breaking: gopherbuzz caps all nesting at 1024 levels, not parentheses at 200.**
  Lists, maps, objects, prefix operators, `if`, `match`, functions, blocks, types and
  operator chains share one counter, which interpolation holes continue. A deeper source
  is refused with `expression nested too deeply (limit 1024)` and the construct, instead
  of overflowing the Go stack.
- **Breaking: the `buzz_unsafe` build tag is removed.** It swapped in unchecked instruction fetch and value access and turned the JIT off, and no target built it. `buzz_safe` and the default build are unchanged. Drop `-tags buzz_unsafe` from any build line.
- **Describe accepts every noun as a read.** Singular and plural spellings now share the command tree\u0027s read classification, including `describe module` and `describe spell`.
- **`splice\remove` takes a directory the same plan empties.** As with Go's `os.Remove`,
  the plan must remove or move away every entry under it, untracked ones included, and
  remove each nested directory by name. Otherwise it refuses with
  [MGS1083](https://eli.gladman.cc/magus/reference/codes/magusfile/MGS1083/), naming up to
  five entries. `removesDirs` lists them, deepest first.
- **A refusal carries its own code.** `Refusal.code` names a refusal a caller can catch in
  `plan.refused`, and `splice\apply` fails with that code when every refusal shares it.
- **Breaking: removing an absent path is refused.** `splice\remove` of a missing path is
  refused with [MGS1084](https://eli.gladman.cc/magus/reference/codes/magusfile/MGS1084/).
  `RemoveOptions{ allowMissing = true }` keeps the old answer, reported in `already`.
- **Breaking: `Plan.pruned` is gone.** The implicit prune was never built, and nothing
  removes a directory a plan does not name. `removesDirs` takes its place.
- **Breaking: Buzz generation requires an explicit module for child packages.** Set `config.module` on the package or override it on each type. An empty module bundles the type where it is reached. Missing child modules now report the configuration key to set. The top-level module no longer supplies a derived child namespace.
- **Go callers of `libs/image` now supply the document identity.** Pass an
  `image.SBOM` with `NamespacePrefix` and `Tool` before the output path in
  `WriteSBOM`. Set `Provenance.BuildType` when calling `WriteProvenance`.
  Magus supplies the same values it used before. The Buzz API is unchanged.
- **Breaking: the activity API calls background command completions and review notices `KIND_SERVER_ACTIVITY`.** It replaces `KIND_JOB` at wire number 2.
- **Breaking: `libs/spell` is its own Go module.**
  An outside importer requires `github.com/egladman/magus/libs/spell`.
  The import paths stay the same, and the module joins the root through a
  `replace` directive. magus is pre-1.0, so the root module keeps no copy.
- **The OCI client no longer reads `MAGUS_OFFLINE` itself.** Magus checks it
  before each registry and token request. Other users of `libs/oci` can set
  `Client.CheckRequest` to enforce their own network policy. A client with no
  check permits requests.
- **The architecture review skill places each concept, not each package.** A package
  that only half fits its destination is split or regrouped by concept, and each split
  is checked for cycles. The parent is questioned too, nesting follows the concepts,
  names come from the workspace's glossary, and options come as picks.
- **Breaking: Go callers use server activity names.** Go callers replace `journal.CallKindJob` with `journal.CallKindServerActivity` for server completions and review notifications. Existing `"job"` records keep their meaning. The scheduler, inline review checks and catalog history replace `recorder.LastJob` with `recorder.LastServerCompletion` to look up a command in one workspace when several workspaces share a trail.
- **Breaking: each skill installs once.** `magus agent install` writes one
  directory per skill. Read `SKILL.md` first and follow its links into
  `reference.md`. Remove `--skill-form` from scripts and `form` from
  `HarnessSkills`. 
- **Harnesses declare only the paths they read.** `magus\workspace().skills()` returns one entry per name. Drop
  `SkillsOptions.form` and `Skill.form` from callers. The `SkillForm` enum
  is gone. Model tiers still select how much guidance a worker receives.
  `MAGUS_AGENT_EVAL_VARIANTS` now defaults to `installed`.
- **Breaking: `layout.Tree` draws a whole tree.** `Tree(branches, ascii, guide)` takes a
  pre-ordered list of `layout.Branch` values and returns one `termkit.Line` per branch.
  Use `layout.UnicodeGuides` or `layout.ASCIIGuides` for individual prefixes according to locale. In Buzz,
  `layout\tree(i, n: 3, ascii: true)` becomes
  `layout\tree(layout\pathNodes(paths), ascii: true, guide: termkit\sgr_dim())`.
- **Every tree magus draws uses one 4-column glyph set.** It is `├── ` `╰── ` `│   ` in
  Unicode and `|-- ` `` `-- `` `|   ` in ASCII. The band's failure and wait trees widen by
  two columns, and `magus graph --tree` and the server status tree close a branch with
  `╰──` instead of `└──`.
- **The band draws its trees in ASCII outside a UTF-8 locale.** It already did so for its
  spinner.
- **`magus graph --tree` names why it stops.** A project reached again ends in `(cycle)`
  when it is its own ancestor and `(repeat)` otherwise, in place of `(visited)`.
- **Find an existing home for code and tests.** The architecture and
  test design skills show how to check owners, suites and assertions.
  At job fork and scope expansion, the planner suggests existing suites.
  On request, audit one directory for existing code and test candidates
  or compare test relationships at two pinned revisions.
