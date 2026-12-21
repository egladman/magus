---
title: Clear is better than clever
order: 15
description: Keep code simple, measure optimizations and write comments for human maintainers.
tags: [design, principle, code, simplicity]
---

# Clear is better than clever

Keep it simple, and write to the need in front of you. Build what the current
goal needs, ship it good enough, and iterate. Do not add a second code path, a
mode, an option or an abstraction for a need nobody has yet. Each one doubles
what a reader has to hold, and the need it guessed at usually arrives in a
shape nobody guessed.

Choose the simplest implementation that meets the requirement. At
[monorepo scale](built-for-the-largest-monorepos.md), measure where it falls
short and keep a benchmark that lets someone check the result again.

## Comments are for people

Write a comment only when it helps a human maintain the code. A surprising
constraint or a failure a future edit could reintroduce may need a sentence.
If a better name or a simpler function makes the point, use that instead.

Keep measurements in benchmarks. Put a longer trade-off in the relevant
design page or decision record. Link to it only where a maintainer would
need that context to make a safe change.

Never add a source comment solely to direct an agent. Put instructions in
a skill and enforce required behavior in tooling.

## Designing a public spec

Show a newcomer one example. Can they predict where to put the next field,
who writes it and when it can change? Group fields that answer the same
question. Add a level of nesting when its name helps a reader choose
between two plausible places for a field.

A [stored job](../../decisions/0043-job-records-are-buzz-data.md#2026-11-13-the-row-is-split-into-spec-and-status-after-all)
borrows a distinction from Kubernetes resources. The owner declares the
desired work in `spec`. The store records what it observes in `status`.
The owner can ask for a check before a worker starts. Only a run can tell
us how it went.

Suppose a worker checks a fix on Linux. In the [worker's result](../../guides/integrations/agents/leases.md#return-and-verify),
"Windows behavior is unknown" belongs in `unresolved.risks`. If someone still
needs to run the Windows suite, that task belongs in `follow_ups`. The owner
answers it later in [`deferred`](https://github.com/egladman/magus/blob/main/libs/safetyscissors/job/declaration.go),
naming the job that takes it or giving a reason to dismiss it. Calling the
task deferred when the worker reports it would imply a decision the owner
has yet to make.

Try the next real example against the same names. Can you add it without
moving existing fields or changing what they mean? Leave room by keeping
each meaning narrow. Wait for a caller before adding an extension point.

## When complexity earns its place

For simple create, read, update and delete operations, write the operations
directly. A second storage backend can wait for someone who needs it.

Sometimes a simple promise takes more work inside. GopherBuzz tracks
[upstream behavior](https://github.com/egladman/magus/blob/main/libs/gopherbuzz/conformance_test.go)
so authors can use the Buzz they know. The guard has to recognize
[the same operation across tools](../../guides/integrations/agents/guard.md#every-tool-reaches-the-guard)
so a workspace rule applies whichever editor an agent uses. The
[GopherBuzz spec zone](https://github.com/egladman/magus/blob/main/libs/gopherbuzz/analyzers.yaml)
and the [guard security zone](https://github.com/egladman/magus/blob/main/analyzers.yaml)
record those reasons. [No lint rule applies zone budgets yet](../../concepts/linters.md#what-decides-a-finding).

## Enforced by

- The `benchbeside` analyzer in [`libs/conventions`](https://github.com/egladman/magus/tree/main/libs/conventions) fails an `// optimization:`
  comment, or a `Cache` or `Once` type, in a package whose tests hold no
  benchmark.
- During review, ask what a human would miss if the comment disappeared.
- Review against [Capability is not a reason](capability-is-not-a-reason.md): a
  second path needs a failure it removes.

## Good

A maintainer changing how an executable is installed needs to know why an
in-place write is unsafe.

```go
// macOS can reject a rewritten executable while its old signature is cached.
return os.Rename(candidate, target)
```

## Bad

```go
// Load reads the config. legacy selects the old reader; lazy defers parsing until
// first use; both exist in case a future store needs them.
func Load(path string, legacy, lazy bool) (*Config, error)
```

Two flags for needs nobody has make four states, three of them untested. The
reader pays for all four on every call site, and the store they guessed at
will not look like the guess.

## See also

- [The Go proverbs, beyond Go](the-go-proverbs.md)
- [Delete before you add](delete-before-you-add.md)
- [Built for the largest monorepos](built-for-the-largest-monorepos.md)
