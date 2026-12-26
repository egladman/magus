---
title: Buzz modules live in their layer
order: 44
description: A Buzz module belongs to one of five layers; a generic library imports no magus module, and a product mechanism is embedded by the package that owns it.
tags: [design, principle, buzz, layers]
---

# Buzz modules live in their layer

A bare import such as `import "fs";` promises a generic library: one a person
could use in any program. Once a module in that namespace imports a magus
module or names a magus concept, the promise is false, and every script that
imports it inherits the workspace. A hook that wants a disk sample should not
open the workspace to get one. So each Buzz module sits in exactly one of five
layers, and the layer decides where its source lives and what it may import.

- **std** holds generic libraries: fs, json, lcov, result. They import no
  `magus` module and name no magus concept. Their sources live in `std/lib/`.
- **magus/\*** holds product mechanisms. Go implementations expose generated
  Buzz declarations, as in `magus/io`. A module written in Buzz lives with
  its owner, as `magus/diagram` does in `libs/diagram`.
- **spells** hold toolchain knowledge: how a go, node or buf project is built.
- **library** holds importable policy: `libs/analyzer`, and a guard rule library that is
  not built yet. Each is a nested Go module that also holds its Buzz sources. Both
  import std and `magus` modules only, and nothing under `hack/`, `magusfiles/` or
  another `libs/` path. The guard rule library may also import `libs/analyzer`. A
  workspace imports a library by path or pins it by registry path.
- **magusfiles and hack/** hold this repository's policy: what it trusts, what
  it gates, how it reclaims its own disk. A module a target imports or runs
  lives under `magusfiles/`: a guard rule in `magusfiles/guard`, an analyzer
  rule in `magusfiles/analyzer`, any other in `magusfiles/shared`. A script
  a person or an agent runs lives in `hack/`, and `magusfiles/` imports
  nothing from it. Buzz a workflow runs lives under `.github/actions/`. This
  layout is built in stages, so today one root `magusfile.buzz` and `hack/`
  still hold most of it
  ([ADR 0077](../../decisions/0077-hack-is-emptied-before-it-is-judged.md)).

A Go host module that reads the run, such as `emit`, which reads the resolved spells and
the lease, is registered beside the package that owns that state, as `splice` is, and
refuses rather than answers empty when the run's context is absent.

## Enforced by

- `TestStdLibRefusesMagus` in `std/lib_test.go` fails when a source under
  `std/lib/` imports a `magus` module, or when a `magus/` path is registered from
  a `std/lib/` source.
- `TestDiskModulesRegisterAtTheirMagusPaths` in `std/lib_test.go` holds the
  disk modules at their `magus/` paths, so the hook's import is the one the
  layer names.
- Planned, not yet written: a `hack/lint` analyzer fails a `.buzz` file under
  `libs/analyzer` or the guard rule library that imports a workspace path
  outside its own directory. It reads import statements, so the check is mechanical.

## Good

The disk sampler is a product mechanism, owned by the disk package and
registered at its magus path. The hook imports it by that path:

```buzz
import "magus/io" as disk;
```

## Bad

A std source that reaches into the workspace. The bare name promises a
library, and this one reads the magusfile:

```buzz
namespace fsx;

import "magus";
```

`TestStdLibRefusesMagus` refuses it: a source under `std/lib/` imports no
magus module.

## See also

- [Abstract at the right layer, or not at all](abstract-at-the-right-layer.md)
- [One source, every door](one-source-every-door.md)
- `std/lib.go`, where each module is registered
