---
title: The host wiring is yours
order: 2
description: magus owns the guard rules and the verdict; the part that knows your agent host is a template you copy and edit.
tags: [design, judgment, agents, hooks]
---

# The host wiring is yours

magus owns the guard rules and the verdict. It does not own an integration with
your agent host. The rules come from one binary and are identical everywhere;
the part that knows your host (which event field carries the command, which
reply channel reaches the model, what happens when the binary cannot be found)
is declared in a workspace-selected harness spell. Shipped spells provide a
starting point; a workspace can copy and adapt one without changing Magus.
Bootstrap installs the selected wiring, and verification reports drift.

The contract is small enough to hold in your head. `magus shell` takes
the thing to judge on stdin, either plain text or a payload keyed by FIELD
(`tool_input.command`, `file_path`, `prompt`), never by a host name or a tool
name. `-o template=` renders the verdict into whatever shape the host's reply
takes. A host's transcript is host wiring in the same way, beside its hook
payloads and its tool names: an adapter reads it and core never does
([A session belongs to no agent](../principles/a-session-belongs-to-no-agent.md)).

A layer that made every host work with no friction is what is being traded away
here, and it is worth being plain about the trade. Agent hosts change their
event shapes and hook names on their own schedule. A workspace whose
integration lives inside magus waits for a magus release to get unblocked; a
workspace that owns fifteen lines of shell edits them that afternoon. The cost
is charged up front: choose a harness and review its wiring. Bootstrap installs
that declared configuration; user-account plugin activation remains a separate
step owned by the person.

The second cost of such a layer is the one nobody sees until it matters. A
guard you did not wire is a guard whose failure mode you do not know. So the
failure mode is fixed, and it is the same on every host: a guard that cannot
judge a call refuses it. A magus.yaml the binary cannot read, a bad `MAGUS_*`
value, a crash, a timeout and a missing binary all end the same way. The one
call that passes is the workspace's own repair, the line that gets it a magus
that can judge again: the bootstrap for a checkout that builds magus from
source, `magus self update` for one that installs a release. The refusal names
it.

Fail-closed is the principle, not a fallback. A hook that fails open looks
exactly like a session with nothing to deny, and one session logged 2,158
failed hooks, every PreToolUse, Stop and UserPromptSubmit hook, while its
`./magus` was older than its magus.yaml; the host read each failure as a
non-blocking error, and no rule held. The wiring is where every failure is
visible, so the wiring enforces it, in each host's own blocking signal: an
exit 2 for Claude Code and Codex, `failClosed` for Cursor. magus answers its
own startup failure the same way, where it can still answer, and so does
`magus shell` when it cannot read its configuration or environment. The hook
glue, which a running magus interprets, reads the same declarations when the
magus it asks crashes. A missing binary leaves nothing to name the repair, so
every host refuses that call outright, the repair with it, and the OpenCode
plugin, which no magus runs, refuses a crash the same way rather than keep a
second parser of repair lines in its wasm. A stop is the
one event a failure lets through, loudly: refusing it would send the agent
back to work no rule can judge, and ending is the act that leaves nothing
unjudged behind.

Whoever runs the guard should be able to read what it does and repair it
without us.

The same holds for credentials: the guard is a seatbelt, not a boundary against
a process running as you, which can read any file magus can. So the guard
refuses what an agent should not do, and magus separately enforces every layer
it can prove, a planted token file that cannot grant more than a mint, a token
that never mints a wider one, rather than claiming a sandbox it does not have
([Tokens and grants](../../concepts/tokens.md#trust-model)).

## Consent belongs to one action

When a command discovers executable code or gives it lasting authority, tell
the person what will run, under whose permissions, and what will change.
Ask before the first execution. A preview must leave that code inert.

Choosing a path identifies a file. It says nothing about who produced the
bytes. For a [local update](../../guides/setup.md#local-builds), even asking
for the version runs the candidate. An unattended installer therefore needs
an approved digest as well as consent to replace the executable. Never let
a workspace grant itself that approval through its own configuration.

Apply the same question when installing a hook or loading a plugin. Which
decision gives this code permission to run again? Put the check there.
A prompt on every invocation of an already approved tool teaches people
to dismiss the prompt.

## Enforced by

- The `hostagnostic` linter fails the build when a host's NAME appears in code
  anywhere but a path on disk.
- The `hostvocab` linter fails the build when a host's word for a tool appears
  as a string literal in guard code at all, so a lookup table is no cheaper
  than a switch. The activity-event tool labels are magus's own vocabulary for
  that reason, chosen by which flag the wrapper passed.
- The `magus-guard-coverage:` line each template carries feeds a parity gate
  that fails when a host was never asked about a decision the contract grew.
- `TestFailOpenArmsAnnounceThemselves` fails the build when a template's arm
  for a call no magus judged stops refusing it and saying so.
- Each harness spell's tests fail when a hook entry it renders can exit
  without the host's block, and the `hook_fails_closed_*` testscripts run the
  rendered wiring against an unreadable magus.yaml, a bad `MAGUS_*` value and a
  missing binary.

## Good

The verdict is keyed by field, and the template owns the host's reply shape:

```sh
printf '%s' "$payload" | magus shell -o template='{{.decision}}: {{.reason}}'
```

## Bad

```go
switch tool {
case "Read", "Bash":
    return judgeShell(input)
}
```

A branch on one host's tool names is a per-host branch in everything but
spelling. The name check cannot see it, and the next host that calls the tool
something else is silently unjudged.

## See also

- [The outer harness stays outside](the-outer-harness-stays-outside.md)
- [A session belongs to no agent](../principles/a-session-belongs-to-no-agent.md)
- [Agents guide](../../guides/integrations/agents/session-load.md)
