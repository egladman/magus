---
title: Splitting other work
description: Use magus jobs to split work that is not a refactor (a dependency upgrade one project at a time, a translation divided by page and heading, and a release checklist whose board is magus ls jobs).
tags:
  [
    jobs,
    magus job,
    dependencies,
    upgrades,
    translation,
    docs,
    release,
    checklist,
    write paths,
  ]
---

# Splitting other work

The [jobs guide](../jobs.md) splits a code change. The same commands split any
work whose pieces are files: each job names the files it may write, so two people
cannot quietly take the same slice, and `magus job reap` tells the person keeping
the list whether a piece is done. Three examples, each verified the way the first
page's are: the transcripts are compared byte for byte by
`cmd/magus/testdata/script/job_people_*.txtar`.

## A dependency upgrade, one project at a time

A shop has two projects, `api` and `web`, each pinning a library in its own
`deps.txt` and each with its own `test` target. The upgrade splits one job per
project, declared together in one stream:

<!-- golden: job_people_upgrade.txtar apply.out -->

```console
$ magus job apply --stdin <<'EOF'
{"api_version": "safetyscissors.job/v1alpha1", "id": "upgrade/api", "agent": {"instructions": "api runs left-pad 1.3", "worker": {"type": "resumed"}}, "paths": {"write": ["api/deps.txt"]}, "check": {"target": "test", "project": "api"}}
{"api_version": "safetyscissors.job/v1alpha1", "id": "upgrade/web", "agent": {"instructions": "web runs left-pad 1.3", "worker": {"type": "resumed"}}, "paths": {"write": ["web/deps.txt"]}, "check": {"target": "test", "project": "web"}}
EOF
created upgrade/api, declared, with 1 write path(s)
kind: write
model tier: bounded (rank 2), default: "the declared default" at magus/modeltiers
created upgrade/web, declared, with 1 write path(s)
kind: write
model tier: bounded (rank 2), default: "the declared default" at magus/modeltiers
```

Each job's check is that project's own test, so `api` passing says nothing about
`web`. Ana takes `upgrade/api` in her worktree and Ben takes `upgrade/web` in his,
each with `magus job exec`. Who holds what, from anywhere:

<!-- golden: job_people_upgrade.txtar holders.out -->

```console
$ magus ls jobs -o template='{{range .jobs}}{{.id}}  {{.checkout_root}}{{"\n"}}{{end}}'
upgrade/api  ~/src/ana
upgrade/web  ~/src/ben
```

Each bumps the pin and commits it before filing, runs `magus run test api` or
`magus run test web`, and exits the job with the run's ref, as on the first page. Whoever keeps the list checks each
piece:

<!-- golden: job_people_upgrade.txtar wait-api.out -->

```console
$ magus job reap upgrade/api
verified upgrade/api, recorded pass
its holder reports it ran magus run test api
postcondition check: verified (out<hex>)
footprint: where its diff since the checkpoint landed
  api/deps.txt:1-1
checkout ~/src/ana: kept after job upgrade/api ended: the fork adopted it rather than making it, so magus never removes it
```

and the whole set is done when every row reads `pass`:

```sh
for job in upgrade/api upgrade/web; do
  magus job reap "$job" > /dev/null || echo "$job is not done"
done
```

<!-- golden: job_people_upgrade.txtar ls-done.out -->

```console
$ magus ls jobs --all
JOB          HOLDER  STATE  MODEL    PATHS  PROOF     CHECK
upgrade/api  ana     pass   bounded  1      alone     magus run test api
upgrade/web  ben     pass   bounded  1      disjoint  magus run test web

not merged onto main: 2
  upgrade/api at 4482968: 1 commit(s) at 4482968 are on neither main nor an open change; open a change for 4482968, or merge it into an open change's branch, or state why it stays off: `magus job apply --stdin` with {"api_version":"safetyscissors.job/v1alpha1","id":"upgrade/api","left_unmerged":"<why>"}
  upgrade/web at c2385b8: 1 commit(s) at c2385b8 are on neither main nor an open change; open a change for c2385b8, or merge it into an open change's branch, or state why it stays off: `magus job apply --stdin` with {"api_version":"safetyscissors.job/v1alpha1","id":"upgrade/web","left_unmerged":"<why>"}
in flight: never fetched; `magus queue ls --provider <provider> --base <branch>` reads the open changes
```

A job holding `upgrade/api` that also changed web's `deps.txt` would not pass: wait
holds every changed line to the job's write paths.

## Translating pages without sharing one

Two translators divide a docs site by page. The repository marks Markdown with git's
Markdown diff driver, which is what lets magus see headings inside a page:

