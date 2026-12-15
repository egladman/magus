# Console selectors

## Class-vs-ID convention

- **`pf-v6-*` classes are the ONLY borrowed class vocabulary.** Consume PF component/layout/
  utility classes as-is; do not re-skin, alias, or invent custom presentational classes that
  overlap them.
- **App hooks are IDs and `data-*`, never new classes** (`id="console-tabs"`, `data-tab-id`,
  `data-card`).
- **Accessibility is semantic elements + ARIA**, orthogonal to the classes: keep
  `<header>/<main>/<footer>` landmarks, real `<button>`, `role`/`aria-*`.
- **A PF-less bit gets its own component sheet** under `styles/components/<Name>/`, ID-scoped.
  Prefer a `pf-v6-u-*` utility or an ID-scoped rule first.

## Naming methodology (strict: the formula for every class we author)

PatternFly owns the `pf-v6-*` vocabulary; we consume it as-is and invent NOTHING that overlaps
it. But some bits have no PF component (the status bar, the ANSI log body, the graph stage, the
gantt, the keybinding table, ...) and we must author classes for them. Every such class MUST
follow the formula below, as disciplined, prefixed, and greppable as PatternFly's own names,
so the custom set stays tiny, self-documenting, collision-proof, and mechanically
maintainable. There are NO bare, ad-hoc, or unprefixed class names. This mirrors PF's
`pf-v6-c-<block>__<element>` + `pf-m-<modifier>` BEM structure.

### The formula

```text
console-<area>-<block>[__<element>][--<modifier>]
```

- `console-`: the app namespace (parallel to `pf-v6-`). EVERY custom class starts with it.
  A bare class like `.badge` or `.qchip` is forbidden; `grep -r "class=" | grep -v "pf-v6-\|console-"`
  must eventually return nothing but real HTML attributes.
- `<area>`: the region/app that OWNS the class (parallel to PF's `c`/`l`/`u` slot).
  The allowed areas are a CLOSED set: pick exactly one:
  - `console-shell-*` the app frame: title bar, tab strip, left navigation rail, status bar,
    floating gear + settings popover, command palette, keybindings overlay, tiling.
  - `console-dashboard-*` the dashboard app (hero, tiles, gantt, pool, stat strips, tables).
  - `console-log-*` the log viewer app (filter chips, toolbar bits, zoom control).
  - `console-graph-*` the graph explorer app (stage, sidebar, node cloud, legend, explain card).
  - `console-activity-*` the activity app (only what is not already shared render).
  - `console-diff-*` the review app (the virtualized hunk stream, its gutters and split
    columns, the file sidebar). Authored rather than PF because PF has no diff component, and
    because the row geometry is load-bearing: the stream is virtualized against a fixed row
    height, so these rules are part of the scroll math rather than decoration.
  - `console-plan-*` the lease-plan app (the lease-tree stage and its edges, the lease
    list that is the stage's accessible twin, the detail sheet). Authored for the same reason as
    the graph stage: PF has no component for a laid-out node/edge drawing, and the node geometry
    is shared with the layout that places it.
  - `console-render-*` the SHARED render model reused by log + activity (foldable sections,
    status badges, ANSI spans); one home so both apps stay in lockstep.
- `<block>`: the component/thing, kebab-case, verbose and explicit. Prefer a full word to an
  abbreviation: `console-log-filter`, `console-shell-statusbar`, `console-dashboard-gantt`,
  `console-graph-nodelist`, `console-render-badge`, `console-render-ansi`.
- `__<element>`: a PART of the block (BEM double-underscore): `console-shell-statusbar__dot`,
  `console-log-filter__chip`, `console-dashboard-gantt__bar`, `console-graph-nodelist__pill`.
  Elements do NOT nest in the name (never `__row__cell`); flatten to `__cell` under the block.
- `--<modifier>`: a fixed structural/categorical VARIANT (BEM double-hyphen), used ONLY for a
  closed enumerated set: `console-render-ansi__fg--red`, `console-render-badge--pass`,
  `console-dashboard-gantt__bar--failed`. Do NOT use `--modifier` for transient STATE.

### State is `data-*`, not a class

This is what keeps the closed convention closed. Transient/boolean state (active, collapsed,
focused, capturing, hidden, selected, a live/health value) is a `data-*` attribute on the
element, styled as an attribute selector, NEVER a `--modifier` class. This matches the existing
app-hook convention (`data-state`, `data-health`, `data-collapsed`, `data-focus`). So:
`console-shell-statusbar__dot[data-state="connected"]`, `console-dashboard-tile[data-collapsed]`.
Reserve `--modifier` for the fixed vocabularies where an enumerated class reads better (the 6
ANSI colors, the badge kinds, the gantt bar kinds).

### IDs, data-* hooks, and PF classes are already fine; do not rename them

`#console-titlebar`, `#console-statusbar`, `#console-tabs`, `#console-outlet`, `data-tab-id`,
`data-pane-id`, `data-open`, `data-card`, every `pf-v6-*`: all stay. The formula governs only
the custom CSS CLASSES we author. A JS "hook" that carries no styling should be a `data-*`
attribute, not a class, wherever practical.

`data-app` is SPOKEN FOR: it marks a mounted app ROOT, and `console.css` styles several by
value (`[data-app="home"]`, `[data-app="shortcuts"]`, ...). Chrome that lives inside
`#console-outlet` but is not an app must pick its own hook: the navigation rail uses
`data-rail-app` for exactly this reason, having first been written with `data-app` and
silently inherited the Shortcuts app's layout. Check a new hook against the existing selectors
before reusing a name that reads as generic.

### Examples (ad-hoc -> the convention)

```text
.a-fg-red        -> .console-render-ansi__fg--red
.a-bold          -> .console-render-ansi--bold
.badge-pass      -> .console-render-badge--pass
.log-section     -> .console-render-section
.status-item     -> .console-shell-statusbar__item
.conn (dot)      -> .console-shell-statusbar__dot   (+ [data-state]/[data-health])
.dash-hero       -> .console-dashboard-hero
.gantt-bar       -> .console-dashboard-gantt__bar   (+ --running/--failed/... variants)
.node-pill       -> .console-graph-nodelist__pill
.k-<kind> dot    -> .console-graph-legend__swatch   (+ data-kind="<kind>")
.qchip           -> .console-log-filter__chip
```
