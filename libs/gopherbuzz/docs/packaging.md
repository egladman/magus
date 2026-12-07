# Packaging a Buzz application

`buzzpack` turns a Buzz program and the Go functions it calls into one
executable. On macOS the executable sits in a signed `.app`. On Linux it comes
with a desktop entry and an icon.

The package API is `libs/gopherbuzz/package` (Go package `pack`). The command is
`libs/gopherbuzz/cmd/buzzpack`. The executable's runtime is
`libs/gopherbuzz/package/host`.

## What a build does

1. Reads `buzzpack.yaml` and refuses what it cannot package, every refusal at once.
2. Writes a Go `main` package to `gen/buzzpack/<executable>/` beside the manifest.
   It holds one generated `main.go` and a `bundle/` directory with a copy of every
   Buzz source and asset, which `main.go` embeds.
3. Runs `go build` on that package inside the application's own Go module.
4. Lays out the platform's files in the output directory.

The stage under `gen/buzzpack` is build output. Keep it out of version control.
A build replaces it whole, and refuses to if `main.go` there is not one it wrote.

At run time the host creates one gopherbuzz session and registers `std`. It then
registers each source with `SetModuleDecls` under its import path, provides the
application's modules and runs the entry module's `main(args)`. Nothing is read
from disk: a file import that no source or native answers fails.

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
  gen/buzzpack/notes/       the host buzzpack writes; ignored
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

| Key                             | Meaning                                                                               |
| ------------------------------- | ------------------------------------------------------------------------------------- |
| `name`                          | What a person sees: the `.app`'s name and the menu entry.                             |
| `executable`                    | The binary's file name.                                                               |
| `bundle_id`                     | Reverse-DNS identifier. It names the code signature and the desktop file.             |
| `version`                       | One to three numbers joined by dots.                                                  |
| `icon`                          | A square PNG, at least 512 pixels a side.                                             |
| `entry`                         | Import path of the module whose `main` runs.                                          |
| `sources`                       | Directories of `.buzz` files. `prefix` goes in front of each import path.             |
| `natives`                       | Go functions of type `host.NativeFunc`, by package import path and name.              |
| `assets`                        | Directories embedded whole. `prefix` goes in front of each embedded path.             |
| `bytecode_cache`                | `true` keeps compiled chunks in the user's cache directory between launches.          |
| `tags`                          | Go build tags for the host.                                                           |
| `darwin.minimum_system_version` | `LSMinimumSystemVersion`. Required on macOS.                                          |
| `darwin.sign_identity`          | The `codesign` identity. Left out, the bundle is signed ad hoc.                       |
| `darwin.info`                   | More `Info.plist` keys, each a string or a bool. A key buzzpack writes is refused.    |
| `linux.categories`              | The desktop entry's menu categories.                                                  |
| `linux.comment`                 | The desktop entry's tooltip.                                                          |

Every path is relative to the manifest and stays under its directory. An unknown
key is refused.

A source's import path is its path under its `dir`, less `.buzz`, behind the
tree's `prefix`. `ui/kit.buzz` is `import "kit"` and `gen/domain/items.buzz` is
`import "domain/items"`. Two files with one import path are refused. So is a
source directory that overlaps `gen/buzzpack`: name `gen/domain`, not `gen`.

## Natives

A native package exports one function:

```go
package kit

func Modules(app host.App) []buzz.Module {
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
the application's own sources, which the host has already registered. An extern
with no native fails the import that needs it.

`host.App` carries the name, bundle id, version and `Assets`, an `fs.FS` of the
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

Pin buzzpack to the gopherbuzz the application links, so the generated host and
the `host` package it imports are one version:

```sh
go get -tool github.com/egladman/magus/libs/gopherbuzz/cmd/buzzpack
```

The `bundle` target stops copying `Info.plist`, calling `sips`, `iconutil` and
`codesign`, and depending on `build`. It becomes:

```buzz
export fun bundle(ctx: magus\Context, args: [str]) > void !> any {
    ctx.readsFiles(["buzzpack.yaml", "ui/**/*.buzz", "gen/domain/**/*.buzz", "assets/**", "icon.png", "**/*.go", "go.mod", "go.sum"]);
    ctx.writesFiles(["dist/notes.app/**", "gen/buzzpack/notes/**"]);
    _ = proc\exec("go", ["tool", "buzzpack", "--manifest", "buzzpack.yaml", "--out", "dist"]);
}
```

`cmd/notes/Info.plist` goes away: its keys that buzzpack does not write move to
`darwin.info`. `cmd/notes/main.go` goes away too, once its setup is a native.
`go tool buzzpack --check` reports refusals without writing, for a lint target.

## Limits

- No precompiled bytecode. gopherbuzz saves a chunk only after it has run the
  chunk, and compiling a module runs the modules it imports. A build cannot
  produce chunks without running the application. `bytecode_cache: true` uses
  the same cache at run time instead: the first launch of a version compiles and
  stores, and later launches load what was stored.
- Type errors surface at launch. The natives are Go, so buzzpack cannot type-check
  the program without the built host. A build parses every source and checks
  that the entry declares `main`. Run the packaged executable in a test.
- No cross-building. A build targets the platform it runs on.
- Ad hoc signing satisfies the local machine. Distribution needs a Developer ID
  in `darwin.sign_identity` and notarization, which buzzpack does not do.
- One executable per manifest, and no installer for either platform.
