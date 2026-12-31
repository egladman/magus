---
title: Agent skills
description: "Every skill magus installs, generated from the embedded catalog."
tags: [agents, skills, reference]
page_type: overview
---

# Agent skills

Each skill has one directory. Start with `SKILL.md` and follow its links to
`reference.md` for examples and details. See [Skills](../../guides/integrations/agents/skills.md) for installation instructions.

<div class="grid landing-cards">
  <a class="landing-card" href="magus-architecture-review/"><span class="landing-card-title">magus-architecture-review</span><span class="landing-card-body">Gather architecture evidence from the magus knowledge graph (package imports, layers, symbol callers, churn, ownership) instead of reading files.</span></a>
  <a class="landing-card" href="magus-buzz-from-shell/"><span class="landing-card-title">magus-buzz-from-shell</span><span class="landing-card-body">Rewrite a shell script as idiomatic Buzz.</span></a>
  <a class="landing-card" href="magus-buzz-lang/"><span class="landing-card-title">magus-buzz-lang</span><span class="landing-card-body">Write, fix and debug Buzz, the statically typed language of magusfile.buzz, spells and `magus buzz` scripts.</span></a>
  <a class="landing-card" href="magus-buzz-review/"><span class="landing-card-title">magus-buzz-review</span><span class="landing-card-body">Review Buzz code - a magusfile, a spell, or a standalone .buzz script - across three lenses run in parallel: idiom/style, skeptic/correctness, and upstream-Buzz conformance.</span></a>
  <a class="landing-card" href="magus-change-summary/"><span class="landing-card-title">magus-change-summary</span><span class="landing-card-body">Summarize what changed in a magus workspace, write it up, or answer a granular diff question.</span></a>
  <a class="landing-card" href="magus-commit-composition/"><span class="landing-card-title">magus-commit-composition</span><span class="landing-card-body">Restructure an UNPUSHED branch so each commit is one reviewable idea, using the workspace&#39;s own boundaries (project ownership, declared outputs, blast radius) rather than guessing from paths.</span></a>
  <a class="landing-card" href="magus-context-audit/"><span class="landing-card-title">magus-context-audit</span><span class="landing-card-body">Audit the instructions an agent was given for statements that contradict each other or no longer match the tools.</span></a>
  <a class="landing-card" href="magus-diagram/"><span class="landing-card-title">magus-diagram</span><span class="landing-card-body">Write, check and view an architecture diagram with magus/diagram, the embedded Buzz module.</span></a>
  <a class="landing-card" href="magus-multi-agent/"><span class="landing-card-title">magus-multi-agent</span><span class="landing-card-body">Load BEFORE your first subagent spawn in a magus workspace: an Agent or Task tool call, a background worker, parallel workers, fanning out, or delegating part of a task.</span></a>
  <a class="landing-card" href="magus-query/"><span class="landing-card-title">magus-query</span><span class="landing-card-body">Query the magus knowledge graph to find and relate entities (projects, targets, spells, ops, charms, modules, diagnostics, docs).</span></a>
  <a class="landing-card" href="magus-run/"><span class="landing-card-title">magus-run</span><span class="landing-card-body">Run builds, tests, lints, and codegen through magus targets.</span></a>
  <a class="landing-card" href="magus-sdk/"><span class="landing-card-title">magus-sdk</span><span class="landing-card-body">Help a Go developer consume magus as a library (import &#34;github.com/egladman/magus&#34;) instead of shelling out to the CLI, and audit whether the SDK actually serves them.</span></a>
  <a class="landing-card" href="magus-test-design/"><span class="landing-card-title">magus-test-design</span><span class="landing-card-body">Choose unit, integration, or end-to-end test boundaries from the magus graph and runtime behavior.</span></a>
  <a class="landing-card" href="magus-upstream-docs/"><span class="landing-card-title">magus-upstream-docs</span><span class="landing-card-body">Traverse magus&#39;s own documentation to answer a &#34;how does magus do X / what does Y mean / where is Z documented&#34; question, instead of guessing an answer or a URL.</span></a>
  <a class="landing-card" href="magus-upstream-source/"><span class="landing-card-title">magus-upstream-source</span><span class="landing-card-body">Last resort: read magus&#39;s OWN source code at the exact commit of the magus binary in use, to trace behavior its docs cannot explain.</span></a>
  <a class="landing-card" href="magus-vcs-hygiene/"><span class="landing-card-title">magus-vcs-hygiene</span><span class="landing-card-body">Safe version-control operations in a magus workspace (any repo with magusfile.buzz at the root).</span></a>
  <a class="landing-card" href="magus-workspace-rules/"><span class="landing-card-title">magus-workspace-rules</span><span class="landing-card-body">Load before reviewing a session, tracing a commit to agent decisions, checking test reach, replaying commands or investigating recurring guard denials.</span></a>
</div>
