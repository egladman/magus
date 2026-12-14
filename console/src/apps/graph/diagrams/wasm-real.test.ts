import assert from "node:assert/strict";
import { runSearch } from "@magus/textsearch";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { test } from "node:test";
import { runInThisContext } from "node:vm";
import { ok } from "../../../gen/magus/types";
import {
  buildDiagram,
  diagramForLink,
  toRelayout,
  startGo,
  type Diagram,
  type GoConstructor,
  type Legend,
} from "./wasm";

const runtime = resolve(process.cwd(), "../cmd/buzz-wasm/gen");
const WASM = resolve(runtime, "buzz.wasm");
const EXEC = resolve(runtime, "wasm_exec.js");

async function relay(): Promise<void> {
  const g = globalThis as { document?: unknown; Go?: unknown; buzz?: unknown };
  // main() looks for the playground's editor; a document with none leaves it serving
  // globalThis.buzz alone, as on a docs page.
  const stubbed = g.document === undefined;
  if (stubbed) g.document = { getElementById: () => null };
  try {
    runInThisContext(readFileSync(EXEC, "utf8"), { filename: EXEC });
    const started = await startGo(
      g.Go as GoConstructor,
      async () => ok(readFileSync(WASM)),
      60_000,
    );
    assert.ok(!started.error, !started.error ? "" : started.error.message);
    const rt = started.value;
    const entries = [
      {
        url: "modules/cache/",
        title: "Remote cache",
        tags: ["cache", "remote"],
        description: "Share build outputs across machines.",
        text: "The remote cache stores build outputs keyed by input hash.",
      },
      {
        url: "spells/build/",
        title: "build spell",
        tags: ["spell", "build"],
        description: "Compile a project.",
        text: "The build spell runs the compiler and caches the result.",
      },
      {
        url: "guides/graph/",
        title: "Graph explorer",
        tags: ["graph", "ui"],
        description: "Browse the knowledge graph.",
        text: "Explore targets and their dependencies visually.",
      },
      {
        url: "codes/mgs1002/",
        title: "MGS1002 duplicate spell",
        tags: ["diagnostics", "spell"],
        description: "Two spells share a name.",
        text: "A duplicate spell definition was found in the workspace.",
      },
    ];
    const titles = (query: string) => {
      const result = runSearch(entries, query);
      assert.equal(result.error, undefined, query);
      return result.value.map((hit) => hit.entry.title);
    };
    const cache = runSearch(entries, "cache");
    assert.equal(cache.error, undefined);
    assert.equal(cache.value[0]?.entry, entries[0]);
    assert.equal(cache.value[0]?.score, 28);
    assert.deepEqual(titles("cache"), ["Remote cache", "build spell"]);
    assert.deepEqual(titles("build compiler"), ["build spell"]);
    assert.deepEqual(titles("spell -duplicate"), ["build spell"]);
    assert.deepEqual(titles("tag:remote"), ["Remote cache"]);
    assert.deepEqual(titles("tag:rem"), []);
    assert.deepEqual(titles("title:graph"), ["Graph explorer"]);
    assert.deepEqual(titles('"remote cache"'), ["Remote cache"]);
    assert.deepEqual(titles('"outputs remote"'), []);
    assert.deepEqual(titles("dup*"), ["MGS1002 duplicate spell"]);
    assert.deepEqual(titles("tag:diag*"), ["MGS1002 duplicate spell"]);
    assert.deepEqual(titles("-cache"), []);
    assert.deepEqual(titles("grph"), ["Graph explorer"]);
    assert.deepEqual(titles("tag:(ca* OR ui) -title:graph"), ["Remote cache"]);
    assert.deepEqual(titles("graph OR duplicate").sort(), [
      "Graph explorer",
      "MGS1002 duplicate spell",
    ]);
    assert.deepEqual(titles("*a*a*a*a*a*a*a*a*a*a*a*a*z"), []);
    assert.deepEqual(titles("-".repeat(50_000) + "graph"), ["Graph explorer"]);
    assert.deepEqual(titles(")".repeat(50_000) + "graph"), ["Graph explorer"]);
    assert.deepEqual(runSearch([{ title: "à©" }], "é"), { value: [] });
    const accent = { title: "été" };
    assert.deepEqual(runSearch([accent], "éé"), { value: [{ entry: accent, score: 2 }] });
    const projects = Array.from({ length: 67 }, (_, i) => ({ title: "Project " + i }));
    const wildcard = runSearch(projects, "title:1 OR title:2*");
    assert.equal(wildcard.error, undefined);
    assert.deepEqual(
      wildcard.value.map((hit) => hit.entry.title).sort(),
      projects
        .filter((row) => /[12]/.test(row.title))
        .map((row) => row.title)
        .sort(),
    );

    // The runtime resolves magus/diagram as a module, not as source handed to it.
    const evalBuzz = (g.buzz as { evalBuzz: (src: string) => { ok: boolean; result: string } })
      .evalBuzz;
    const imported = evalBuzz('import "magus/diagram";\nreturn diagram\\of("served").id;');
    assert.deepEqual([imported.ok, imported.result], [true, "served"], JSON.stringify(imported));

    const meta = { id: "projects", title: "Projects", claim: "flow", anchorHref: "/code/{path}" };
    const built = buildDiagram(
      {
        nodes: [
          { id: "external:app", anchor: "app", label: "app" },
          { id: "external:lib", anchor: "libs/lib", label: "lib" },
        ],
        edges: [["external:app", "external:lib"]],
      },
      meta,
      "",
    );
    assert.ok(!built.error, !built.error ? "" : built.error.message);
    const actors = built.value;
    const drawn = toRelayout(rt.drawDiagram(actors, meta.anchorHref));
    assert.equal(drawn.kind, "ok", JSON.stringify(drawn));
    const svg = drawn.kind === "ok" ? drawn.svg : "";
    assert.ok(svg.startsWith("<svg"), svg.slice(0, 200));
    assert.match(svg, /data-node="external:app"/);
    assert.match(svg, /data-node="external:lib"/);
    assert.match(svg, /data-edge="external:app->external:lib"/);
    assert.match(svg, /href="\/code\/libs\/lib"/);

    // A shared link's graph: actors only, the edited node accented and tagged, an optional edge
    // dashed and labelled while a plain one stays solid.
    const linkDiagram = diagramForLink({
      title: "How far this change reaches",
      nodes: [
        { id: "libs/lib", label: "lib", seed: true },
        { id: "app", label: "app", seed: false },
        { id: "tool", label: "tool", seed: false },
      ],
      edges: [
        { from: "libs/lib", to: "app", stroke: "plain", label: "" },
        { from: "app", to: "tool", stroke: "optional", label: "after" },
      ],
    });
    assert.ok(!linkDiagram.error, !linkDiagram.error ? "" : linkDiagram.error.message);
    const linkDrawn = toRelayout(rt.drawDiagram(linkDiagram.value, ""));
    assert.equal(linkDrawn.kind, "ok", JSON.stringify(linkDrawn));
    const linkSvg = linkDrawn.kind === "ok" ? linkDrawn.svg : "";
    assert.match(linkSvg, />EDITED</);
    const solid = /<path data-edge="external:lib->external:app"[^>]*>/.exec(linkSvg)?.[0];
    assert.ok(solid, "the plain edge is drawn");
    assert.doesNotMatch(solid, /stroke-dasharray/);
    assert.match(linkSvg, /<path data-edge="external:app->external:tool"[^>]*stroke-dasharray/);
    assert.match(linkSvg, />AFTER</);

    const importsMeta = { id: "imports", title: "Imports", claim: "imports", anchorHref: "" };
    const imports = buildDiagram(
      {
        nodes: [
          { id: "internal/a", anchor: "internal/a", label: "a" },
          { id: "internal/b", anchor: "internal/b", label: "b" },
        ],
        edges: [["internal/a", "internal/b"]],
      },
      importsMeta,
      "",
    );
    assert.ok(!imports.error, !imports.error ? "" : imports.error.message);
    const graphed = toRelayout(rt.drawDiagram(imports.value, ""));
    assert.equal(graphed.kind, "ok", JSON.stringify(graphed));
    assert.match(graphed.kind === "ok" ? graphed.svg : "", /data-edge="internal\/a->internal\/b"/);

    const refused = toRelayout(rt.drawDiagram({ ...actors, unscoped_why: "" }, ""));
    assert.deepEqual(refused, {
      kind: "refused",
      detail:
        'diagram "projects": draws no directory; draw a box() or group(), or say why in unscoped(why:)',
    });

    // Enums cross as case names: a real one is decoded into its case, an unknown one refused.
    const down = toRelayout(rt.drawDiagram({ ...actors, direction: "down" }, ""));
    assert.equal(down.kind, "ok", JSON.stringify(down));
    const legend = { look: "shiny", label: "x" } as unknown as Legend;
    const shiny = toRelayout(rt.drawDiagram({ ...actors, legends: [legend] }, ""));
    assert.deepEqual(shiny, {
      kind: "refused",
      detail: 'diagram "projects": legends[0].look is "shiny", which names no Look case',
    });

    // A member the record does not declare is refused before any Buzz runs.
    const drifted = { ...actors, titleText: "old" } as Diagram;
    const strict = toRelayout(rt.drawDiagram(drifted, ""));
    assert.equal(strict.kind, "failed");
    assert.match(strict.kind === "failed" ? strict.detail : "", /^diagram record: .*titleText/);
  } finally {
    delete g.buzz;
    delete g.Go;
    if (stubbed) delete g.document;
  }
}

test("search and diagrams share the real buzz.wasm", { timeout: 120_000 }, relay);
