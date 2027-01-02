---
title: "push-unverified: a push or `gh pr create` at a commit no green gate or passing narrow run covers"
description: "A deny rule by default: it refuses a push or `gh pr create` at a commit no green gate or passing narrow run covers, and names what to run instead."
tags: [guard, rules, push-unverified, deny]
---

# push-unverified

A deny rule by default: it refuses a push or `gh pr create` at a commit no green gate or passing narrow run covers, and names what to run instead.

## What it catches

A push or `gh pr create` at a commit no green gate or passing narrow run covers.

## Why

The advisory this replaced fired on EVERY push, having read nothing: it told a caller who had just gated and a caller who had never gated the same sentence, which is a toll rather than a reminder. This one reads the run log, so the finding is a fact: which invocations ran the gate, which commit each was built from, and how it finished. That is what makes stopping the call legitimate here where the rest of this tier only advises. It matches on the COMMIT and not the exact tree, deliberately: an exact match would expire on the first comment typo after a green run, which is the delta the cadence already says to push, and a rule that fires there is one people route around. A full local `affected ci` takes the machine's whole build budget while the pull request's CI runs the same gate, so narrow runs count as evidence too. A gate whose only failures are a tool or service this host lacks (MGS3003, MGS3004), such as a stopped docker daemon, records those targets as could not run here rather than failed. Its push passes, and the verdict names each target PR CI owes. With no green gate at the commit, and none there that failed, the push passes when every file it changed since the newest ancestor with a passing `ci` (with none, since the merge base with the base ref) is covered: a passing run, recorded in this checkout's output store, of a target whose declared inputs hold the file, that read the file as the pushed commit holds it. A narrow `go-test -- -run ...` counts, and a file-scoped `lint -- <files>` covers the files it names. A generated output no target reads is covered by the run that wrote it: a passing run of a target whose declared outputs hold the file, with the file as the pushed commit holds it. A Go file this host does not build, by file name or build constraint, can never be covered here: it passes, and the verdict names it as built only on its platforms and left to CI. Any other file no passing run covers refuses the push, and the refusal names each one with the narrow run that would cover it. `gh pr create --head <branch>` is graded at the commit that branch names, at the remote when it holds the branch, and never at the checkout's own. A head nothing here resolves is refused. A fork's `me:topic` is read as the local `topic`. Opened after a push of another branch on the same line, it is refused: that push's gate does not cover it. A session no job lease binds is the orchestrator. It used to be asked, and two pull requests went out with no local gate because the rule only asked, so it is now refused with the narrow runs and the gate named: `magus affected ci`, which waits for the build budget itself. Opening a pull request with `gh pr create` meets the same gate at the head commit. A session bound to a lease is a worker, and workers do not publish: its refusal also sends the commit to the orchestrator. A push that follows a commit, merge, cherry-pick, am, rebase, reset or pull on the same line (git, hg, sl or jj; joined by `;`, `&&`, `||`, a newline or a subshell) is denied for everyone: the revision is read before the line runs, so a gate recorded at that HEAD says nothing about the commit that goes out. Run the commit alone and push in the next call, where the push is graded at the real HEAD. A person who skips the gate on purpose types `magus job grant --commit <commit> push-unverified --reason "..."`: a push or `gh pr create` of that commit, and of no other, then passes, and the verdict names who waived it, when and why. A revoked waiver covers nothing.

## Default and override

By default this rule takes the decision `deny`. A workspace sets it by name, in its root
magusfile, to `deny`, `advise` or `off`:

```buzz
magus\guard.builtins({"push-unverified": "advise"})
```

A loosening takes effect once it is committed; a tightening applies at once.

## Seeing it

A verdict names its rule in brackets, which is how you got here:

```text
deny [push-unverified]: ...
```

A workspace that sets this rule to `advise` sees `advise [push-unverified]: ...` instead.

`magus describe rule push-unverified` prints the same entry at a terminal, and
`magus describe rules` lists every rule this workspace enforces.

## See also

- [All rules](index.md) - what this workspace enforces, deny first
- [The guard](../../guides/integrations/agents/guard.md) - how a verdict is reached and wired
- [Setting a built-in rule](../../guides/integrations/agents/guard.md#setting-a-built-in-rule) - how a workspace changes this default
