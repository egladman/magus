---
title: What ships, and how a workspace owns it
order: 6
page_type: overview
description: What the magus binary carries (spells, guard rules, hook scripts, skills), how to copy each out or set it, what wins when a workspace and the binary disagree, and how magus tells you a copy has fallen behind.
tags: [overrides, spells, guard, skills, harness, workspace, policy]
---

# What ships, and how a workspace owns it

The binary carries a working baseline: spells, guard rules, hook scripts and
skills. A workspace can use all of it untouched. It can also copy any spell out
of the binary and run its own version, set any built-in guard rule's strictness
by name, and add rules of its own. Each is a declaration a reviewer reads in a
diff. Nothing is overridden because a file happens to exist.

## The three moves

| Shipped      | A workspace's move                   | Why                                                                                      |
| ------------ | ------------------------------------ | ---------------------------------------------------------------------------------------- |
| a spell      | fork it: copy out, declare, edit     | it is Buzz you can read, and a tool or an agent host changes faster than a magus release |
| a guard rule | set it by name; add your own         | the rules are the same everywhere because they come from one binary; you say how strict  |
| a skill      | leave it; write a local skill beside | a shipped skill is true in every workspace, so an edit is a local rule in the wrong file |

## Fork a spell

Every spell the binary carries can be copied out of it, with no network:

```sh
magus spell ls magus/spell                                        # what this binary ships
magus spell pull magus/spell/go spells/go                         # a toolchain spell
magus spell pull magus/spell/cursor/harness spells/cursor/harness # an agent host's wiring
```

The copy's `spell.buzz` opens on a `// magus:origin` line naming the artifact it
came from. `pull` prints the `magus.yaml` entry that puts the copy to use, and
never writes it:

```yaml
spells:
  magus/spell/go:
    path: spells/go
```

The import in the magusfile does not change. With the entry, the copy replaces
the shipped spell everywhere its name is used. Without it the copy is never
read, and a workspace spell that carries a shipped spell's name with no entry is
an error ([MGS1002](../reference/codes/magusfile/MGS1002.md)). The copy is
yours: keep the spell contract and edit the rest.

The `spell-overrides` check in `magus doctor` reads the origin line and says
when the shipped spell has changed since you pulled, or when your copy is
identical to it and the entry can go. Merging is left to you.

An agent host's hooks, tool names and skill directories are a harness spell, so
this is also how a workspace changes its hook wiring. After editing, run
`magus describe harness <id>`, merge what it prints, and run
`magus agent harness verify`.

## Set a guard rule

The guard's built-in rules are compiled, so there is nothing to copy and no way
to fork one. `magus describe rules` lists them with their defaults, and the root
magusfile sets any of them by name:

```buzz
magus\guard.profile("standard");
magus\guard.builtins({
    "stage-all": "advise",
    "read-navigation": {"decision": "deny", "lines": 120},
});
```

- `profile` picks a level for the rules that watch a session's cost: `off`,
  `light`, `standard` or `strict`. Unset is `light`.
- `builtins` sets one rule to `deny`, `advise` or `off`, with its parameters.
  A rule named here overrides the level's setting for it.
- A name no rule carries, or a value outside the three, stops the load and names
  the nearest rule.

Keep the reason beside the setting. A count and a date let the next reader check
whether it still holds.

## Start from reference rules

This does not exist yet. The shipped spells give a workspace a canonical copy to
start from; Buzz guard policy has none.
[ADR 0062](../decisions/0062-analyzers-live-outside-the-binary.md) puts reference
guard rules in a guardrule library. That library is not built. Until it is, write
your own rules.

## Add rules of your own

```buzz
magus\guard.shell({
    name: "no-curl-prod",
    decision: "deny",
    program: "curl",
    args: ["https://prod.example/health"],
    reason: "Use staging.",
});
magus\guard.session(judgeSession); // who may act, wherever this workspace's sessions go
magus\guard.command(judge); // house style for calls that change this workspace
magus\guard.spawn(judgeSpawn);
magus\guard.write(judgeWrite);
```

A workspace rule only strengthens. It can refuse what the built-ins allow and it
cannot allow what they refuse; loosening a built-in is `builtins`, by name.

A person adds rules for every workspace they open with `user.guard_policy` in
their own `magus.yaml`. Those run last and only add.

## What wins

The guard asks each source and keeps the strictest answer:

1. the built-in rules, at the level and settings the workspace declared;
2. the workspace's own rules, or those of the repository a call changes;
3. the person's own rules.

Each workspace declaration is read twice, from the committed magusfile and from
the working tree, and the stricter of the two applies. A tightening takes effect
when you save it and a loosening takes effect when it is committed, so an
uncommitted edit cannot loosen the rule that is judging it. A person's
`agents.profile` can raise the workspace's level and never lower it.

When the workspace's policy does not load, calls that change state are refused
until it does, and the refusal names the fix.

## Keep your own hook scripts

A hook script at a path magus manages always runs the copy the binary embeds. A
custom copy lives outside that directory, the host's configuration names it, and
it is yours to keep current. See
[guard templates](../guides/integrations/agents/guard-templates.md).

## Skills are not forked

`magus agent install <dir>` writes the shipped skills, each with a stamp.
`magus doctor` reports an edited one, `magus agent install --force` replaces it,
and the guard refuses the write. Put what is true only here in a local skill
beside them, under a name magus does not ship. When a local instruction turns out
to be true everywhere, send it upstream.

## What tells you a copy is behind

| You own               | The check                                                      |
| --------------------- | -------------------------------------------------------------- |
| a forked spell        | `magus doctor`, `spell-overrides`                              |
| a custom hook script  | its `magus-guard-template` line; `magus doctor`, guard wiring  |
| installed skills      | `magus doctor`, per install location                           |
| the `AGENTS.md` block | `magus agent install` prints a newer block when yours is stale |

## See also

- [Remote spells: overrides](../reference/remote-spells.md#overrides)
- [The guard](../guides/integrations/agents/guard.md)
- [The host wiring is yours](../design/judgment/the-host-wiring-is-yours.md)
- [Spells and skills](spells-and-skills.md)
