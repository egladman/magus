# Container examples

[Compile from source](compile-from-source.buzz) builds a toolchain layer,
mounts the source, and copies the compiled program into a smaller image.
Each `container\layer` call runs in its own target.

Set `user.container.socket` to the container API endpoint. For a build
that compiles on the host, see the [image examples](../image/).