<!-- golden: job_people_pages.txtar site/.gitattributes -->

```text
*.md diff=markdown
```

Ana forks `fr/install` on the French install page and takes it in her worktree. Ben,
in his, claims the same page for the section he wants:

<!-- golden: job_people_pages.txtar refused.out -->

```console
$ magus job fork fr/upgrading --instructions 'upgrading section in French' --write-paths docs/fr/install.md --check 'lint .'
note: judging fr/upgrading's postconditions; a postcondition naming a symbol loads the symbol graph
note: judged fr/upgrading's postconditions in 0ms
[error] 1 problem:
  1. [MGS3032] paths.write[0]: fr/upgrading declares "docs/fr/install.md", and fr/install (running, updated 0s ago) already holds "docs/fr/install.md". Both are live and neither is the other's parent, child, or depends_on partner, so docs/fr/install.md has one owner unless the rows say otherwise. fr/install has touched none yet in it so far. fr/install has changed nothing under docs/fr/install.md
     hint: Claim `docs/fr/install.md#<declaration>` on both rows, add `--depends-on fr/install` to fr/upgrading, or fold fr/upgrading into fr/install; or the root narrows fr/install to what it has changed with `magus job write-paths fr/install --remove docs/fr/install.md`, which keeps its postconditions. Not granted: fr/upgrading wants docs/fr/install.md whole; a fork claiming only declarations fr/install has not touched is granted them
not checked:
  the symbol, claim, test, check and workspace checks and the write proof: not run, since this fork already contends with a live job; fork again once it does not
```

Refused, with no row written: the page is held in another checkout, so it has one
owner until the rows say otherwise. The refusal names the ways out. They split the
page by heading, which narrows Ana's job and declares Ben's in one stream:

<!-- golden: job_people_pages.txtar apply.out -->

```console
$ magus job apply --stdin <<'EOF'
{"api_version": "safetyscissors.job/v1alpha1", "id": "fr/install", "agent": {"instructions": "install page in French", "worker": {"type": "resumed"}}, "paths": {"write": ["docs/fr/install.md#Installer"]}, "check": {"target": "lint", "project": "."}}
{"api_version": "safetyscissors.job/v1alpha1", "id": "fr/upgrading", "agent": {"instructions": "upgrading section in French", "worker": {"type": "resumed"}}, "paths": {"write": ["docs/fr/install.md#Mettre à jour"]}, "check": {"target": "lint", "project": "."}}
EOF
updated fr/install, still running:
  paths.write +docs/fr/install.md#Installer -docs/fr/install.md
created fr/upgrading, declared, with 1 write path(s)
kind: write
model tier: bounded (rank 2), default: "the declared default" at magus/modeltiers
```

The part after `#` names a heading the diff driver matches. Once Ben takes his job,
the board shows the shared page and why it is not a conflict:

<!-- golden: job_people_pages.txtar ls.out -->

```console
$ magus ls jobs
JOB           HOLDER  STATE    MODEL    PATHS  PROOF     CHECK
fr/install    ana     running  bounded  1      alone     magus run lint .
fr/upgrading  ben     running  bounded  1      disjoint  magus run lint .

overlaps
  fr/install and fr/upgrading claim common ground
    fr/install: docs/fr/install.md#Installer
    fr/upgrading: docs/fr/install.md#Mettre à jour
    claims: disjoint (different declarations of one file: an integration order, not a wait)
    footprints: disjoint

in flight: never fetched; `magus queue ls --provider <provider> --base <branch>` reads the open changes
```

When each exits, `magus job reap` places every changed line under the heading it
landed in, and a line in the other translator's section is named as a violation.

## A release checklist

Each item on a release checklist is a job whose postcondition says what done means. A postcondition
needs no target: `paths` postconditions read the diff and the tree.

<!-- golden: job_people_release.txtar apply.out -->

```console
$ magus job apply --stdin <<'EOF'
{"api_version": "safetyscissors.job/v1alpha1", "id": "release-1.3/changelog", "agent": {"instructions": "CHANGELOG.md has a 1.3 section", "worker": {"type": "resumed"}}, "paths": {"write": ["CHANGELOG.md"]}, "postconditions": [{"id": "changelog", "kind": "paths", "expect": "changed", "paths": ["CHANGELOG.md"]}]}
{"api_version": "safetyscissors.job/v1alpha1", "id": "release-1.3/notes", "agent": {"instructions": "release notes exist for 1.3", "worker": {"type": "resumed"}}, "paths": {"write": ["notes/1.3.md"]}, "postconditions": [{"id": "notes", "kind": "paths", "expect": "present", "paths": ["notes/1.3.md"]}]}
EOF
created release-1.3/changelog, declared, with 1 write path(s)
kind: write
model tier: bounded (rank 2), default: "the declared default" at magus/modeltiers
created release-1.3/notes, declared, with 1 write path(s)
kind: write
model tier: bounded (rank 2), default: "the declared default" at magus/modeltiers
```

