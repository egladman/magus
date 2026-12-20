---
title: Setup
page_type: overview
description: Install magus from a signed release, verify it, set up your shell, and keep it current with magus self update.
tags: [install, download, release, self-update, ed25519, verify, signing]
aliases: [setup]
---

# Setup

magus ships as a single self-contained binary. No runtime, no package manager required.

## Install

```sh
curl --proto '=https' --tlsv1.2 -sSf https://eli.gladman.cc/magus/install -o install.sh
less install.sh
sh install.sh
```

Read the script before you run it. It downloads the current release, checks the signature, and installs the binary, the man pages, and the [`mgs` shorthand](setup/shell-setup.md#mgs-shorthand) under `~/.local`. `--dry-run` prints the whole plan without writing anything.

The only dependency is on the verification step: the script needs OpenSSL 3 with Ed25519 support on `PATH` to check the release signature. Stock macOS does not have it by default; see [macOS](setup/macos.md#openssl-3) for the fix.

In a hurry, and willing to give a network response your shell? `curl ... | sh` works too:

```sh
curl --proto '=https' --tlsv1.2 -sSf https://eli.gladman.cc/magus/install | sh
```

### Other ways

| Route                                           | When                                                  |
| ----------------------------------------------- | ----------------------------------------------------- |
| [Linux](setup/linux.md)                         | manual install, amd64 or arm64                        |
| [macOS](setup/macos.md)                         | manual install, Apple Silicon or Intel                |
| [Windows](setup/windows.md)                     | manual install, amd64 or arm64                        |
| [Container image](setup/container-image.md)     | run from an OCI image, or extract the binary from one |
| [mise](setup/mise.md)                           | you already manage tool versions with mise            |
| [Build from source](setup/build-from-source.md) | you want a local build, or a `noselfupdate` build     |

## Platform support

Every platform below gets a signed release archive built by the same pipeline, and every
published archive is the STATIC build: it links nothing, so it runs wherever its platform
runs. A dynamically linked build is supported but not published; see the per-platform
guides. They do not all get the same amount of testing, and it is more useful to say so
than to imply otherwise.

CI runs the full test suite on **linux/amd64 only**. Every other platform is built
by the release pipeline but not tested by it.

| Platform      | Testing                                                                                                                                      |
| ------------- | -------------------------------------------------------------------------------------------------------------------------------------------- |
| linux/amd64   | Full test suite on every CI run. The only continuously tested platform.                                                                      |
| darwin/arm64  | Not covered by CI, but it is the primary development platform, so the suite runs against it constantly by hand.                              |
| linux/arm64   | Not covered by CI. Built natively by the release pipeline; the release binary and the test suites have been executed on real arm64 hardware. |
| darwin/amd64  | Not covered by CI. Built natively by the release pipeline on an Intel runner, so it compiles and links, but **never executed**.              |
| windows/amd64 | Not covered by CI. Built natively by the release pipeline, so it compiles and links, but **never executed**.                                 |
| windows/arm64 | Not covered by CI. Cross-compiled, static only, **never executed**: the newest and least proven target.                                      |

Two consequences worth knowing before you pick a build:

- On **both Windows targets** nothing has run the binary end to end. windows/amd64
  has shipped for several releases and so has field use behind it; windows/arm64 is
  new and has none. If something behaves oddly there, that is worth reporting
  rather than working around.
- On **all Windows builds**, the Buzz JIT is newly enabled (it used to be disabled
  on Windows entirely) and its machine-code path has not executed on any Windows
  machine here. If a magusfile produces a result that looks wrong on Windows, set
  `BUZZ_JIT=0` and re-run: if the answer changes, that is a JIT bug to
  report. See the [gopherbuzz JIT notes](https://github.com/egladman/magus/blob/main/libs/gopherbuzz/README.md#which-platforms-this-has-run-on)
  for the full matrix.

<!--diagram:vcs-->

## Version control

magus drives the repository's own version control binary, and refuses one older than the
release it relies on with [MGS3005](../reference/codes/sandbox/MGS3005.md): git 2.54, jj 0.22,
Mercurial 4.5, Sapling 0.2.20230523. git's floor is a fix, not a flag. Before 2.54 a
histogram diff could shift its hunks, so which declarations a change lands in depended on
the git that read it.

## Next steps

- **[Verify the release](setup/verify.md)** before first run. Every build ships an Ed25519-signed `SHA256SUMS`; on a first install, verify it by hand rather than with the binary you just downloaded.
- **[Set up your shell](setup/shell-setup.md)** for tab-completion (bash, zsh, fish, PowerShell) and the `mgs` shorthand.
- **[Uninstall](setup/uninstall.md)** lists every path to delete: the binary, the man pages, the XDG state and config directories, and the workspace cache.

## Update

Run `magus self update` for the latest stable release or `magus self update v0.5.0`
for a specific release. Magus verifies the signed manifest and the download before
installing it. A failed verification stops the update. A file named `v0.5.0` in
the current directory cannot shadow a release.

### Signed releases

| Flag               | Effect                                 |
| ------------------ | -------------------------------------- |
| `--check`          | Report availability without installing |
| `--dry-run`        | Fetch and verify but do not swap       |
| `--version v0.4.2` | Pin to a specific tag                  |
| `--force`          | Allow downgrade or reinstall           |
| `--bin-dir <path>` | Install elsewhere instead of in place  |
| `-y` / `--yes`     | Skip the confirmation prompt           |

If a package manager installed Magus, use that manager to update it.
Builds compiled with `-tags noselfupdate` disable self updates.

### Local builds

Use an explicit path such as `magus self update ./magus-new`. Only do this
for an executable you trust. **Checking its version runs it with your
permissions**, even if the build stamp later disqualifies it. Magus cannot
authenticate a local build with a release signature.

Preview the source and destination with `magus self update --dry-run ./magus-new`.
The preview never executes the file. For an interactive install, inspect the
path and SHA-256 before agreeing to run the staged copy.

For unattended installation, supply the digest from an independently trusted
build record. Calculating it from the unverified file would approve whatever
bytes were there. Keep that record outside the control of the job or agent
requesting the install.

```sh
magus self update --yes --sha256 "$APPROVED_SHA256" ./magus-new
```

### Work already in progress

A running process keeps its original executable. Use `magus server status`
to inspect active work. A server that supports draining stops accepting work
on `magus server stop` and finishes accepted calls. For an older server, pause
submissions and stop it with its own build after the work completes.

Before an incompatible store migration, finish live jobs with their original
build. Writers predating the version checks must stop before migration.
If a connection drops after dispatch, inspect the job before retrying.

On Unix an update to an existing `magus` keeps its last executable at
`.magus-upgrade/magus` beside the installation. Use that executable directly
to inspect compatible state. It cannot reverse a store migration.
See the [command reference](../../reference/manpage/magus-self/) for options.

Release notes are in the [changelog](../../changelog/).
