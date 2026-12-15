---
title: go spell
generated_from: libs/spell/golang/spell.buzz
description: "Go toolchain spell: build, test, vet, fmt, mod-tidy, golangci-lint, and govulncheck as magus ops."
tags: [go, spell, golang, build, test, lint, tools]
---

# go

The `go` spell wires the Go toolchain into a magusfile: each op forks a `go` (or `gofmt`) subcommand directly, with no shell. Lint and vulnerability scanning run as `go tool` invocations so they resolve from the module's tool block rather than PATH.

**Runtime name:** `go` (source `libs/spell/golang/`)

**Version probe (go):** `go version`

## Passing arguments to ops

Every op is invoked as `go["<op>"](ctx, opts?)`. The first argument is the target's context, which is what carries the execution environment; the optional options map shapes the command itself:

| Key     | Type    | Description                                                                                                                                                                                                                                                                                                                                                                                                                                                                        | Source                                                                                         |
| ------- | ------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------- |
| `args`  | `[str]` | Extra arguments appended to the resolved command, replacing any trailing defaults the op declares (go-test's `./...`), so passing args also states the scope. Omit it and a bare `go["<op>"]()` keeps the defaults and forwards `magus run <target> -- <extra>` to the tool automatically; pass it to set the arguments explicitly, which replaces that passthrough. To keep the passthrough too, append the target's own `args` parameter: `{"args": ["-race", "./..."] + args}`. | [source](https://github.com/egladman/magus/blob/main/internal/interp/bindings/spell_object.go) |
| `stdin` | `str`   | Data written to the command's standard input.                                                                                                                                                                                                                                                                                                                                                                                                                                      | [source](https://github.com/egladman/magus/blob/main/internal/interp/bindings/spell_object.go) |


Working directory and environment are NOT options: they ride the context, as `go["<op>"](ctx.withCwd("sub"))` and `go["<op>"](ctx.withEnv({"CGO_ENABLED": "0"}))`. Only the context reaches the cache key, so an option-table cwd or env would change what the tool did while the key said otherwise; passing either as an option is an error.

Charms (the `:charm` suffix, e.g. `magus run test:rw`) are orthogonal: they patch the base argv, while these options add to it. See [Charms](../charms.md).

## go-build

-trimpath is a default: without it each checkout's absolute path is baked into the build ID, so checkouts of one source never share cache entries.

**Command:** `go build -trimpath '-p=$MAGUS_SLOTS'`

### Example

<!-- magus-run-recorder -->
```buzz
// Wire go-build into a `build` target. `magus run build` forks `go build`.
import "magus";
import "magus/spell/go";

magus\project({ "spells": [go] });

export fun build(ctx: magus\Context, args: [str]) > void {
    go["go-build"](ctx);
}
```

## go-clean

go rejects -cache/-testcache/-modcache/-fuzzcache combined with ANY package pattern ("cannot be used with package arguments"), in any order, so "./..." can only be safe on a fully bare invocation. defaultArgs cannot express that: it rides along even when `magus run <t> -- <extra>` forwards a flag. trailingArgs drops out the moment any arg is forwarded, keeping a bare `magus run go::go-clean .` identical to today (`go clean ./...`) while `-- -cache` (or -i/-r/-n/-x) reaches `go clean` with no pattern at all.

**Command:** `go clean ./...`

### Example

<!-- magus-run-recorder -->
```buzz
// Wire go-clean into a `clean` target: `magus run clean` forks `go clean ./...`.
import "magus";
import "magus/spell/go";

magus\project({ "spells": [go] });

export fun clean(ctx: magus\Context, args: [str]) > void {
    go["go-clean"](ctx);
}
```

## go-fmt

**Command:** `gofmt -d`

### rw

Replaces `-d` with `-w`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "replace",
    "path": "/0",
    "value": "-w"
  }
]
```

</details>

### Example

<!-- magus-run-recorder -->
```buzz
// go-fmt fails on misformatted files; the rw charm rewrites them in place.
// `magus run format` checks, `magus run format:rw` applies gofmt.
import "magus";
import "magus/spell/go";

magus\project({ "spells": [go] });