Two people take an item each in their own worktree. The changelog gets written and committed
before its holder exits. The notes are blocked on numbers that do not exist yet, so their holder says so on the
way out instead of pretending:

<!-- golden: job_people_release.txtar exit-notes.out -->

```console
$ magus job exit release-1.3/notes --stdin <<'EOF'
{"api_version": "safetyscissors.job-result/v1alpha2", "changed_paths": [], "unresolved": {"risks": ["the notes need the final benchmark numbers"]}}
EOF
exited release-1.3/notes, recorded exited, with its result filed. Whoever forked it verifies with `magus job reap release-1.3/notes`
```

The holder stays bound to the item's write paths after exiting, as the note exit
prints on stderr says. A write outside them is denied until the release owner widens
the item or a wait ends it.

The board says both items came back, and nothing more:

<!-- golden: job_people_release.txtar ls-exited.out -->

```console
$ magus ls jobs
JOB                    HOLDER     STATE   MODEL    PATHS  PROOF     CHECK
release-1.3/changelog  changelog  exited  bounded  1      alone     -
release-1.3/notes      notes      exited  bounded  1      disjoint  -

not merged onto main: 1
  release-1.3/changelog at 7b9e9dc: 1 commit(s) at 7b9e9dc are on neither main nor an open change; open a change for 7b9e9dc, or merge it into an open change's branch, or state why it stays off: `magus job apply --stdin` with {"api_version":"safetyscissors.job/v1alpha1","id":"release-1.3/changelog","left_unmerged":"<why>"}
unresolved risks, which stop nothing: 1
  release-1.3/notes: "the notes need the final benchmark numbers"
in flight: never fetched; `magus queue ls --provider <provider> --base <branch>` reads the open changes
```

Coming back is not being done. The person cutting the release checks each item:

<!-- golden: job_people_release.txtar wait-changelog.out -->

```console
$ magus job reap release-1.3/changelog
verified release-1.3/changelog, recorded pass
postcondition changelog: verified
footprint: where its diff since the checkpoint landed
  CHANGELOG.md:3-6
checkout ~/src/changelog: kept after job release-1.3/changelog ended: the fork adopted it rather than making it, so magus never removes it
```

<!-- golden: job_people_release.txtar wait-notes.out -->

```console
$ magus job reap release-1.3/notes
rejected release-1.3/notes
  job release-1.3/notes is not read-only and the result claims no changed paths at all
  nothing in the diff since 5f6b136f2721af3fb8a117fbf824b24a3a78b059 is inside its write paths (notes/1.3.md)
  postcondition "notes": nothing matching "notes/1.3.md" is in the tree, so this postcondition is unmet
release-1.3/notes is running again and holds its write paths again for its rework
postcondition notes: rejected
footprint: no line changed since the checkpoint
unresolved risks its holder reported
  the notes need the final benchmark numbers
holder: working
```

Exit 1, every unmet rule named, and the risk repeated where the person deciding
reads it. The rejected item is running again, holding its write paths for the rework;
had another job taken one of them meanwhile, it would stay exited and the wait would
name that job. The board is the checklist:

<!-- golden: job_people_release.txtar ls-board.out -->

```console
$ magus ls jobs --all
JOB                    HOLDER     STATE    MODEL    PATHS  PROOF     CHECK
release-1.3/changelog  changelog  pass     bounded  1      alone     -
release-1.3/notes      notes      running  bounded  1      disjoint  -

not merged onto main: 1
  release-1.3/changelog at 7b9e9dc: 1 commit(s) at 7b9e9dc are on neither main nor an open change; open a change for 7b9e9dc, or merge it into an open change's branch, or state why it stays off: `magus job apply --stdin` with {"api_version":"safetyscissors.job/v1alpha1","id":"release-1.3/changelog","left_unmerged":"<why>"}
unresolved risks, which stop nothing: 1
  release-1.3/notes: "the notes need the final benchmark numbers"
in flight: never fetched; `magus queue ls --provider <provider> --base <branch>` reads the open changes
```

The release waits until every row reads `pass`. An item nobody finishes ends with
`magus job exit <job>`, recorded `no_return`, so the board never shows a skipped item
as a finished one.
