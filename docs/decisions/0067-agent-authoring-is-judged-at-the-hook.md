---
title: "ADR 0067: agent authoring is judged at the hook"
order: 67
description: "The agent-authoring rule refuses an agent writing a workspace file outside splice. Pull request 1051 first enforced it twice, at the hook and inside every standalone Buzz process, and the runtime half refused magus's own build and CI scripts. The rule is now judged only at the hook, over the line an agent types and over what that line's inline and scratch Buzz programs start and write. magus measures those spawns and writes onto the command request, and the built-in reads the measures. Amended 2026-12-06: each spawned command meets the typed line's whole judgment, and an uncommitted workspace script is read."
tags: [adr, decision, guard, agents, buzz, splice]
status: accepted
date: 2026-12-01
---

# ADR 0067: agent authoring is judged at the hook

## Context

[ADR 0013](0013-the-guard-denies.md) row G2 recorded scripted writes that the guard did
not judge by their effect: more than 30 `python3 - <<EOF` rewrites over 20 files passed
where the same edit typed inline was denied. Pull request 1051 closes the rest of that
gap with the `agent-authoring` built-in. It refuses an agent creating or replacing a
workspace file outside splice, from a host write tool or from a shell line, and names
splice or a declared target instead.

The first version of 1051 also enforced the rule at run time, in every standalone Buzz
process:

- `std.AuthoringChildContext` refused any child that `proc\exec`, `os\execute` or
  `magus\cmd` started outside a target run, unless the sandbox policy could be narrowed
  to a read-only workspace by `sandbox.Policy.ForAuthoringChild`.
- `EditGrade.Buzz` made the edit judge refuse every Buzz fs write into the workspace
  outside a target or splice, with the same rule name.

Neither check knew whether an agent was involved. Both refused a person's script and a
CI step exactly as they refused an agent:

- `sandbox.mode` defaults to off, so no policy is on the context and every child was
  refused. go-build's stamp runs `magus buzz -e` with the go spell's `mgs_getScopes`
  (`hack/policy/stale.buzz`), and its `go list` child was refused, so the branch could
  not build itself.
- CI run 46740337076 failed `doctor` on hack/ci/run-with-harnesses.buzz, since removed, with the same
  refusal, and `advice` with 13 failed advisors.
- `ForAuthoringChild` requires landlock. Every host without it, macOS included, refuses
  the child with MGS2012 even when a policy is present (the sandbox module's
  landlock_other.go, which the macOS launch has since replaced).
- `magus\guard.builtins({"agent-authoring": "off"})` did not turn the runtime half off,
  since that half never consulted the workspace's settings.

The hook is the one place that knows an agent is acting: the host calls it for an agent's
tool call, and for nothing else.

## Decision

### 1. The rule is judged at the hook alone

`AuthoringChildContext`, `authoringHookControl` and `ForAuthoringChild` are deleted with
their call sites, and so are `Request.runtimeAuthoring`, `EditGrade.Buzz` and the splice
marker (`gradedAuthoring`, `EditGrade.Splice`, `std.GradingSplice`) that existed only to
exempt splice from the runtime half. A standalone Buzz process starts children and writes
files as it did before 1051. The edit judge keeps grading a Buzz fs write against the
lease as `edit-ungraded`, which is older than 1051 and unchanged.

At the hook, `agent-authoring` judges, in order:

1. a host write tool aimed at a workspace file;
2. the shell line the agent typed (`directAuthoringCommand`);
3. what the line's Buzz programs start and write (`buzzAuthoringCommand`).

A Buzz program counts when the line carries it inline, as `magus buzz -e` or on stdin,
or runs it from a file no commit reviewed: one outside the workspace, or one inside it
that is untracked or changed since its checkout's last commit (amended 2026-12-06). A
workspace script committed as it stands was reviewed in the diff, as
`interpreter-script` already treats it.

### 2. What magus measures

