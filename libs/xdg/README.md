# xdg

Use [xdg](xdg.go) to find the base directory for user files. Append your
tool's name to the returned path. For example, proofread keeps its state
under the `proofread` subdirectory of `StateDir()`.

| Function | Override | Contents |
| --- | --- | --- |
| `ConfigDir` | `XDG_CONFIG_HOME` | User settings |
| `StateDir` | `XDG_STATE_HOME` | History that should survive cache cleanup |
| `CacheDir` | `XDG_CACHE_HOME` | Files the tool can rebuild |

Only absolute paths override the defaults. If lookup fails, return the error
to the caller. [Tests](xdg_test.go) cover platform defaults and overrides.
