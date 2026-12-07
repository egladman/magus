# Packaging a Buzz application

`buzzpack` turns a Buzz program and the Go functions it calls into one
executable. On macOS the executable sits in a signed `.app`. On Linux it comes
with a desktop entry and an icon.

The package API is `libs/gopherbuzz/package` (Go package `pack`). The command is
`libs/gopherbuzz/cmd/buzzpack`. The executable's runtime is
`libs/gopherbuzz/package/launch`.

## What a build does

1. Reads `buzzpack.yaml` and refuses what it cannot package, every refusal at once.
2. Writes the launcher, a Go `main` package, to the directory `launcher` names.
   It holds one generated `main.go` and a `bundle/` directory with a copy of every
   Buzz source and asset, which `main.go` embeds. Beside them it writes
   `precompile/main.go`, a second program that links the same natives.
3. Runs `go run` on the precompile program inside the application's own Go module.
   It type-checks and compiles the entry module and every source it imports, and
   writes one chunk per source to `bundle/bytecode/`. A type error fails the build.
4. Runs `go build` on the launcher, which embeds the chunks with the rest.
5. Lays out the platform's files in the output directory.

The launcher's directory is build output. Keep it out of version control.
A build replaces it whole, and refuses to if `main.go` there is not one it wrote.

At run time the launcher creates one gopherbuzz session and registers `std`. It then
registers each source with `SetModuleDecls` under its import path, provides the
application's modules and runs the entry module's `main(args)`. Nothing is read
from disk: a file import that no source or native answers fails. Each source
runs from its embedded chunk: a launch type-checks and compiles nothing.

## The layout an application adopts

For an application named notes:

```text
notes/
  buzzpack.yaml
  go.mod                    requires gopherbuzz; pins buzzpack as a tool
  ui/                       hand-written Buzz
    app.buzz                the entry: fun main(args: [str]) > void
    kit.buzz                declares the renderer's externs
  gen/domain/               Buzz that buzzgen wrote from the Go domain
  gen/launcher/             the launcher buzzpack writes; ignored
  internal/kit/             Go natives behind ui/kit.buzz
  internal/appnative/       Go natives over the HTTP API
  assets/                   files the natives read at run time
  icon.png                  square, 512 pixels a side or more
  dist/                     the packaged application; ignored
```

## The manifest

```yaml
api_version: gopherbuzz.package/v1alpha1
name: notes
executable: notes
bundle_id: com.example.notes
version: 0.1.0
icon: icon.png
entry: app
launcher: gen/launcher
sources:
  - dir: ui
  - dir: gen/domain
    prefix: domain
natives:
  - package: example.com/notes/internal/kit
    func: Modules
  - package: example.com/notes/internal/appnative
    func: Modules
assets:
  - dir: assets
darwin:
  minimum_system_version: "14.0"
  info:
    LSApplicationCategoryType: public.app-category.productivity
    NSSupportsAutomaticTermination: false
    NSSupportsSuddenTermination: false
    NSLocalNetworkUsageDescription: notes finds your other devices on this network to sync with them.
linux:
  categories: [Office]
  comment: Keep short notes
```

| Key                             | Meaning                                                                            |
| ------------------------------- | ---------------------------------------------------------------------------------- |
| `name`                          | What a person sees: the `.app`'s name and the menu entry.                          |
| `executable`                    | The binary's file name.                                                            |
| `bundle_id`                     | Reverse-DNS identifier. It names the code signature and the desktop file.          |
| `version`                       | One to three numbers joined by dots.                                               |
| `icon`                          | A square PNG, at least 512 pixels a side.                                          |
| `entry`                         | Import path of the module whose `main` runs.                                       |
| `launcher`                      | The directory buzzpack writes the launcher to. A build replaces it whole.          |
| `sources`                       | Directories of `.buzz` files. `prefix` goes in front of each import path.          |
| `natives`                       | Go functions of type `launch.NativeFunc`, by package import path and name.         |
| `assets`                        | Directories embedded whole. `prefix` goes in front of each embedded path.          |
| `tags`                          | Go build tags for the launcher and the precompile program.                         |
| `darwin.minimum_system_version` | `LSMinimumSystemVersion`. Required on macOS.                                       |
| `darwin.sign_identity`          | The `codesign` identity. Left out, the bundle is signed ad hoc.                    |
| `darwin.info`                   | More `Info.plist` keys, each a string or a bool. A key buzzpack writes is refused. |
| `linux.categories`              | The desktop entry's menu categories.                                               |
| `linux.comment`                 | The desktop entry's tooltip.                                                       |

Every path is relative to the manifest and stays under its directory. An unknown
key is refused.

