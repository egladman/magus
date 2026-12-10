---
title: Name a container API
description: Tell magus which container tool to talk to by setting user.container.socket to its socket, for Docker Desktop, colima, podman machine, OrbStack and Lima on macOS. Covers what magus doctor prints, why nothing is detected, mounts and persistent directories, the platform refusal, and pruning.
tags: [container, container api, socket, macos, docker desktop, colima, podman, orbstack, lima, doctor, config]
---

# Name a container API

`container\layer` runs a program in a Linux container. On macOS a container needs a small
Linux virtual machine, and a tool you installed (Docker Desktop, colima, podman machine,
OrbStack or Lima) starts and owns it. magus does not start, stop or choose that tool. You
tell it where the tool listens, once, and it connects there.

That address is the container API: what answers at a socket, a file that programs open
to talk to a service on the same machine. You name it in one line of your user config.

> [!NOTE]
> The `container` module is built from [ADR 0075](../../decisions/0075-a-process-run-in-a-container-writes-one-image-layer.md),
> which is proposed. The key and `magus doctor` are the first parts built. `magus container
> ping`, which connects and prints what answered, is planned and not built yet.

## Set the key

1. Start your container tool, so its socket exists.
2. Find its socket path (the table below).
3. Open your user config file:

   | platform | user config file                                                                      |
   | -------- | ------------------------------------------------------------------------------------- |
   | macOS    | `~/Library/Application Support/magus/magus.yaml`                                      |
   | Linux    | `$XDG_CONFIG_HOME/magus/magus.yaml`, or `~/.config/magus/magus.yaml` when it is unset |

   On every platform an absolute `$XDG_CONFIG_HOME` wins. On macOS with it unset,
   `~/.config/magus/magus.yaml` is not read, and nothing says so.

4. Add the key, with the path written out in full:

   ```yaml
   user:
     container:
       socket: unix:///Users/<you>/.colima/default/docker.sock
   ```

   Three slashes after `unix:` are right: the first two end the scheme and the third
   begins the absolute path. A path starting with `~` or `$HOME` is not expanded, and the
   call fails with `container: the container API socket "..." is not an absolute path`.
   Only `unix://` is accepted; `tcp://` and `ssh://` are refused.

5. Run `magus doctor` and read the `container-api` line (below).

The key lives only in the user config. It has no environment variable and no flag. A
`magus.yaml` committed in a repository that sets it is an error: the socket belongs to
your machine, so it does not belong in a file your team shares.

## Where each tool listens

| tool           | socket                                                                                                   | notes                                                                                                   |
| -------------- | -------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------- |
| Docker Desktop | `/var/run/docker.sock`                                                                                   | Exists only while Settings, Advanced, "Allow the default Docker socket to be used" is on.               |
| colima         | `~/.colima/default/docker.sock`                                                                          | Releases before v0.4.0 used `~/.colima/docker.sock`. `colima status` prints the path your version uses. |
| podman machine | the path `podman machine inspect` prints, such as `~/.local/share/containers/podman/machine/podman.sock` | Podman serves Docker's API through a compatibility layer, which is the one magus speaks.                |
| OrbStack       | `/var/run/docker.sock`                                                                                   | OrbStack links that path only when you gave it admin access.                                            |
| Lima           | a socket under `~/.lima/<instance>/sock/`                                                                | One directory per instance. List it with `ls` to see the file name your instance uses.                  |

Write `~` out as your home directory in the config. The tool's own commands help: the
Docker command line prints the endpoint of each of its contexts with `docker context ls`,
and magus reads none of that.

Apple's `container` tool is not supported. It serves its own API over a different
channel and has no socket.

## What `magus doctor` prints

With the key unset:

```text
container-api: user.container.socket is unset
  documented socket locations, listed as text and never tested:
  Docker Desktop: /var/run/docker.sock, present only while 'Allow the default Docker socket to be used' is on
  colima: ~/.colima/default/docker.sock (releases before v0.4.0: ~/.colima/docker.sock)
  podman machine: the path 'podman machine inspect' prints, such as ~/.local/share/containers/podman/machine/podman.sock
  OrbStack: /var/run/docker.sock, linked only with admin access
  Lima: ~/.lima/<instance>/sock/, one directory per instance
  set one in your user config: user.container.socket: unix://<path>
```

It is advice, not a failure. With the key set:

```text
container-api: user.container.socket is unix:///Users/<you>/.colima/default/docker.sock (not connected to)
```

