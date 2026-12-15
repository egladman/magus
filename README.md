# magus

<p align="center">
  <picture>
    <source srcset="./assets/gopher.webp" type="image/webp">
    <img alt="magus gopher mascot" width="360" height="240" fetchpriority="high" src="./assets/gopher.png">
  </picture>
</p>

<!-- The coverage badges are measured by CI's coverage job on every push to main, rendered from that run's profiles by `magus run coverage-render .` in the CD site job, and published with the docs site. Nothing commits them. -->

<a href="https://github.com/egladman/magus/actions/workflows/ci.yaml?query=branch%3Amain"><img alt="CI" src="https://github.com/egladman/magus/actions/workflows/ci.yaml/badge.svg?branch=main"></a> <a href="https://github.com/egladman/magus/actions/workflows/cd.yaml?query=branch%3Amain"><img alt="CD" src="https://github.com/egladman/magus/actions/workflows/cd.yaml/badge.svg?branch=main"></a> <img alt="Go coverage" src="https://eli.gladman.cc/magus/assets/go-coverage.svg"> <img alt="Buzz coverage" src="https://eli.gladman.cc/magus/assets/buzz-coverage.svg"> <img alt="TypeScript coverage" src="https://eli.gladman.cc/magus/assets/typescript-coverage.svg"> <a href="https://pkg.go.dev/github.com/egladman/magus"><img alt="Go Reference" src="https://pkg.go.dev/badge/github.com/egladman/magus.svg"></a>

magus runs builds, tests, and other tasks across projects in a monorepo.
Each project defines its tasks in a `magusfile.buzz`. magus uses the dependency
graph to find which projects a change affects and reuses cached results when
the inputs match.

<!-- README terminal recordings are rendered by `magus run termcast-generate` from
     tapes/core-loop.capture. Re-record that real CLI session with `magus run
     termcast-record` when its output changes; commit the capture and SVG together.
     The same tool, cmd/magus-termcast, has a second mode: `magus run
     termshots-generate` runs its `shots` subcommand, which renders the static
     interactive-view SVGs used in the documentation. -->

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: light)" srcset="./assets/gen/core-loop-light.svg">
    <img alt="The first CI run checks five projects. The second reuses all five results. After a library changes, magus runs CI for the library and the app that imports it." src="./assets/gen/core-loop.svg" width="820">
  </picture>
</p>

## Getting started

[Install magus](docs/guides/setup.md) and run `magus init` at the
root of your repository. Each exported function defines a target. In this Go project,
the `ci` target runs `build` and `test` in parallel.

<!-- magus-run-recorder -->

```buzz
import "magus";
import "magus/spell/go";

magus\project({ "spells": [go] });

export fun build(ctx: magus\Context, args: [str]) > void { go["go-build"](ctx); }
export fun test(ctx: magus\Context, args: [str])  > void { go["go-test"](ctx); }

export fun ci(ctx: magus\Context, args: [str]) > void {
    ctx.needs(build, test);
}
```

```sh
magus run ci       # build and test
magus run ci       # reuse the results if the inputs are unchanged
magus affected ci  # limit the run to projects affected by your diff
```

The [getting started guide](https://eli.gladman.cc/magus/guides/getting-started/)
walks through your first pipeline. You can also try [Buzz in the browser](https://eli.gladman.cc/magus/playground/).

## Architecture

When the server is running, the CLI connects over a private Unix socket.
The server keeps track of workspaces, runs, and shared services.

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/gen/diagram-server-socket-light.svg">
  <img alt="The CLI connects to the server over a Unix socket. The server manages workspaces, runs, and services." src="docs/assets/gen/diagram-server-socket.svg">
</picture>

The [diagram definition](docs/site/diagrams/server-socket.buzz) names the packages.
magus draws the connections from the repository's dependency graph. CI regenerates
the diagram and fails if the committed files differ.

[Server architecture](docs/guides/integrations/server.md#architecture) · [Console screenshots](assets/screenshots/README.md) · [Documentation](https://eli.gladman.cc/magus/documentation/) · [Build from source](https://eli.gladman.cc/magus/development/) · [Contributing](CONTRIBUTING.md)
