# Container examples

Each file is a magusfile for a small project that writes image layers by running a
process in a container. Each `container\layer` call adds one layer, and each call is
its own target. The container API is the one `user.container.socket` names in your user
config.

| Example                                              | Shows                                                                                 |
| ---------------------------------------------------- | ------------------------------------------------------------------------------------- |
| [compile-from-source.buzz](compile-from-source.buzz) | a toolchain layer over a pinned base, a compile over a mount, a small image placed from it |
