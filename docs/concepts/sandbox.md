---
title: Sandbox model
description: The threat model and allowlist semantics that magus enforces around spell execution, and how the MGS2xxx diagnostics map onto that model.
tags:
  [
    sandbox,
    security,
    threat-model,
    allowlist,
    landlock,
    filesystem,
    network,
    exec,
  ]
---

# Sandbox model

The **sandbox** confines magus's subprocesses and in-process spells to a bounded filesystem and a bounded environment. Where a Target answers "what operation, on what project" (see [targets.md](targets.md)) and a Spell answers "how a tool performs an operation" (see [spells.md](spells.md)), the sandbox answers a different question entirely: **"what may that tool touch while it runs."**

This page is the model. The [MGS2xxx codes](../reference/codes/sandbox/README.md) are the individual violations that model produces at run time; each one is a boundary this page describes being hit. Read this to understand the system; read a code page to resolve a specific denial.

## Threat model

A build tool runs other people's code. A spell dispatches `gofmt`, `prettier`, `golangci-lint`, `cargo`, and whatever else a workspace declares, and a magusfile is arbitrary Buzz. Some of that is first-party and trusted; much of it is transitively pulled from package registries and extension marketplaces. The sandbox treats **tool invocations as untrusted-ish**: not assumed malicious, but not granted the ambient authority of the invoking user either.

The concrete class it defends against is the **supply-chain credential attack** that has repeatedly appeared on npm and the VS Code marketplace: a compromised package or extension reads a credential from disk (`~/.aws/credentials`, `~/.ssh/id_rsa`, `~/.npmrc`) and exfiltrates it, or writes a persistence hook into a shell startup file or a git hook. The sandbox is built to make that attack fail by default, without the operator having to notice the package was compromised.

Four design intents follow from that:

- **Least authority.** A tool gets the workspace, the system toolchain directories, and the caches of the tools magus drives, nothing more. Credential stores in `$HOME`, other users' files, and arbitrary write targets are outside the grant.
- **Secrets stay out of subprocesses.** The child-process environment is rebuilt from a small allowlist, so a compromised tool cannot read `GITHUB_TOKEN` or `AWS_ACCESS_KEY_ID` out of its own environment and phone home.
- **Reproducibility.** A run that can only see its declared inputs cannot silently depend on a file or variable that happens to exist on one developer's machine. The confinement doubles as a hermeticity check.
- **Fail closed when asked to.** In `best-effort` mode a host whose kernel cannot confine a child runs with magus's own binding checks and says so once ([MGS2005](../reference/codes/sandbox/MGS2005.md)). In `required` mode the same host refuses the run ([MGS2012](../reference/codes/sandbox/MGS2012.md)). A nested or forwarded run that asks for less than the run it belongs to is refused either way ([MGS2010](../reference/codes/sandbox/MGS2010.md)), and a sandbox misconfiguration is an error, never a warning.