A source's import path is its path under its `dir`, less `.buzz`, behind the
tree's `prefix`. `ui/kit.buzz` is `import "kit"` and `gen/domain/items.buzz` is
`import "domain/items"`. Two files with one import path are refused. So is a
source directory that overlaps the launcher's: beside `launcher: gen/launcher`,
name `gen/domain`, not `gen`.

## Natives

A native package exports one function:

```go
package kit

func Modules(app launch.App) []buzz.Module {
    return []buzz.Module{{
        Name: "kit",
        Bind: func(s *buzz.Session, _ buzz.ModuleEnv) error {
            s.SetPrivateNatives("kit", map[string]vm.Value{
                "KitMount": vm.DirectValue("kit.KitMount", mount),
            })
            return nil
        },
    }}
}
```

`ui/kit.buzz` declares what Go provides and wraps it for the rest of the program:

```buzz
namespace kit;

extern fun KitMount(root: str) > str;

export fun mount(root: str) > str {
    return KitMount(root);
}
```

A `Bind` binds Go functions and nothing else. It never calls `SetModuleDecls` for
the application's own sources, which the launcher has already registered. An extern
with no native fails the import that needs it.

`launch.App` carries the name, bundle id, version and `Assets`, an `fs.FS` of the
embedded assets. Buzz reaches an asset through a native that reads it.

Work the Go side does before any Buzz runs, such as opening the database or
starting the HTTP server, belongs in a native the entry module calls.

## What a build writes

On macOS, in `dist/`:

```text
notes.app/Contents/Info.plist
notes.app/Contents/MacOS/notes
notes.app/Contents/Resources/notes.icns
notes.app/Contents/_CodeSignature/CodeResources
```

`sips` and `iconutil` scale the PNG into the `.icns`. `codesign` signs last, with
the bundle id as the identifier.

On Linux, in `dist/`:

```text
notes
com.example.notes.desktop
com.example.notes.png
```

The desktop entry says `Exec=notes` and `Icon=com.example.notes`. An
installer puts the executable on `PATH`, the entry in an `applications`
directory and the icon in an icon theme.

## A bundle target

Pin buzzpack to the gopherbuzz the application links, so the generated launcher
and the `launch` package it imports are one version:

```sh
go get -tool github.com/egladman/magus/libs/gopherbuzz/cmd/buzzpack
```

The `bundle` target stops copying `Info.plist`, calling `sips`, `iconutil` and
`codesign`, and depending on `build`. It becomes:

```buzz
export fun bundle(ctx: magus\Context, args: [str]) > void !> any {
    ctx.readsFiles(["buzzpack.yaml", "ui/**/*.buzz", "gen/domain/**/*.buzz", "assets/**", "icon.png", "**/*.go", "go.mod", "go.sum"]);
    ctx.writesFiles(["dist/notes.app/**", "gen/launcher/**"]);
    _ = proc\exec("go", ["tool", "buzzpack", "--manifest", "buzzpack.yaml", "--out", "dist"]);
}
```

`cmd/notes/Info.plist` goes away: its keys that buzzpack does not write move to
`darwin.info`. `cmd/notes/main.go` goes away too, once its setup is a native.
`go tool buzzpack --check` reports refusals without writing, for a lint target.

## Precompiled bytecode

The chunks live inside the executable, so its code signature covers them. The
application keeps no compiled code anywhere else, and writes none at run time.

The precompile runs no Buzz: no top-level statement executes and no extern is
called. A module's top level still runs at launch, in import order. Where a run
would bind a module's globals, the precompile binds placeholders, which is all
the type checker and the compiler read of them.

`bundle/bytecode/` holds one file per chunk, named by a digest of the bytecode
format and the source it was compiled from, and two stamps:

| File      | Holds                                                |
| --------- | ---------------------------------------------------- |
| `FORMAT`  | The bytecode format of the gopherbuzz that wrote it. |
| `SOURCES` | A digest of every source file's path and bytes.      |

At launch the launcher compares both stamps with itself. If either differs it uses
no chunk, says so on stderr and compiles every source. With matching stamps, a
chunk that is missing or does not decode is a bug: the launcher names it on stderr
and compiles that one source. A chunk in another format is never decoded.

A build fails, and names why, when a source does not type-check or a chunk holds
a constant the bytecode format cannot write.

## Limits

- A build calls each native function once. The precompile program needs the Go
  functions bound to check the externs against them. A native function that
  opens a window or a database when called does so during the build. Keep that
  work in a native the entry module calls.
- A launch still parses each imported source for its declarations.
- A source the entry module never imports is parsed and not type-checked.
- No cross-building. A build targets the platform it runs on.
- Ad hoc signing satisfies the local machine. Distribution needs a Developer ID
  in `darwin.sign_identity` and notarization, which buzzpack does not do.
- One executable per manifest, and no installer for either platform.