The measures sit on `types.CommandRequest`, so a workspace's `magus\guard.command` rule
and a person's `user.guard_policy` read the same values the built-in reads:

- `Spawns`: each call a program makes to `proc\exec`, `proc\shell`, `magus\cmd`,
  `vcs\cmd` or `os\execute`. Each `CommandSpawn` carries its `Call`, the `Line` spelled
  from literals (or `Computed` when the argv is built at run time), the absolute `Writes`
  its redirects, patches and writing commands name, the `Unplaced` destination words only
  the shell can place, and `Unclassified` when the program's writes cannot be settled.
- `Writes`: each destination a program's fs writers (`writeFile`, `writeFileAtomic`,
  `writeLines`, `appendFile`, `mkdirAll`, `remove`, `removeAll`, `chmod`, `trimOldest`,
  `copyFile`, `copyDir`, `symlink`, `rename`) name. Each `CommandWrite` carries its
  `Call` and absolute `Path`, or `Computed` when the destination is built at run time.

`vcs\cmd` picks its backend at run time, so the measure spells it as `git`, the backend
whose verbs the guard's rules know. On a jj, hg or sl workspace such a line is judged by
git's reading.

The calls are read from the program's parse, not a text match, so an aliased, flat or
selective import and a constant argument are read as what they bind (amended
2026-12-06). Each spawned line also meets the typed line's whole judgment; section 4
says how.

### 3. Every refusal says how to do it properly

The built-in refuses what it cannot verify before the line runs. Each refusal carries a
code, names the call and the path where known, and lists the remedies in order on its
first line, since a host shows a denial's first line:

| code    | refuses                                                       |
| ------- | ------------------------------------------------------------- |
| MGS3065 | a command started from a computed argv                        |
| MGS3066 | an fs write to a computed destination                         |
| MGS3067 | a program whose workspace writes cannot be classified         |
| MGS3068 | a workspace file written outside splice                       |
| MGS3069 | a destination named through a shell variable, such as $TMPDIR |

The remedies, in order: write the path or argv as a literal; for a workspace edit, use
splice; for generated output, run the target that declares it; for a write outside the
workspace, use a literal temp path. MGS3069 names the variable and, when the guard's
environment holds it, the full path to write instead. A `cp`, `install`, `ln`, `tee`,
`touch`, `truncate` or `dd` whose destinations are placed is classified by those
destinations, so one aimed outside the workspace passes, and so does a builtin that only
sets variables, such as `export`.

### 4. An agent's Buzz-started process shares the shell's judgment exactly

Amended 2026-12-06. A command an agent's Buzz program starts is judged by the same code
path as the same command typed into the shell. Before, a spawned line met only the line
rules (`evaluateLine`). The session, lease, push, focus and workspace command rules
never saw it, and a workspace rule written for a typed `git push` let a spawned one
through.

The hook now asks `Judge` about each spawned line as a typed call, in a dry run that
records nothing, as heredoc and copy writes already are. The spawned line gets its own
`CommandRequest`, so a workspace command rule reads it as a command of its own. The
first refusal names the call that starts it, under the `buzz-spawn` rule, with the
typed rule's own name in brackets. A spawned line's own programs are not read again.

`buzz-spawn` advises by default while the judgment is new; a workspace may set it to
deny. The line rules keep refusing a spawned line as they did.

The judgment stays at the hook, not at the moment `proc\exec` runs: a running Buzz
process still cannot tell an agent from a person, so section 1's reasoning holds.

### State

