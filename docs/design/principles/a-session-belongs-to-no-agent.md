---
title: A session belongs to no agent
order: 46
description: A magus session records magus being run and is complete with no agent present; a host's format lives with that host, and the agent record joins to the job, never the other way.
tags: [design, principle, agents, sessions]
---

# A session belongs to no agent

A magus session records magus being run: the invocations, the verdicts, the
runs and the job rows. It is complete with no agent present. A person at a
terminal leaves the same kind of session an agent does, and nothing in it needs
a model to make sense.

Core is not linked to a model. It holds no agent host's format and no model
provider's format. A transcript layout, a hook payload and a host's name for a
tool belong with that host, in the adapter that knows it. The
[session load adapters](../../guides/integrations/agents/session-load.md) are
Buzz scripts, one per host, run as subprocesses. Each turns its host's log into
magus's own event kinds, and core reads those kinds and nothing upstream of
them.

What an agent did is a separate record. A host adapter emits it, magus joins it
to the session, and it is associated with the job the agent ran under. The join
runs from the agent record to the job, never from the job to the agent. A job
row names no model and no agent, so the same row serves a person, any host, and
a host that does not exist yet.

When core needs something only a host knows, the fix is a new event kind the
adapters emit, not a Go reader for one host's files. A Go reader works for one
host and answers nothing, without saying so, for every other.

## Enforced by

- The `hostagnostic` analyzer fails the build when a host's name appears in Go
  source outside a path on disk. It matches names only.
- The `hostvocab` analyzer fails the build when a host's word for a tool appears
  as a string literal in guard code. It lists tool names only, reads literals
  and not struct tags, and does not cover `internal/sessions`.
- Neither one sees a struct whose tags spell one host's transcript layout, so the
  bad example below passes both today. The comment on the guard's tool labels in
  `internal/guard/guard.go` already says the name check cannot see this kind of
  dependency. Until an analyzer closes the hole, nothing checks this page.

## Good

The adapter owns its host's format and hands magus event kinds:

```sh
magus buzz -s magus-session-load-claude-code.buzz
```

## Bad

```go
type transcriptRecord struct {
    Type      string `json:"type"`
    Timestamp string `json:"timestamp"`
    Message   struct {
        Content json.RawMessage `json:"content"`
    } `json:"message"`
}
```

Go core decodes one host's transcript to answer a hook. Five sites do it today,
because the session load stream has no kind for tool-result size, background
task start and end, context usage, spawn title or caller thread:
`internal/guard/cost.go`, `transcriptUsage` and `hostSpawnTitle` in
`internal/guard/spawn.go`, `internal/guard/transcript_caller.go` and
`internal/sessions/transcript_tasks.go`. Each works for the host it was written
against, and a host that lays out its log differently is read as empty.

## See also

- [The host wiring is yours](../judgment/the-host-wiring-is-yours.md)
- [A harness is not an agent thing](a-harness-is-not-an-agent-thing.md)
- [Human-first is the AI integration](human-first-is-the-ai-integration.md)
- [Session load adapters](../../guides/integrations/agents/session-load.md)
