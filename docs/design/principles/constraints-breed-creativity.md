---
title: Constraints breed creativity
order: 47
description: A limit makes the choice of what not to build visible, and working inside it finds answers an open field hides; magus keeps its state in plain files and uses no database.
tags: [design, principle, scope, state]
---

# Constraints breed creativity

"The enemy of art is the absence of limitations" is attributed to Orson Welles.
It reaches us through the filmmaker Henry Jaglom, who said Welles told him over
lunch.[^welles] The title of this page is a common saying with no author I know
of, and it has been my motto for years.

When anything can be built, what we choose not to build matters more than ever.
A limit is how that choice becomes visible: it is written down, and a change
either fits inside it or has to argue with it. A limit also does work. It takes
away the usual answer, so somebody has to ask why it was usual and what the
problem needs.

magus uses no database. A database would bring transactions, indexes and
queries, and it would put a program between you and your own state. Without one,
each of those needs an answer made of files. A rewrite is a rename, so a reader
sees the old file or the new one. A change is an appended line, and the last
line for a key wins. The directory hierarchy carries the meaning: a directory
names the kind, a file name says which one, and `ls` and `cat` read both.
[Everything is a file](everything-is-a-file.md) holds the conventions and the
stores that do not follow them yet.

The failure this prevents is the default nobody chose. With no limit, the
familiar part goes in because it is familiar, and its cost arrives later. A
limit is not sacred, though. When it costs more than it teaches, bring the
evidence and change it in the open.

## Enforced by

- Review alone. No test or lint refuses a database or any other dependency for
  breaking a limit.
- [A record of refusals](../refusals.md) keeps what was turned down and what
  decided it, so review has something to point at.

## Good

A killed process cannot report what it was running, so each magus process writes
its running targets to a file named for its process id
([`internal/cache/inflight.go`](https://github.com/egladman/magus/blob/main/internal/cache/inflight.go)):

```console
$ ls .magus/inflight-*
.magus/inflight-8800.jsonl
```

Each file has one writer, so two runs never overwrite each other's record. The
last target to finish removes the file. If the process is killed, the file stays,
and the next run reads it, sees that the process is gone and says what was cut
off.

## Bad

```text
Add an embedded database for running targets, so one query can list them.
```

A directory listing already answers that. The proposal starts from the tool it
wants to use, and afterwards a person needs that tool to see what was running.

## See also

- [What we do not build is the product](what-we-do-not-build.md): what to leave
  out. This page is about what the limit gives back.
- [Everything is a file](everything-is-a-file.md)
- [Capability is not a reason](capability-is-not-a-reason.md)

[^welles]: Quote Investigator, [The Enemy of Art Is the Absence of
    Limitations](https://quoteinvestigator.com/2014/05/24/art-limit/), 2014. It
    found the line in Jaglom's 1992 essay "The Independent Filmmaker" and no
    direct evidence in Welles's own writing or interviews.
