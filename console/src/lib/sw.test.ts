import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { parseBuildId, watchServedBuild } from "./sw";

test("parseBuildId reads a stamped worker and ignores an unstamped one", () => {
  assert.equal(parseBuildId('const BUILD_ID = "abc123def456";\n'), "abc123def456");
  assert.equal(parseBuildId('const BUILD_ID = "unstamped";\n'), null);
  assert.equal(parseBuildId("self.addEventListener('fetch', () => {});"), null);
});

// A server restarted onto a rebuilt console serves a new sw.js while this page keeps running the
// build it loaded. The watch reports that once, rather than letting the old bundle render empty.
test("a server that starts serving another build asks for one reload", async () => {
  const realFetch = globalThis.fetch;
  const builds = ["aaaaaaaaaaaa", "aaaaaaaaaaaa", "bbbbbbbbbbbb", "bbbbbbbbbbbb"];
  globalThis.fetch = (async () =>
    new Response('const BUILD_ID = "' + (builds.shift() ?? "bbbbbbbbbbbb") + '";', {
      status: 200,
    })) as typeof fetch;
  const stale: [string, string][] = [];
  const stop = watchServedBuild(
    "http://127.0.0.1:7391/console/sw.js",
    (r, s) => stale.push([r, s]),
    5,
  );
  const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));
  try {
    // A deadline, not a fixed wait: a loaded runner fires fewer 5ms ticks than an idle one.
    const deadline = Date.now() + 5000;
    while (stale.length === 0 && Date.now() < deadline) await sleep(5);
    // Further ticks still see the new build; "once" means none of them report it again.
    await sleep(50);
    assert.deepEqual(stale, [["aaaaaaaaaaaa", "bbbbbbbbbbbb"]]);
  } finally {
    stop();
    globalThis.fetch = realFetch;
  }
});

const CONSOLE = "https://example.test/magus/console/";

type Handler = (event: object) => void;

// loadWorker runs sw.js as it ships, over an origin holding the given caches.
function loadWorker(stores: Map<string, Map<string, Response>>): Map<string, Handler> {
  const handlers = new Map<string, Handler>();
  const self = {
    location: new URL("sw.js", CONSOLE),
    clients: { claim: async () => {} },
    skipWaiting: async () => {},
    addEventListener: (type: string, handler: Handler) => handlers.set(type, handler),
  };
  const caches = {
    keys: async () => [...stores.keys()],
    delete: async (name: string) => stores.delete(name),
    match: async (request: Request, options?: { cacheName?: string }) => {
      for (const [name, entries] of stores) {
        if (options?.cacheName !== undefined && options.cacheName !== name) continue;
        const hit = entries.get(request.url);
        if (hit) return hit;
      }
      return undefined;
    },
  };
  new Function("self", "caches", readFileSync("sw.js", "utf8"))(self, caches);
  return handlers;
}

test("activation deletes only the console worker's old caches", async () => {
  const kept = ["magus-console-unstamped", "magus-docs-0123456789ab", "nightcap-episodes"];
  const stores = new Map(
    [...kept, "magus-console-0123456789ab"].map((name) => [name, new Map<string, Response>()]),
  );

  let done: Promise<unknown> = Promise.resolve();
  loadWorker(stores).get("activate")?.({
    waitUntil: (work: Promise<unknown>) => {
      done = work;
    },
  });
  await done;

  assert.deepEqual([...stores.keys()], kept);
});

test("a lookup skips the docs worker's copy of a console file", async () => {
  const url = `${CONSOLE}console.js`;
  const stores = new Map([
    ["magus-docs-0123456789ab", new Map([[url, new Response("docs'")]])],
    ["magus-console-unstamped", new Map([[url, new Response("console's")]])],
  ]);

  let answer: Promise<Response> | undefined;
  loadWorker(stores).get("fetch")?.({
    request: new Request(url),
    respondWith: (response: Promise<Response>) => {
      answer = response;
    },
  });

  assert.equal(await (await answer)?.text(), "console's");
});