export fun format(ctx: magus\Context, args: [str]) > void {
    go["go-fmt"](ctx);
}
```

## go-fuzz

go refuses -fuzz across more than one package, so a fuzz run cannot ride go-test's `./...` default. The caller supplies `-fuzz <name> -fuzztime <d> <pkg>`; `-run '^$'` keeps the package's ordinary tests out of the fuzz run. external = reads because the mutator is randomized: the same tree can pass one run and crash the next, so a replayed pass proves nothing. That makes the doctor ask any composing target for skip_cache. A crasher lands in <pkg>/testdata/fuzz/<name>/, a path only the caller knows, so the composing target declares it as an output.

**Command:** `go test -trimpath '-p=$MAGUS_SLOTS' -run '^$'`

## go-generate

**Command:** `go generate ./...`

### Example

<!-- magus-run-recorder -->
```buzz
// Wire go-generate into a `generate` target: `magus run generate` forks
// `go generate ./...`.
import "magus";
import "magus/spell/go";

magus\project({ "spells": [go] });

export fun generate(ctx: magus\Context, args: [str]) > void {
    go["go-generate"](ctx);
}
```

## go-mod-download

**Command:** `go mod download`

### update

Replaces `mod` with `get`, replaces `download` with `-u`, inserts `./...`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "replace",
    "path": "/0",
    "value": "get"
  },
  {
    "op": "replace",
    "path": "/1",
    "value": "-u"
  },
  {
    "op": "add",
    "path": "/2",
    "value": "./..."
  }
]
```

</details>

## go-mod-edit

Edit is offline: it "reads only go.mod; it does not look up information about the modules involved" (go help mod edit), so the same tree always yields the same bytes. The write charm is therefore rw, not update.

**Command:** `go mod edit -print`

### rw

Drops `-print`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "remove",
    "path": "/2"
  }
]
```

</details>

## go-mod-json

Captures Go's structured module view for the spell's higher-level Buzz helper. This is deliberately a separate read-only op: `-json` and `-print` are distinct Go modes, while go-mod-edit remains the one command that applies derived edits. Quiet: the JSON exists to be parsed, and streamed it buried a failing step's cause.

**Command:** `go mod edit -json`

## go-mod-tidy

Tidy resolves against the module proxy, and an import go.mod does not require yet arrives at latest, so its result turns on what upstream serves today rather than on this tree alone. The write charm is therefore update, not rw.

**Command:** `go mod tidy --diff`

### update

Drops `--diff`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "remove",
    "path": "/2"
  }
]
```

</details>

### Example

<!-- magus-run-recorder -->
```buzz
// go-mod-tidy checks go.mod/go.sum with --diff (CI-safe); the rw charm drops
// --diff so `magus run tidy:rw` applies the changes.
import "magus";
import "magus/spell/go";

magus\project({ "spells": [go] });

export fun tidy(ctx: magus\Context, args: [str]) > void {
    go["go-mod-tidy"](ctx);
}
```

## go-run

**Command:** `go run`

### Example

<!-- magus-run-recorder -->
```buzz
// Run a repo-local Go tool through the spell instead of proc.exec. go-run has no
// useful bare form: name the package and its flags via the "args" option, which
// append after `go run`. This forks `go run ./cmd/gen-docs -out ./docs`.
import "magus";
import "magus/spell/go";

magus\project({ "spells": [go] });

export fun generate(ctx: magus\Context, args: [str]) > void {
    go["go-run"](ctx, {"args": ["./cmd/gen-docs", "-out", "./docs"]});
}
```

## go-test

`./...` is a default, not a fixed arg: a magusfile that passes args replaces it, so one package's tests need not compile every test binary in the module. A bare go.test(), or forwarding only flags, runs the whole tree. A forwarded testScope operand (`-- ./pkg`) replaces it. -trimpath matches go-build's: without it, a compiled test binary's build ID bakes in this worktree's absolute path, so the cache can never hit from another worktree at the same content.

**Command:** `go test -trimpath '-p=$MAGUS_SLOTS' ./...`

### cd

Appends `-covermode=atomic`, appends `-coverprofile=coverage.out`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "add",
    "path": "/-",
    "value": "-covermode=atomic"
  },
  {
    "op": "add",
    "path": "/-",
    "value": "-coverprofile=coverage.out"
  }
]
```

</details>

### debug

Appends `-v`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "add",
    "path": "/-",
    "value": "-v"
  }
]
```

</details>

### e2e