| item                                                                | enforcement                                                          | State     |
| ------------------------------------------------------------------- | -------------------------------------------------------------------- | --------- |
| spawns and fs writes read from the program's parse                  | `TestBuzzSpawnsSpellsLiteralArgv`, `TestAnAliasedFsWriterIsRead`     | done      |
| an uncommitted workspace script is read; a committed one is not     | `TestACommittedWorkspaceScriptIsNotRead`                             | done      |
| a spawned line meets the typed judgment, advising by default        | `BuzzSpawnSuite` in `internal/guard/started_call_test.go`            | done      |
| `buzz-spawn` refuses by default                                     | `internal/guard/builtin/builtin.go`                                  | not built |
| the runtime child and fs-write checks are removed                   | `std/checks.go`, `internal/sandbox/policy.go`                        | done      |
| spawns read from `magus\cmd`, `vcs\cmd` and `os\execute` too        | `internal/guard/request_test.go`                                     | done      |
| `Spawns` and `Writes` on the request, each carrying its call        | `TestTheRequestCarriesTheMeasures`                                   | done      |
| MGS3065 to MGS3069, each with its call, path and ordered remedies   | `BuzzMeasureSuite` in `internal/guard/request_test.go`               | done      |
| a `cp` to a literal path outside the workspace, and `export`, pass  | `TestACopyToALiteralPathOutsidePasses`, `TestSettingAVariablePasses` | done      |
| `magus\guard.builtins({"agent-authoring": "off"})` turns it all off | `refuse` reads the setting; no test pins the Buzz path               | done      |

### Principles checked

- [Measures in, verdicts out](../design/principles/measures-in-verdicts-out.md): the
  spawns and writes are measures on the request; the built-in is one reader of them, and
  a workspace rule can be another.
- [A harness is not an agent thing](../design/principles/a-harness-is-not-an-agent-thing.md):
  this departs from it on purpose. The rule is about an agent's authoring path, so it
  lives where an agent is identified, the hook, and a person's scripts are not held to it.
- [The outer harness stays outside](../design/judgment/the-outer-harness-stays-outside.md):
  the hook judges a call and refuses or passes it; nothing rewrites what the host sends.
- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md):
  magus's own build and CI scripts get no exemption; they pass because the runtime check
  is gone for every workspace. The one exempt line is a workspace's declared
  `checkout.fallback`, while the checkout it names holds no magus
  ([ADR 0064](0064-a-workspace-declares-how-its-magus-is-rebuilt.md)). Any workspace may
  declare one, and the rule reads no module path, so it is no privilege of magus's own.
- [Delete before you add](../design/principles/delete-before-you-add.md): the fix
  deletes the runtime half instead of allowlisting magus's own steps.

## Alternatives

### Allowlist magus's own build steps

Exempting `mgs_getScopes`, the stale probe and the CI scripts would have made the branch
build. It lost because every consumer's scripts meet the same refusal with no allowlist,
which is the privilege [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md)
forbids. It reopens if a runtime signal ever tells an agent's process from a person's.
The declared `checkout.fallback` exemption is not this allowlist: each workspace names
its own line in its own `magus.yaml`.

### Confine standalone children read-only

`ForAuthoringChild` was that design. It lost on three counts measured on this branch:
no policy exists when the sandbox is off (the default), landlock is absent on macOS so
the child is refused with MGS2012, and the children that real scripts start (`go list`
with its build cache, nested `magus` runs) write. It reopens if kernel confinement exists
on every supported host and the sandbox is on by default.

### Mark a target's descendants through the environment

A nested magus could learn from an environment variable that a target started it. It
lost because an agent can set the same variable on its own line, which reopens G2.

## Consequences

- magus's own build, `doctor` and `advice` run again on every host.
- An agent's inline or scratch Buzz program that computes a spawned argv or an fs
  destination is refused under `agent-authoring`; it spells the value as a literal or
  uses splice.
- A Buzz script committed to the workspace and run by an agent as it stands is not read
  by the rule. It reached the tree through splice or a reviewed diff. One the agent
  changed or has not committed is read like a scratch script.
- Each spawned line costs one more judgment of the hook's budget.

## Open questions

- Whether `magus\cmdAll`, whose commands are a list of objects, should be measured too.
- Whether `vcs\cmd` should be spelled with the workspace's own backend once the guard
  resolves it.
