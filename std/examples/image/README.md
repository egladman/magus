# OCI image examples

These magusfiles build files on the host and assemble them into images.
Start with [static Go](static-go.buzz) for a single binary in one layer.

| To build | Example |
| --- | --- |
| An index covering several platforms | [Multi-architecture](multi-arch.buzz) |
| A Go server with TypeScript assets | [Multiple stages](multi-stage.buzz) |
| Separate dependency and application layers | [Node and TypeScript](node-typescript.buzz) |
| A minimal filesystem with a home directory | [Distroless](distroless.buzz) |
| Configuration on a pinned base | [Configuration overlay](config-overlay.buzz) |
| A binary on a pinned runtime | [Extend a base](extend-base.buzz) |

When another project supplies a stage, declare the dependency with
`needs` and list its output in the image target's `readsFiles`.
