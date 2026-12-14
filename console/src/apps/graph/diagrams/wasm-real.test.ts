// wasm-real.test.ts - a diagram relaid out through the real buzz.wasm, loaded with Go's
// wasm_exec.js in node: the path the Diagrams runtime control takes, with no fake runtime. It
// SKIPS when the playground wasm is not built; build it with `magus run build_playground docs`.

import assert from "node:assert/strict";
import { runSearch } from "@magus/textsearch";
import { existsSync, readFileSync } from "node:fs";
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

// The test script runs from console/, so this is docs' build_playground output.
const PLAYGROUND = resolve(process.cwd(), "../docs/gen/playground");
const WASM = resolve(PLAYGROUND, "buzz.wasm");
const EXEC = resolve(PLAYGROUND, "wasm_exec.js");
const SKIP =
  existsSync(WASM) && existsSync(EXEC)
    ? false
    : WASM +
      " is not built, so the real runtime is untested here; build it with" +
      " `magus run build_playground docs`";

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
    const packed = (g.buzz as {
      search: (rows: { title: string }[], query: string) => { value: Uint8Array; error?: string };
    }).search;
    const search = (rows: { title: string }[], query: string) => {
      const result = packed(rows, query);
      assert.equal(result.error, undefined);
      const bytes = result.value;
      const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
      const value = [];
      for (let i = 0; i < bytes.byteLength; i += 8) {
        value.push({ index: view.getUint32(i, true), score: view.getUint32(i + 4, true) });
      }
      return { value };
    };
    const rows = [{ title: "Remote cache" }, { title: "Graph" }];
    assert.deepEqual(search(rows, "cache"), { value: [{ index: 0, score: 14 }] });
    assert.deepEqual(search(rows, "graph"), { value: [{ index: 1, score: 18 }] });
    assert.deepEqual(search([{ title: "à©" }], "é"), { value: [] });
    assert.deepEqual(search([{ title: "été" }], "éé"), { value: [{ index: 0, score: 2 }] });
    const corpus = Array.from({ length: 67 }, (_, i) => ({
      title: "Project " + (66 - i),
      tags: ["magus", i % 2 ? "cache" : "graph"],
      text: "Workspace documentation and package search",
    }));
    for (const query of [
      "project 33",
      "title:0",
      "tag:cache title:65",
      "project",
      "tag:cache OR tag:graph",
      "prjct",
      "tag:missing",
      "tag:(ca* OR graph) -title:3",
      "(tag:cache OR tag:graph) AND (title:1 OR title:2)",
      "title:1 OR title:2 OR title:3",
      "tag:cache OR title:1",
      "title:1 OR title:2*",
      "title:missing OR text:workspace",
      "NOT (tag:graph OR title:1) AND tag:cache",
      "title:65 OR title:2 AND tag:graph",
      '"prjct"',
      "prjct AND prjct",
      "-project",
      "",
    ]) {
      const value = runSearch(corpus, query).map((hit) => ({
        index: corpus.indexOf(hit.entry),
        score: hit.score,
      }));
      assert.deepEqual(search(corpus, query), { value }, query);
    }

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

test("a diagram relays out through the real buzz.wasm", { skip: SKIP, timeout: 120_000 }, relay);
