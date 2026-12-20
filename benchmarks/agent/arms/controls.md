# What changes between benchmark arms

## Switches, as implemented

| Component      | rampant (ARM-0)                                     | full (ARM-1)                                                                                                                               |
| -------------- | --------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------ |
| Skills         | none installed; no `.claude/skills` at all          | `magus agent install .claude/skills --force` with the given binary (one entry and its linked reference per skill)                          |
| Guard hooks    | 3 PreToolUse entries kept, each `"command": "true"` | the shipped `magus-{command,path,observe}.buzz` copied to `.claude/hooks/`, wired by matcher, pinned to the given binary via `__MAGUS_BIN` |
| MAGUS.md       | absent                                              | `magus describe graph -o markdown`, rendered with the given binary                                                                         |
| CLAUDE.md      | `repo-description.md` verbatim                      | the same file plus the marker-bounded block `magus agent starter` prints                                                                   |
| CLI hints      | `MAGUS_HINTS_ENABLED=false`                         | on (unset)                                                                                                                                 |
| MCP            | not registered                                      | not registered (see below)                                                                                                                 |
| Activity trail | rotation off                                        | rotation off                                                                                                                               |
| magus binary   | first on PATH                                       | first on PATH                                                                                                                              |

The hook entries survive in the rampant arm on purpose. Removing them would
change the shape of `settings.json` as well as its behavior, and pointing them
at a missing binary is worse still: the templates then inject a "magus guard is
NOT running" notice, which is itself context this arm must not have. `true` is
silent and exits 0.

`repo-description.md` is shared by both arms so that the routing block, and not
the repo prose, is what the arms differ by.

## Skill disclosure arms

Three arms reuse the full setup. The wrappers set `BENCH_SKILL_FORM` for
the benchmark or point to a custom directory.

| Arm            | Skills                                                                     |
| -------------- | -------------------------------------------------------------------------- |
| `skills-short` | Same as the default. The agent can follow links to reference sections.     |
| `skills-full`  | Simulate reading the reference up front by appending it to each entry.     |
| `skills-c1`    | The directory `BENCH_C1_DIR` names, copied verbatim into `.claude/skills`. |

Only the fixture changes. The installer always writes the same files.
`full/provision.sh` records the choice in `.benchmark/skills.source`.
`BENCH_SKILLS_DIR` takes precedence when set. `skills-c1` requires
`BENCH_C1_DIR`. `compress.manifest` runs all three over the eight tasks.

Compare token usage and tool result bytes from the runs. A file on disk
does not establish that its contents entered a prompt.

## What is not switched: MCP

Neither arm registers an MCP server, and neither runs a persistent daemon. The
full arm is skills + hooks + routing index; MCP is a v2 switch.

MCP registration is user-scoped rather than in-repo, so it is not a property of the worktree a provisioning script owns, and its cost lands as
tool SCHEMAS in the system prompt, which transcripts never show. Measuring it
honestly needs the invisible-floor estimate the metrics extractor does not have
yet. Holding it at zero for both arms keeps the paired deltas clean.

How the absence is guaranteed, and how the probes prove it:

- Provisioning writes `<worktree>/.benchmark/mcp.json` naming no servers and
  exports its path as `RUNNER_MCP_CONFIG` in `env.sh`. The runner hands that
  file to the host with `--strict-mcp-config`, which makes it the only MCP
  configuration the session sees: the operator's user-scoped registrations are
  never consulted.
- The tree carries no `.mcp.json`, which is the project scope.
- Both probes require the exported file to exist and to name an empty server
  set, and the tree to carry no `.mcp.json`.
- Relocating `CLAUDE_CONFIG_DIR` to an empty directory is NOT how this is done,
  and it was, once: the host keeps its login beside its MCP registrations, so
  the first pilot's six sessions all ended in "Not logged in". The file plus
  the strict flag isolates MCP without touching credentials.

## Confounds

These are properties of the integration, not defects in the scripts, and they are
why the ablation is a 0/1 ladder rather than a menu of independent switches:

- **Guard advisories name skills.** An advisory says "load the magus-query
  skill". Hooks-on with skills-off is an integration that routes to files that are
  not there, so it is a partial integration rather than a clean control.
- **Skill bodies name MCP tools.** The installed skills tell an agent to prefer
  `client` (`magus\graph().query`) and to check `magus server status --probe=mcp`. With MCP
  unregistered, the full arm's agent is told about tools it does not have; the
  skills say to continue with the CLI fallback, which is what it does.
- **The CLAUDE.md block and the skills share one content digest.** They are
  stamped together by `magus agent install`, so they move as one version.
- **The magus binary is on PATH in BOTH arms.** The rampant agent may discover
  and use `magus` on its own. That is signal, not contamination.

## What the probes check, and what they cannot

Both probes exit non-zero at the first failing check, naming it.

`magus doctor` grades installed skills and guard wiring only through a harness
wired in a root magusfile, and the fixture carries none, so the full probe
proves currency itself:

- The skills must be byte-identical to what the given binary renders for the
  recorded disclosure (recreated in a temporary directory), or to
  the custom directory for `skills-c1`.
- The command wired for `Bash` in `settings.json` must answer a synthetic
  `PreToolUse` event, run with `HOME` pointed at `<worktree>/.benchmark/home` so
  that a hook config belonging to whoever runs the benchmark cannot decide the
  verdict.

Two limits worth knowing:

- Nothing grades the `magus-guard-template` version against the binary any
  more; the probe checks the marker is present, and provisioning copies the
  templates from the same checkout the binary is meant to be built from.
- The templates import `lib/hook.buzz` relative to themselves, so provisioning
  copies it beside them and the probe checks it is there: without it every hook
  fails to load.