"Not connected to" is literal. `doctor` never opens the socket, never checks the file
exists and never says whether the tool is running. A typo shows up only when a call
needs the socket, and then the call says which path it could not use.

## Why nothing is detected

Other tools search for a socket: an environment variable, then the active docker context,
then the usual paths. magus reads none of them, on purpose.

- Tools move. colima changed its socket path between releases and makes itself the active
  docker context each time it starts. A tool that follows the context switches to colima
  when you start it for another project, while the directories you kept for the first tool
  stay behind. The next build recompiles from nothing and nothing says why.
- A guess made in silence is a wrong answer you find out about later. A setting you wrote
  is the answer you meant.
- The cost is one line, written once per machine.

So an unset key is refused by name: every call that needs the container API fails and
names `user.container.socket` and the config file path to edit.

## What a process sees

A process runs in a container made from your image layout and sees three things, and
nothing else of your machine: the image's files, the directories named in `mounts`, and
the directories named in `persistentDirs`. No host environment variable crosses, the
home directory is not mounted and the socket is never passed in. Nothing runs
privileged.

### Mounts are read-only windows onto your checkout

```buzz
mounts: [container\Mount{ source = "vendor/db", destination = "/src" }]
```

`source` is a path inside your workspace, relative to it, and `destination` is where the
program sees it. magus hashes the directory before the process starts and again after it
stops, and the hash is part of the cache key. If the files changed in between, the layer
is refused and the error names the mount. That check exists because some tools cannot
enforce read-only: Lima cannot with virtiofs under one of its drivers, so a program could
write into your checkout.

Mounts are the slow path on macOS. Your files live on macOS and the program reads them
through a layer that crosses into the virtual machine. Mount sources, not build outputs.
Anything the program writes goes to the image, where it is fast.

A mount that your tool does not share fails when the container is created, and the
error names it. It never arrives as an empty directory.

### Persistent directories live in the machine, not in your checkout

```buzz
persistentDirs: [container\PersistentDir{ name = "ccache", destination = "/root/.cache/ccache" }]
```

A persistent directory is named, kept between processes, and lives on the Linux side of
the virtual machine, which is where the tools put fast storage. Use it for a compiler
cache or a package download directory.

|                  | mount            | persistent directory                         |
| ---------------- | ---------------- | -------------------------------------------- |
| lives            | in your checkout | in the container tool's machine              |
| the process may  | read             | read and write                               |
| in the layer     | never            | never                                        |
| in the cache key | its contents     | its name and destination only                |
| risk             | slow on macOS    | can change a result without changing the key |

The last row is the one to remember. A mount's contents are hashed, so a change rebuilds
the layer. A persistent directory's contents are not, so a stale one is invisible. Use it
only for content a tool validates itself.

Each carries the labels `magus.workspace` and `magus.use`, so you can find it with the
tool's own listing.

## Platform and emulation

An image is built for one machine type, such as `arm64` (Apple silicon) or `amd64`
(Intel). A layout's platform comes from the layout itself: the one you gave `image\pull`.
magus does not use your Mac's architecture or the container tool's.

If the container API cannot run that platform natively, the call is refused rather than
emulated. A compile that runs under emulation is many times slower and is the likeliest
reason for a build that seems to hang. Fix it by pulling a base for the architecture your
tool runs:

```buzz
final PLATFORM = image\Platform{ os = image\OS.linux, architecture = image\Architecture.arm64 };
```

amd64 on an Apple silicon Mac needs Rosetta, which Docker Desktop and colima ship
switched off. A setting for allowing emulation is planned and not built.

## Pruning

Layers and containers take disk in two places, and neither is cleaned for you yet.

- magus's cache holds each kept layer and a line describing it under the cache directory
  (`cache.dir`). Layers are kept until the cache is trimmed or cleared, and the cache
  size limit applies as it does to other entries.
- Your container tool's machine holds the images it loaded, stopped containers and
  persistent directories. magus loads a layout into the tool before each process, so
  images accumulate.

`magus clean` removing what magus labeled is planned and not built. Until it is, use the
tool's own commands:

```sh
docker system prune
docker volume ls --filter label=magus.workspace
podman system prune
```

Disk is not returned to macOS the moment you prune. Docker Desktop keeps one disk file for
its machine and gives space back only after images are deleted; on colima,
`colima ssh -- sudo fstrim -a` reclaims it.

## Related

- [Build an image one layer at a time](build-an-image-one-layer-at-a-time.md)
- [Image layers](../../concepts/image-layers.md)
- [ADR 0075](../../decisions/0075-a-process-run-in-a-container-writes-one-image-layer.md)