Appends `-tags`, appends `e2e`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "add",
    "path": "/-",
    "value": "-tags"
  },
  {
    "op": "add",
    "path": "/-",
    "value": "e2e"
  }
]
```

</details>

### integration

Appends `-tags`, appends `integration`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "add",
    "path": "/-",
    "value": "-tags"
  },
  {
    "op": "add",
    "path": "/-",
    "value": "integration"
  }
]
```

</details>

### Example

<!-- magus-run-recorder -->
```buzz
// go-test runs the suite; here with the race detector. Explicit args replace the
// op's `./...` default, so the scope rides along with the flags and `magus run test`
// forks `go test -race ./...`. The cd charm (`magus run test:cd`) adds the atomic
// coverage profile a CD pipeline ships.
import "magus";
import "magus/spell/go";

magus\project({ "spells": [go] });

export fun test(ctx: magus\Context, args: [str]) > void {
    go["go-test"](ctx, { "args": ["-race", "./..."] });
}
```

## go-vet

-trimpath: see go-test above; keeps vet's cache key worktree-independent too. ./... trails because go vet reads no flag after a package, so any forwarded arg drops it and the caller names the package. A forwarded file vets its package: go vet type-checks named files alone, so a multi-file package fails. A file ./... leaves out names no package.

**Command:** `go vet -trimpath '-p=$MAGUS_SLOTS' ./...`

### Example

<!-- magus-run-recorder -->
```buzz
// go-vet is static analysis, so it composes into the canonical `lint` target
// (alongside golangci-lint) rather than a bespoke `vet` target. `magus run lint`
// forks `go vet ./...`.
import "magus";
import "magus/spell/go";

magus\project({ "spells": [go] });

export fun lint(ctx: magus\Context, args: [str]) > void {
    go["go-vet"](ctx);
}
```

## golangci-lint

Invoked directly rather than through `go tool`: golangci-lint generates no code, so it has none of the generator/runtime lockstep that keeps protoc-gen-go pinned in go.mod. `go tool golangci-lint` also required the binary in the module's tool block, and a workspace that had not put it there got "no such tool" - the op could not run at all. On PATH it is pinned by whatever the workspace uses (mise, asdf, a system package), and the spell's observe probe records which.

**Command:** `golangci-lint run '--concurrency=$MAGUS_SLOTS' ./...`

### debug

Appends `-v`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "add",
    "path": "/-",
    "value": "-v"
  }
]
```

</details>

### rw

Inserts `--fix`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "add",
    "path": "/1",
    "value": "--fix"
  }
]
```

</details>

### Example

<!-- magus-run-recorder -->
```buzz
// golangci-lint runs as a `go tool` (resolved from go.mod's tool block). The rw
// charm inserts --fix, so `magus run lint:rw` applies the autofixable findings.
import "magus";
import "magus/spell/go";

magus\project({ "spells": [go] });

export fun lint(ctx: magus\Context, args: [str]) > void {
    go["golangci-lint"](ctx);
}
```

## govulncheck

Invoked directly rather than through `go tool`, for the same reason as golangCILint above: `go tool govulncheck` requires the binary in the module's tool block, and a workspace that had not put it there got "no such tool" - so the op could not run at all. On PATH it is pinned by whatever the workspace uses, and the OBSERVE probe records which, alongside the database date, for the targets that compose this op. There is no version probe: see the tools table above for why one would key every target in the project. `./...` is a default so explicit args can put `-format json` ahead of the pattern, and capture returns that stream to a caller that reads the verdict itself.

**Command:** `govulncheck ./...`

### Example

<!-- magus-run-recorder -->
```buzz
// govulncheck scans the module's call graph for known vulnerabilities, run as a
// `go tool` so it resolves from go.mod's tool block. Security scanning is static
// analysis, so it composes into the canonical `lint` target - not a bespoke
// `audit`/`security` target. (A slow scan can instead be gated in `ci`.)
import "magus";
import "magus/spell/go";

magus\project({ "spells": [go] });

export fun lint(ctx: magus\Context, args: [str]) > void {
    go["govulncheck"](ctx);
}
```

## scip

goPackages selects magus's in-process go/types indexer, which loads the patterns in args and re-indexes only the packages whose files moved. It loads packages through `go`, so the toolchain's version keys the index. Each other GOOS indexes only the packages with a file the host's build excludes and that GOOS selects. GOARCH stays the host's; amd64 and arm64 pair with all three. js pairs only with wasm, so it names both.

**Command:** `go ./...`