What the sandbox does **not** claim to stop in its current form is spelled out under [What the sandbox does not confine](#what-the-sandbox-does-not-confine). Being precise about the gaps is part of the model.

## Running magus runs the code in the repository

A magusfile is a program. Opening a workspace evaluates its magusfiles and local spells with your authority, and `ls`, `query` and `doctor` open it the same way `run` does. The sandbox narrows what a target's processes touch. It does not make a hostile magusfile safe to evaluate. Read a repository you do not trust before you run magus in it.

This is the same consent `make`, `gradle tasks`, `./gradlew`, cargo's `build.rs` and npm scripts ask for: running the tool in the repository is the consent, and magus keeps no trust store, trust subcommand or trust setting. See [ADR 0014](../decisions/0014-running-magus-is-the-consent.md) for why.

The other half of the rule is what magus never does passively, meaning without a command you typed or a tool call that names the workspace:

- Only `magus init --vcs <name>` writes `.gitattributes`, `.git/config` and hooks. `magus doctor` names a stale registration and the command that repairs it.
- The merge driver never runs a `./magus` the repository tracks.
- An agent hook starts the `./magus` of the session's own checkout. It hands a call on only to the `./magus` of a linked checkout of the same repository, such as a job checkout or a worktree. A call into any other tree, a clone or a planted directory holding `magus.yaml`, is judged by the binary already running, and the verdict says so. A checkout's `./magus` also re-executes into another checkout's build only inside its own repository. Neither path checks whether the VCS tracks that `./magus`.
- magus installs no hook into a `core.hooksPath` that other repositories share.
- The server opens a workspace only when a command or tool call names it.

### Agent hosts gate the folder, not magus

The host decides whether a repository's hooks run, and the hosts differ:

- **Claude Code** asks once per folder in an interactive session. It runs project hooks without asking under `claude -p`, under the SDK and in a folder under a trusted parent ([security](https://code.claude.com/docs/en/security), [permissions](https://code.claude.com/docs/en/permissions)).
- **Codex** loads a project's `.codex` layer only once the project is trusted, and reviews each hook by its hash.
- **Cursor** runs project hooks in a trusted workspace ([hooks](https://cursor.com/docs/agent/hooks)). Reports say it ships workspace trust off; that is reported, not confirmed.
- **OpenCode** loads `.opencode/plugins/` at startup ([plugins](https://opencode.ai/docs/plugins/)).

Wire the guard per project and never as a user-level plugin: a user-level plugin runs magus in every folder the host opens, including ones you have not read.

## Modes

`sandbox.mode` (`MAGUS_SANDBOX`, `--sandbox`) takes one of three values, ordered from weakest to strongest:

| Mode          | Policy attached | Where the kernel cannot confine a child                         |
| ------------- | --------------- | --------------------------------------------------------------- |
| `off`         | none            | not applicable; the default                                     |
| `best-effort` | yes             | the child runs under the binding checks; MGS2005 is said once   |
| `required`    | yes             | refuses with MGS2012 before anything runs; needs landlock ABI 3 |

Any other value is an error at load. Under `best-effort` or `required` magus never runs without a policy: building one either succeeds or stops the run.

`required` asks for landlock ABI 3 (Linux 6.2) or newer, not merely landlock. Below ABI 3 the kernel cannot deny truncation, so a confined child could still empty any file its user owns: the kernel confines only partially there. `best-effort` keeps that partial confinement and warns at each child, naming what is missing, and `required` refuses. On macOS either mode confines each child under `sandbox-exec`, which has no partial level: it applies the profile or it does not.

### Nested and forwarded runs only strengthen

A sandboxed run hands every child its mode in `MAGUS_SANDBOX`, after the target's own environment overrides, so a target cannot hand a child a weaker value. That is the setting's own variable, and unlike other `MAGUS_*` variables it is a **floor**, not an override: a nested `magus` runs under the stronger of its parent's mode and its own workspace's `sandbox.mode`. A nested workspace declaring `required` under a `best-effort` parent runs `required`; one declaring `off` runs `best-effort`. The same holds at the top level, so `MAGUS_SANDBOX` can raise a workspace's mode and never lower it; `--sandbox=off` is how a person turns a workspace's sandbox off. A `--sandbox` flag in a nested magus may move the mode up the order, never down: a nested magus asking for less is refused with [MGS2010](../reference/codes/sandbox/MGS2010.md). The cache and state directories the scrub would drop ride along too, so a nested magus reads the same cache, lease marker and job store.

A run forwarded to a `magus server` carries the client's mode across the socket. The daemon runs it under the mode of the workspace it has open. A forwarded `--sandbox` weaker than either is refused with MGS2010; a client whose mode the daemon's workspace does not meet is declined, and the client runs the work itself under its own mode.

## The allowlist is the policy

A [`Policy`](#glossary) is an immutable record built once per workspace from the workspace root, the host, and the workspace's `magus.yaml` sandbox config. It has two halves:

- a **filesystem allowlist** (`filesystem.Ruleset`): a list of rules, each a path with `read` / `write` / `exec` bits.
- an **environment allowlist** (`env.Allowlist`): the exact variable names and prefix patterns a child may inherit.

A **nil policy means the sandbox is off**: every check passes through.

### The default filesystem footprint

`BuildPolicy` assembles the baseline every sandboxed run starts from. Each bit grants its access alone, in the kernel layer and in magus's own checks alike: a path readable but not executable cannot be run.

| Path                                                                                  | read | write                              | exec | Why                                                                                   |
| ------------------------------------------------------------------------------------- | ---- | ---------------------------------- | ---- | ------------------------------------------------------------------------------------- |
| the **workspace root**                                                                | yes  | yes                                | yes  | Spells build binaries in-tree and run them. [Control files](#control-files) excepted. |
| the workspace **cache directory**                                                     | yes  | yes                                | no   | Where magus keeps its outputs and logs.                                               |
| a **private temp dir** (`magus-sandbox-<uid>-<hash>` in the host temp dir, mode 0700) | yes  | yes                                | yes  | Every child gets it as `TMPDIR`. `go test` links and runs its test binaries there.    |
| `/usr`, `/bin`, `/sbin`, `/lib*`, `/opt`, `/nix/store`, `/snap`                       | yes  | no                                 | yes  | Toolchains and their helpers. The ELF interpreter needs exec too.                     |
| each absolute **`PATH` entry**, except `$HOME` and its ancestors                      | yes  | no                                 | yes  | Whatever the user's shell would run. `~/.local/bin` qualifies; `~` itself never does. |
| the git directories of a linked worktree                                              | yes  | objects and the worktree's own dir | no   | `git status` and `git add` write there. Hooks are not executable.                     |
| `/etc`, a few `/proc` and `/sys` files runtimes probe                                 | yes  | no                                 | no   | Name resolution, certificates, CPU and cgroup limits.                                 |
| `/dev/null`, `/dev/tty`, `/dev/pts`, `/dev/ptmx`, `/dev/fd`                           | yes  | yes                                | no   | Output nobody wants, and terminals.                                                   |
| the **magus binary itself** (resolved)                                                | yes  | no                                 | yes  | Recursive `magus` invocations re-exec the same binary.                                |

That is the whole core: the operating system, the workspace, magus's own cache, binary and temp dir, and the git directories. It knows no toolchain. A tool's installs and caches (`GOROOT`, `GOCACHE`, cargo's registry, pnpm's store) are granted by the spell that drives the tool, and a version manager's directories by the workspace; see [Declaring what a tool needs](#declaring-what-a-tool-needs).

`$HOME` is never granted as a whole: `~/.ssh`, `~/.aws`, `~/.config`, `~/.npmrc` and `~/.gitconfig` stay out. Credential files that sit beside a tool's cache stay out too, which is why the rust spell grants cargo's registry and not its home. The shared temp dirs (`/tmp`, `$TMPDIR`, `/var/tmp`) are not granted: they hold ssh-agent, gpg and docker sockets. So magus makes its own temp files for a run (`fs\tempDir`, `fs\tempFile`, the files a remote cache or `pipe\diff` stages for a child) in the private temp dir rather than the shared one, where the run's children could not reach them.

### How paths are resolved and matched

Path matching is **prefix containment over real, resolved paths**, and the resolution is the security-critical part:

- The requested path is resolved **one component at a time, the way the kernel walks it**: each symlink is followed where it appears, and `..` climbs out of the resolved directory, not the name that was written. So `ws/link/../x`, with `link` pointing at `~/.config`, is checked as `~/x`. Rule paths are resolved the same way when the policy is built, so the two compare as one string.
- A request is permitted if it is **at or beneath** a rule path with the right bit set. There is no glob or wildcard on the filesystem side; containment is by directory subtree.
- A symlink inside the workspace pointing at `~/.ssh` grants nothing there: the check runs on where the link leads.
- A path that does not exist yet keeps its missing tail as written, so a create is checked against where the file lands. A **dangling** symlink is still followed, so writing through a link to a file outside the allowlist is refused rather than creating that file.

A read outside every read rule raises [MGS2001](../reference/codes/sandbox/MGS2001.md); a write outside every write rule raises [MGS2002](../reference/codes/sandbox/MGS2002.md); an exec whose resolved binary is outside every exec rule raises [MGS2007](../reference/codes/sandbox/MGS2007.md). The exec check runs against the path `exec.LookPath` returns, so an unqualified `curl` is checked at `/usr/bin/curl` (allowed), while a binary dropped in `~/Downloads` is not.

### Control files

Some files inside the write grant are not build inputs or outputs but instructions another tool follows later, outside any sandbox: git runs its hooks and obeys its config, mise and asdf pin and install toolchains, direnv evaluates `.envrc` in the next shell, and coding agents and editors run what their settings name. A write to one is a way for confined code to run unconfined code tomorrow. So under any mode but `off`, magus's own checks refuse a write to:

- `.git/hooks/`, `.git/config`, `.git/info/`, and the `.git` itself, including the `.git` file of a linked worktree, and the same entries (plus `config.worktree`) in the worktree's git directories outside the checkout;
- `magus.yaml`;
- `mise.toml`, `.mise.toml`, `mise.local.toml`, `.mise.local.toml`, `.mise/`, `.tool-versions`, `.envrc`;
- `.claude/`, `.cursor/`, `.mcp.json`, `.vscode/tasks.json`;
- `.pre-commit-config.yaml`, `.husky/`, `lefthook.yml` and its `.yaml` and dotted spellings.

A name is matched at any depth of the workspace, since mise, direnv and the agents read nested copies too. Reads are unaffected, and the refusal is an ordinary [MGS2002](../reference/codes/sandbox/MGS2002.md). `./magus` is deliberately not on the list: `go-build` writes it, and a person runs it next.

This is a **binding-layer check only**. Landlock is an allowlist with no deny rule inside a grant, so the kernel layer cannot refuse a write to `.git/hooks/pre-commit` without refusing the rest of the workspace with it. A child process that writes a control file directly is not stopped. The list is also not exhaustive: a `Makefile`, a `package.json` script or a CI workflow runs code later too, and stays writable because writing those is what builds do.

### Declaring what a tool needs

Everything beyond the core is declared, in one shape, at three layers:

- the **workspace**: `sandbox` in `magus.yaml`, for what no spell owns, such as a version manager;
- a **spell**: `mgs_getSandbox()`, for the tools the spell drives, so a toolchain's grants live with the spell that knows the toolchain;
- a **target**: the `sandbox` key of its policy in `magus\project`, for what one target alone needs.

The same declaration at each layer:

```yaml
# magus.yaml
sandbox:
  allow:
    - name: mise-installs
      env: MISE_DATA_DIR
      base: xdgData
      path: mise
      mode: rx
  env:
    passthrough: [MISE_TRUSTED_CONFIG_PATHS, MISE_SAFE]
```

```buzz
// a spell
export fun mgs_getSandbox() > Sandbox {
    return Sandbox{
        allow = [SandboxAllow{env = "GOCACHE", base = "userCache", path = "go-build", mode = SandboxAccess.rwx}],
        env = SandboxEnv{passthrough = ["GOCACHE", "GOFLAGS"]},
    };
}
```

```buzz
// a target, in magus\project's targets
"test": {"sandbox": {
    "allow": [{"env": "FIXTURES_DIR", "base": "xdgData", "path": "fixtures", "mode": "rw"}],
    "env": {"passthrough": ["FIXTURES_DIR"]},
}},
```

An `allow` entry names a location and a `mode`: `ro` (the default), `rw`, `rx` or `rwx`. Exec is never implied, so a directory of tools needs `rx`. The location is the value of `env` when that variable is set, the way the tool itself would read it. Otherwise it is `path`, under `base` when one is given:

| `base`       | resolves to                                                                                                       |
| ------------ | ----------------------------------------------------------------------------------------------------------------- |
| `home`       | the user's home directory                                                                                         |
| `userCache`  | `~/Library/Caches` on macOS, `$XDG_CACHE_HOME` or `~/.cache` elsewhere (Go's UserCacheDir)                        |
| `userConfig` | `~/Library/Application Support` on macOS, `$XDG_CONFIG_HOME` or `~/.config` elsewhere                             |
| `xdgCache`   | `$XDG_CACHE_HOME` or `~/.cache`, on every OS                                                                      |
| `xdgData`    | `$XDG_DATA_HOME` or `~/.local/share`                                                                              |
| `xdgState`   | `$XDG_STATE_HOME` or `~/.local/state`                                                                             |
| `$VAR`       | that variable's value (the first entry of a path list); unset, the entry grants nothing                           |
| `binRoot`    | the install root of `bin` on `PATH`, found through its symlinks; `requires` names a path that must exist under it |

A location read from a variable or a base that is not absolute, or is home or an ancestor of it, grants nothing: `GOCACHE=off` is not a path, and `XDG_CACHE_HOME=$HOME` would otherwise hand over the whole home tree. A base needs a `path` under it, since `~/.cache` is every program's cache and not one tool's.

Without a `base`, `path` is absolute or starts with `~`. `magus.yaml` may also write `$VAR` into it, as in `path: $HOME/.cache/bazel`; an unset variable there is an error, since `$UNSET/` would grant `/`. A spell and a target name variables through `env` and `base` instead, so a variable unset on one host leaves the tool at its default rather than failing every run there.

`env.passthrough` adds variables to the children's environment; see [Environment scrubbing](#environment-scrubbing).

A spell's declaration also says which of its writable locations are caches, naming each by its `env`:

```buzz
caches = [
    SandboxCache{env = "GOCACHE", stampsUse = true, skip = ["README", "trim.txt", "fuzz/**"]},
    SandboxCache{env = "GOMODCACHE", skip = ["cache/vcs/**", "cache/download/**/*.zip"]},
],
```

A cache holds only what saves its tools work, so magus may move it: [`magus config cache export --remote`](cache/remote.md#spell-caches-warming-the-tools-own-caches) carries it between machines as a signed bundle, and [`magus queue gate --cache`](merge-queue.md) keeps it outside the box beside the local tier. `stampsUse` says the tool re-dates an entry it uses, so a bundle can leave out what no run read; `skip` globs name what a warm run never reads. A cache must name a writable grant of the same declaration. A target declares none, since a bundle is keyed by its spell's tools and lockfiles.

A declaration that cannot be honored is an **error** ([MGS2004](../reference/codes/sandbox/MGS2004.md)), never a warning: an unknown mode, base or key, a path leaving its base, a malformed passthrough pattern. A spell's is refused when the spell loads, a target's when its magusfile loads, and the workspace's when the policy is built.

#### The layers merge; none narrows another

One merge serves every layer: the core, then the workspace, then the project's spells, then the target. Entries union. The same path at two layers gets both modes, so `rx` from one and `rw` from another make `rwx`. Passthrough patterns union. A later layer only adds; the mode and the other `sandbox` settings are the workspace's alone.

#### Which spells a process gets

The spell layer depends on who starts the process:

- **A spell op's child** (`go test` under `go::test`, `pnpm install`) gets the spells its project binds, plus the op's own spell. A project without the go spell never reaches the Go module cache, and an npm postinstall script in a TypeScript project cannot write the Go build cache.
- **A target's own processes**, a magusfile body's `proc\exec` or a nested `magus`, get every spell the workspace loaded. A body shells out to toolchains its project binds no spell for, and landlock domains stack: a nested magus denied a grant could not pass it on to any target it runs.
- **A `magus buzz` script** and **a merge queue hook** get every spell the workspace (for the queue, the base) loaded, for the same reason: a hook is usually a nested magus.

The target layer reaches both a target's own processes and its ops' children.

A **nested magus that `magus\cmd` starts**, from a `magus buzz` script or a magusfile body, also gets every target's layer. It runs targets, and landlock domains stack: a script that runs `magus run test` could not give the test target its `/proc` grant unless the nested magus's own domain held it. The nested magus then confines each step it runs to that step's own grants. The script's own `proc\exec` children and file bindings keep the policy above, with no target's layer. A merge queue hook gets every target's layer for its whole command, since the hook itself is usually a nested magus.

A nested magus is never granted magus's own state directory or socket directory. Its parent hands it a handle to each thing it needs, never its own state ([ADR 0066](../decisions/0066-a-nested-magus-receives-handles.md)): the proc socket and its token, the jobserver pipe make and cargo share a step's slots through, the lease in `BAGGAGE`, the sandbox mode and the broker policy the parent resolved. A child the kernel confines is handed the broker `off`, since it cannot read the broker's handshake. A nested magus starts no broker and records no session, and without the sealing key it compiles its magusfiles again and keeps no guard policy snapshot. Its parent names the state directory the sandbox withholds in `MAGUS_STATE_WITHHELD`, so the nested magus says this once at debug level. The variable grants nothing. A state directory that is unreadable for any other reason still warns, as [MGS3061](../reference/codes/sandbox/MGS3061.md) or [MGS3063](../reference/codes/sandbox/MGS3063.md).

A **service spell** is left out of all three. That is the remote cache backend, and any spell that contributes no op a target could compose, such as a CI or secret provider. Its declaration names what it needs to reach its service, and the GitHub Actions spell's names the cache write token, which no target, script or hook should hold. The declaration reaches only the spell's own ops: a remote cache lookup or store runs under the workspace policy plus that spell's layer and no other spell's, with no target layer, and over an environment no target's `env\set` has touched.

### A lease narrows it further

A checkout that acts as a delegated worker gets a write grant NARROWER than the one above. When the sandbox is on and the acting lease resolves to a live [job](../guides/integrations/agents/leases.md) row with a parent and non-empty `paths.write`, the write grant inside the checkout becomes those paths (globbed against the workspace root), plus the cache directory and the private temp dir; reads are unchanged, grants outside the checkout keep their writes, and a refusal is recorded on the trail as a `sandbox_denial` naming the job. It is DERIVED from the row rather than declared again here, because the agent guard already grades writes against the same field and two declarations would let the kernel refuse something other than what the guard explains. A root job, an unknown job, and a workspace with no declared jobs are all unchanged.

A run is not a hook and knows no agent host's session, so it reads the checkout's own binding, the one the guard writes when a caller whose host names no session takes a job there, or its `BAGGAGE` claim. A run [the daemon](../guides/integrations/server.md) adopts claims the lease its client forwarded, and none when the client sent none, never the daemon's own `BAGGAGE`. That marker lives under the user state dir (`$XDG_STATE_HOME/magus/checkouts/<hash of the cache dir>/`), not in the cache dir. The cache dir is inside every run's write grant, so a marker there is one a confined run could rewrite to claim a wider lease.

### Environment scrubbing

The child environment is not inherited; it is **rebuilt from an allowlist**. The default keeps only a small, non-secret baseline: `HOME`, `USER`, `PATH`, locale and terminal vars (`LANG`, `LC_*`, `TZ`, `TERM`, and per-platform additions like `SHELL`, `PWD`, `XDG_*`). `TMPDIR` is replaced with the private temp dir. Every other variable is dropped, which is what keeps `AWS_*`, `GITHUB_TOKEN`, `VAULT_*`, `NPM_TOKEN`, `ANTHROPIC_API_KEY`, and their kind out of subprocesses. When variables are dropped, [MGS2003](../reference/codes/sandbox/MGS2003.md) records the count as an informational notice: the build may well have succeeded; the message exists so a behavior change from a missing variable is traceable.

A declaration opts specific variables back in through `env.passthrough`, at any of the [three layers](#declaring-what-a-tool-needs). The go spell passes every Go variable but `GOROOT`, which it [supplies from `go env`](spells.md#a-variable-from-a-command), which is why a sandboxed `go test` sees the same `GOFLAGS` and `GOEXPERIMENT` as an unsandboxed one; a workspace adds what no spell owns:

```yaml
sandbox:
  env:
    passthrough:
      - TF_PLUGIN_CACHE_DIR
      - "MISE_*"
```

Passthrough matching is **exact name or prefix pattern**: a pattern ends in a single `*` after a prefix of at least three characters that ends in `_`, so `MISE_*` matches every name starting with `MISE_`. A prefix has to end at a word boundary because `GO*` also matches `GOOGLE_APPLICATION_CREDENTIALS`; write such variables out by name. A malformed pattern is an error ([MGS2004](../reference/codes/sandbox/MGS2004.md)). PATH-shim runtime managers (mise, asdf) are the common legitimate reason a build needs passthrough; direnv is not part of this heuristic, since it hooks the shell prompt rather than adding a shim directory to PATH. When a manager's shim directory is still on PATH but the var it reads to pick a tool version (`MISE_DATA_DIR`, `ASDF_DIR`) was scrubbed, [MGS2006](../reference/codes/sandbox/MGS2006.md) fires as a targeted hint: the shim binary stays reachable and falls back to a system tool silently instead of erroring loudly.

A child's git reads no global config: magus sets `GIT_CONFIG_GLOBAL=/dev/null` in every child's environment. `~/.gitconfig` and `~/.config/git/config` stay outside the policy, and git refuses to start on a global config it cannot read, where it skips a missing one. The system config under `/etc` is still read. A script that commits gives git its identity through the environment, `GIT_AUTHOR_NAME`, `GIT_AUTHOR_EMAIL`, `GIT_COMMITTER_NAME` and `GIT_COMMITTER_EMAIL`, set with `os\withEnv` or `env\set`. To hand children a config file instead, pass `GIT_CONFIG_GLOBAL` through and point it at a file the policy grants.

A magusfile's `env\set` and `env\unset` change **that run's** environment only. Each run keeps its own overlay over the process environment, and its children start from the overlay, so in a daemon one run's `env\set` never reaches another run or the daemon itself. Under a policy the overlay is laid over the scrubbed base, never over the host's environment.

Env scrubbing runs in **pure Go**, independent of any kernel support, so it is enforced on every platform whenever the sandbox is on.

### The proc socket is withheld and tokened, independent of the sandbox mode

`MAGUS_PROC_SOCKET`, `MAGUS_PROC_TOKEN` and `MAGUS_SERVER_ADDRESS` are magus's own pool pointers, not user configuration. Anything that can drive the proc socket can ask magus to run work outside the caller's confinement, so magus strips all three from **every** op subprocess.

This holds **regardless of `sandbox.mode`**, and that distinction matters because the sandbox is off by default. With the sandbox on the vars are absent from the environment allowlist. But "off" rebuilds nothing (the child would otherwise inherit the whole parent environment), so the withholding is carried by an explicit code path (`childEnv`) that runs either way. Turning the sandbox off relaxes filesystem and secret-env confinement; it does **not** hand magus's daemon pointers to spells. When a pointer is withheld from a child, magus logs [MGS2008](../reference/codes/sandbox/MGS2008.md) at debug level naming the var, so a subprocess that cannot see it (or magus's own tooling, which reads an inherited socket as "already running under a parent magus") has a traceable reason instead of a mystery.

The one case that keeps them is a **recursive `magus` invocation**: the same trusted binary re-executing itself, which genuinely needs daemon coordination. For that case magus re-injects the vars as explicit overrides on the child (also logged under [MGS2008](../reference/codes/sandbox/MGS2008.md)).

Reaching the socket is not enough to use it, but only part of it is tokened. On the daemon socket, the `/proc/` endpoints (the ones that run work) require the socket's token: `MAGUS_PROC_TOKEN` for a nested magus, or the `<socket>.token` file (mode 0600) beside the socket for a client that found it on disk. The rest of the daemon socket is guarded by the kernel's report of the peer's uid, so anything running as you reaches it. The machine-wide broker socket (`broker-<protocol>.sock`) opens every connection with a handshake instead: the broker writes `broker-<protocol>.sock.handshake` (mode 0600) beside it before it accepts, including when a supervisor bound the socket, sends a handshake frame, and refuses a hello that does not carry the value in that file. The socket directory is `$XDG_RUNTIME_DIR/magus/`, else `<user cache dir>/magus/run/`, and only with neither `/tmp/magus-<uid>/` (never `$TMPDIR`, which a harness may point inside the workspace). None of the first two is granted to a sandboxed run, so a confined child can neither read the token or handshake file nor unlink the socket and bind its own in its place.

## How a target's declared footprint becomes the allowlist

The sandbox and the operation model meet here: **a target's declared needs are its footprint, and the footprint is the allowlist.**

A target runs a spell with `cwd = project.Dir` and may only walk **down** from there (see [operations.md](operations.md) and the workspace-scope rule). Its legitimate reach is: the project subtree it owns, the system paths in the default footprint, and what the workspace, its project's spells and the target itself declare. Anything a target reaches for beyond that set is, by construction, something it did not declare, which is exactly the signal a denial carries. A denied read is not just "access failed"; it is "this tool tried to touch something outside its declared footprint," and that is the supply-chain tell the model is designed to surface.

One boundary sits adjacent to but outside the sandbox policy: **descendant project scope.** A spell dispatched on a parent project must stop at the boundary of any registered descendant project nested inside it. When a write-mode dispatch crosses into a descendant's tree (typically a recursive glob like `prettier --write '**/*.md'` reaching into `api/docs`), the auditor raises [MGS3001](../reference/codes/sandbox/MGS3001.md) and fails the target. The audit happens after the tool writes, so it cannot roll the change back; it prevents the run from succeeding. Landlock cannot enforce this boundary beforehand because both trees are inside the workspace allowlist. That is why MGS3001 lives on the MGS3xxx (audit) rail rather than the MGS2xxx (sandbox) rail.

<!--diagram:sandbox-->

## Platform reality: two enforcement layers

The sandbox is enforced by **two layers that run together**, and exactly one of them is platform-dependent.

- **Kernel layer (Linux 5.13+ and macOS).** magus never confines itself. It confines each **child** it starts: the child begins as magus re-executed under the name `magus-sandbox-launch`, carrying the policy's compiled landlock ruleset on a descriptor. The launcher applies the ruleset to itself, closes the descriptor, and execs the command in its place, with the environment, working directory and descriptors magus prepared. Landlock is inherited across `fork+exec`, so the command and everything it starts are confined; it needs no root. magus probes the running kernel's landlock ABI (v1 = 5.13, v2 = 5.19 adds REFER, v3 = 6.2 adds TRUNCATE, v5 adds device ioctls, v6 scopes signals and abstract unix sockets to the child) and asks only for the rights that ABI knows. Paths in the allowlist that do not exist on the host are skipped; the kernel denies unlisted paths anyway. On macOS the child starts under `/usr/bin/sandbox-exec` instead, reading a deny-by-default Seatbelt profile from a descriptor (`-f /dev/fd/3`), generated from the same rules: the same read, write and exec grants, the same lease narrowing, cache dir and private temp dir. Seatbelt is inherited across `fork+exec` too. A missing writable path a declaration may create is made first on both.
- **Binding layer (every platform, pure Go).** magus's own `fs`, `archive`, `crypto` and `http` bindings, and Buzz's own `fs`, `io` and `os` functions, check the policy before touching a path, and the exec binding checks the resolved binary before spawning it. Buzz's `os.execute` forks through the same exec path, and its `os.env` reads through the env allowlist. This is what produces the friendly `MGS2001` / `MGS2002` / `MGS2007` messages, and it runs regardless of kernel support.

Because magus itself is never confined, one daemon process serves many workspaces, each under its own policy, with no process-wide state to agree on: the ruleset is built per child from that run's policy. In-process Buzz (a magusfile, a spell, a `magus buzz` script) rests on the binding layer alone on every platform; the kernel layer confines what it starts.

On Linux and macOS both layers run, and the kernel layer is the backstop that also closes the residual TOCTOU window the user-space path check leaves open for a child's own file access.

On **Windows, or Linux older than 5.13** (or with the LSM disabled), the kernel layer is unavailable. So is macOS where `sandbox-exec` cannot apply a profile: a process already inside another sandbox cannot start a second one, so a magus started by a confined process, a nested magus included, has no kernel layer of its own and stays under its parent's. In `best-effort` mode each child runs under the **binding layer only**: magus prints [MGS2005](../reference/codes/sandbox/MGS2005.md) once per top-level invocation (never from a nested magus) and continues. In `required` mode it stops with [MGS2012](../reference/codes/sandbox/MGS2012.md), naming why and what to do on that platform, both when the sandbox is applied and at each child, so no path starts one unconfined.

The kernel layer lives in the `libs/safetyscissors/sandbox` module, which a Go program can use without magus. magus asks it one question, whether it confines here, for landlock and Seatbelt alike, and its `required` default refuses Windows with a typed error.

### Confiners: the kernel and the layers that stack on it

magus reaches the kernel layer through a `Confiner` (`internal/sandbox`): `Supported` says how far the host can confine a child, and `Confine` rewrites the child's command to run under the policy's resolved rules. `Supported` returns `(ok bool, err error)`: `ok` with a nil `err` is full confinement; `ok` with a `*PartialError` is partial, and the error names what is missing; not `ok` is none, and `err` says why. `Kernel` answers partial on Linux below landlock ABI 3. The built-in one is `Kernel`, and a policy uses it unless built with `WithConfiner`. A confiner decides nothing about modes: magus calls `Supported`, then `required` needs full confinement and refuses with MGS2012 short of it, while `best-effort` confines whenever `ok` is true, warns with the `*PartialError` when there is one, and warns and runs the child unconfined when `ok` is false.

A provider that adds a layer, such as a container or a VM wrapper, follows three rules:

- **It stacks on `Kernel`, never replaces it.** Its `Confine` calls `Kernel`'s first on the same command and then wraps what that produced, and its `Supported` answers no more than `Kernel`'s does. Under `required` the kernel's guarantee is the floor; a provider only narrows further.
- **magus should prove it with a canary.** A provider is code magus does not own, so before trusting it, magus runs a confined child that writes outside the policy and checks that the write failed. A provider whose canary write lands confines nothing.
- **It keeps host paths identical.** The rules name host paths, and the child is handed them verbatim in its arguments, environment and working directory. A provider that mounts the workspace or the cache at another path breaks every one of them.

No provider ships yet; the seam exists so one can be added without touching spawn.

macOS tools that find their temp dir through `confstr` rather than `TMPDIR`, such as `/usr/bin/mktemp` with no template, reach the shared per-user temp dir, which the policy does not grant, and fail under the kernel layer.

What that degradation means precisely:

- **What goes through a binding is still checked.** A magusfile's `fs\write`, `archive\uncompress` or `http\upload` outside the allowlist is refused, and the first binary a step execs is checked. Env scrubbing is pure Go and applies on every platform.
- **What is lost is confinement of the subprocess.** This is the ordinary case rather than an exotic one: the binding layer checks what _Buzz_ does, plus the binary path at spawn. Once `sh`, `go test`, `cargo` or `prettier` is running, its reads and writes are arbitrary code that no user-space Go check can observe. The kernel layer is the only one that confines a subprocess, so where it is absent, Windows always, a build step can read any file the user can, inside or outside the workspace. Treat those hosts as having **no filesystem sandbox for build steps**: the exec check still fires, and nothing after it does.
- **The binding layer is not a complete boundary even for Buzz.** It covers the bindings that were written to consult it. Code that reaches the filesystem another way is outside it. When that matters, use `required`.

## What the sandbox does not confine

Being explicit about the boundary is part of the threat model:

- **It is off unless you turn it on.** `sandbox.mode` defaults to `off`, so on a
  default installation none of this section's confinement runs, including the env
  scrubbing, which needs a policy to exist. magus's own workspace does not turn it on.
  Everything below describes the sandbox when it is on.
- **A subprocess's filesystem access is confined only on Linux 5.13+ and macOS.** The
  binding layer covers magus's own bindings and the binary path at spawn; the kernel
  layer is what covers the process afterwards. Without it a build step reads whatever
  the user can, unless `required` refused to run it. See the degradation notes above:
  this is the ordinary case on Windows, not an edge one.
- **magus's own process is never kernel-confined.** In-process Buzz is held by the
  binding checks alone, and a Buzz path to the filesystem, a socket or native code
  that no binding checks is outside the sandbox: `os.Socket` opens a connection no
  check sees. FFI `zdef` calls native code directly, so it is off unless magus.yaml
  declares `buzz_ffi: true`. Declared, it reaches magusfiles and `magus buzz` scripts,
  never spells.
- **A child writing a control file is not stopped.** The kernel layer cannot deny a
  path inside a grant; only the binding checks refuse [control files](#control-files).
- **Pathname unix sockets are reachable.** Connecting to a socket file is not a
  filesystem access landlock controls before ABI 9, and magus does not yet ask for that
  control, so a child can talk to any socket whose path it can name (a docker or
  ssh-agent socket, say) even outside the grant. ABI 6 scopes only abstract sockets.
- **An undeclared input is not detected.** The allowlist governs what a step _may_ reach,
  not what it _declared_. A target that reads a file it never declared runs fine, and the
  read contributes nothing to the cache key, so a later change to that file replays a
  stale result with no warning. Declaring inputs completely is the author's job, and
  nothing checks the work.
- **Network egress is not sandboxed at all.** magus does not use landlock's network rules. A compromised spell with no token in its environment can still reach an arbitrary host, including localhost, RFC1918 ranges, and the cloud metadata endpoint (`169.254.169.254`). Treat any URL reachable from a magusfile as trusted. An audit log for the `http.*` bindings used to sit here and was removed: it observed only that one binding, so it saw neither magus's own traffic (self update, remote cache) nor anything a subprocess did, which is where nearly all outbound traffic originates. A record of one narrow slice, presented as network auditing, invites more trust than it earns. An opt-in network policy remains the intended fix, and it has to sit below the subprocess boundary to mean anything.
- **In-memory secret theft from magus itself.** If magus holds a secret in memory when a spell runs, landlock cannot help; the sandbox confines the tool's filesystem and environment, not magus's own address space.
- **Descendant-boundary writes** fail the target through [MGS3001](../reference/codes/sandbox/MGS3001.md); the audit cannot undo an external tool's prior write.

## Diagnostic map

Every sandbox violation maps to a boundary described above.

| Code                                                                       | Fires when                                                                                      | Layer / disposition                             |
| -------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------- | ----------------------------------------------- |
| [MGS2001](../reference/codes/sandbox/MGS2001.md) PathReadDenied            | read of a path outside the read allowlist                                                       | binding + kernel; denied                        |
| [MGS2002](../reference/codes/sandbox/MGS2002.md) PathWriteDenied           | write to a path outside the write allowlist, or to a control file                               | binding + kernel (control files: binding only)  |
| [MGS2003](../reference/codes/sandbox/MGS2003.md) EnvStripped               | child env rebuilt; secret-bearing / unlisted vars dropped                                       | pure Go; informational                          |
| [MGS2004](../reference/codes/sandbox/MGS2004.md) AllowlistUnresolved       | a sandbox declaration (workspace, spell or target) or passthrough entry cannot be honored       | load or policy build; nothing runs              |
| [MGS2005](../reference/codes/sandbox/MGS2005.md) SandboxUnsupported        | the kernel cannot confine a child in `best-effort` mode; binding layer only                     | once per top-level invocation; fallback         |
| [MGS2006](../reference/codes/sandbox/MGS2006.md) PathShimSuspected         | a mise/asdf shim directory is on PATH but its data var was scrubbed                             | heuristic hint                                  |
| [MGS2007](../reference/codes/sandbox/MGS2007.md) ExecDenied                | execve of a binary whose resolved path is outside the exec allowlist                            | binding + kernel; denied                        |
| [MGS2008](../reference/codes/sandbox/MGS2008.md) ProcSocketWithheld        | magus socket withheld from an op subprocess, or re-injected into a recursive `magus` invocation | debug-level note                                |
| [MGS2010](../reference/codes/sandbox/MGS2010.md) SandboxWeakened           | a nested or forwarded run asked for a weaker sandbox mode than the run it belongs to            | fail closed; nothing runs                       |
| [MGS2012](../reference/codes/sandbox/MGS2012.md) SandboxRequired           | `required` mode where the kernel cannot confine a child (no landlock or Seatbelt, ABI below 3)  | fail closed; nothing runs                       |
| [MGS3001](../reference/codes/sandbox/MGS3001.md) DescendantBoundaryCrossed | a write-mode walk crossed into a registered descendant project                                  | audit rail; target fails, write not rolled back |

## Glossary

| Term                   | Definition                                                                                                                                                                                                                                                                                   |
| ---------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Policy**             | The immutable per-workspace sandbox record: a filesystem `Ruleset`, an env `Allowlist`, a private temp dir, the mode, and a frozen base-env snapshot. A nil policy means the sandbox is off.                                                                                                 |
| **Rule**               | One filesystem allowlist entry: a resolved path plus `read` / `write` / `exec` bits. Access is granted to a path at or beneath a rule with the matching bit.                                                                                                                                 |
| **Footprint**          | The set of paths and env vars a target legitimately touches: its project subtree, the system paths, and what the workspace, its spells and the target declare. It is the allowlist.                                                                                                          |
| **Control file**       | A file inside the write grant that another tool runs code from later (`.git/hooks`, `magus.yaml`, `.envrc`, `.claude/`, ...). The binding layer refuses writes to it; the kernel layer cannot.                                                                                               |
| **Launcher**           | magus re-executed as `magus-sandbox-launch` to start one child: it applies the child's landlock ruleset to itself and execs the command. A program embedding magus calls `magus.MaybeLaunchSandbox()` first in `main` so its children can start this way.                                    |
| **Kernel layer**       | Linux landlock, applied by the launcher to each child before it execs the command, or macOS Seatbelt through `sandbox-exec`; inherited by everything that child starts. Absent on Windows and pre-5.13 kernels; partial below landlock ABI 3.                                                |
| **Binding layer**      | The pure-Go checks magus's own `fs`, `archive`, `crypto`, `http` and exec bindings, and Buzz's own `fs`, `io` and `os`, run before an operation. Enforced on every platform; the only layer for in-process Buzz, and the only one at all where the kernel layer is absent.                   |
| **Env scrubbing**      | Rebuilding the child environment from the allowlist, dropping every unlisted (including secret-bearing) variable. Pure Go, on every platform, but it needs a policy, so it runs only when the sandbox mode is not `off`. With the sandbox off a child inherits the whole parent environment. |
| **Passthrough**        | The `env.passthrough` opt-in, at any declaration layer, that adds exact names or prefix patterns (`NAME_*`) back into the child environment.                                                                                                                                                 |
| **SandboxUnsupported** | The `ErrUnsupported` fallback: the kernel layer is unavailable, so only the binding layer runs (MGS2005), or, in `required` mode, nothing does (MGS2012).                                                                                                                                    |

## See also

- [codes/sandbox/README.md](../reference/codes/sandbox/README.md): the sandbox diagnostics landing page and the full MGS2xxx index.
- [operations.md](operations.md): the Operation and Target model whose declared footprint the sandbox confines.
- [targets.md](targets.md): the workspace-scope "descend only, never ascend" rule and the resolved-path guarantee.
- [config.md](../reference/config.md): the `sandbox.*` configuration keys (`mode`, `allow`, `env.passthrough`).
- [server.md](../guides/integrations/server.md): the long-running daemon and the runs it adopts from clients.
