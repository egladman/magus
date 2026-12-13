# Browser console

The console is a web app that displays data from the magus daemon.
Each [app](src/apps/) owns a task such as reviewing a diff or exploring
the dependency graph. The [desktop](src/desktop/) manages the launcher,
tabs, layout, and keyboard shortcuts.

## Add a view

If the new view uses an existing app's data, add a mode to that app.
For example, the graph app owns [diagrams](src/apps/graph/diagrams/).
For a separate task, create an app directory with a manifest in `app.ts`
and an entry point in `main.ts`. Register it in [the app list](src/apps/index.ts).

Use the [style guide](styles.md) for PatternFly components and shared
tokens. The [selector guide](selectors.md) covers class names, state,
and JavaScript hooks.

Run `magus run test console`. [Screenshots](../assets/screenshots/README.md)
show the desktop and mobile layouts.
