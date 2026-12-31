import assert from "node:assert/strict";
import test from "node:test";

const VERSION = "0123456789ab";
const CURRENT = `magus-docs-${VERSION}`;
const SCOPE = "https://example.test/magus/";

type Handler = (event: object) => void;
const handlers = new Map<string, Handler>();
const stores = new Map<string, Map<string, Response>>();

// The worker reads these names as globals; the build injects the two constants.
Object.assign(globalThis, {
  SERVICE_WORKER_VERSION: VERSION,
  SERVICE_WORKER_PRECACHE: [],
  self: {
    registration: { scope: SCOPE },
    location: new URL(`${SCOPE}service-worker.js`),
    clients: { claim: async () => {} },
    skipWaiting: async () => {},
    addEventListener: (type: string, handler: Handler) => handlers.set(type, handler),
  },
  caches: {
    keys: async () => [...stores.keys()],
    delete: async (name: string) => stores.delete(name),
    match: async (request: Request | string, options?: { cacheName?: string }) => {
      const url = typeof request === "string" ? new URL(request, SCOPE).href : request.url;
      for (const [name, entries] of stores) {
        if (options?.cacheName !== undefined && options.cacheName !== name) continue;
        const hit = entries.get(url);
        if (hit) return hit;
      }
      return undefined;
    },
  },
});
await import("./service-worker");

test("activation deletes only the docs worker's old caches", async () => {
  stores.clear();
  const kept = [
    CURRENT,
    "magus-console-0123456789ab",
    "nightcap-episodes",
    "magus-0123456789abc",
    "other-0123456789ab",
  ];
  for (const name of [...kept, "magus-docs-ba9876543210", "magus-ba9876543210"]) {
    stores.set(name, new Map());
  }

  let done: Promise<unknown> = Promise.resolve();
  handlers.get("activate")?.({
    waitUntil: (work: Promise<unknown>) => {
      done = work;
    },
  });
  await done;

  assert.deepEqual([...stores.keys()], kept);
});

test("a lookup skips another worker's copy of the same URL", async () => {
  stores.clear();
  const url = `${SCOPE}console/console.js`;
  stores.set("magus-console-0123456789ab", new Map([[url, new Response("console's")]]));
  stores.set(CURRENT, new Map([[url, new Response("docs'")]]));

  let answer: Promise<Response> | undefined;
  handlers.get("fetch")?.({
    request: new Request(url),
    respondWith: (response: Promise<Response>) => {
      answer = response;
    },
  });

  assert.equal(await (await answer)?.text(), "docs'");
});
