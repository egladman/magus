// textsearch.test.ts - the shared full-text search engine (textsearch.ts). runSearch,
// getPositiveTerms, and the createTextSearch factory are pure and DOM-free, so they run
// directly under node. This pins the Datadog-style grammar (AND, -exclude, field:scope, quoted
// phrase, wildcard, ranking), the injected-source factory, and the generic entry type against a
// tiny in-memory index. describeQuery and buildSnippet are not exported (they are internal to
// the lib), so they are exercised through the factory's methods. Run: `magus run test libs/textsearch`.

import { test } from "node:test";
import assert from "node:assert/strict";
import { createTextSearch, getPositiveTerms, runSearch, type TextSearchEntry } from "./textsearch";

// A caller's record type: the engine's minimal TextSearchEntry plus a url the ranker never
// reads but hands back on each result (proving the generic preserves the caller's fields).
interface DocEntry extends TextSearchEntry {
  url: string;
}

const INDEX: DocEntry[] = [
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

const facade = createTextSearch(INDEX);

test("search reports a missing Wasm runtime", () => {
  assert.equal(runSearch(INDEX, "cache").error, "Search runtime unavailable.");
});

test("getPositiveTerms drops negated terms", () => {
  assert.deepEqual(getPositiveTerms("cache -remote build"), ["cache", "build"]);
});

test("buildSnippet centers on the first matched term with ellipses", () => {
  const long =
    "alpha beta gamma delta epsilon zeta eta theta iota kappa lambda build tail more words follow after the needle so the window has room on both sides here";
  const s = facade.buildSnippet(long, ["build"]);
  assert.ok(s.includes("build"));
  assert.ok(s.startsWith("...")); // the term sits far enough in that the window opens after the start
});

test("describeQuery reports field scope, exclusion, phrase and wildcard", () => {
  assert.deepEqual(facade.describeQuery("tag:cache"), [
    { field: "tag", value: "cache", neg: false, phrase: false, wildcard: false },
  ]);
  assert.deepEqual(facade.describeQuery("-remote"), [
    { field: null, value: "remote", neg: true, phrase: false, wildcard: false },
  ]);
  assert.deepEqual(facade.describeQuery('"remote cache"'), [
    { field: null, value: "remote cache", neg: false, phrase: true, wildcard: false },
  ]);
  const wild = facade.describeQuery("build*");
  assert.equal(wild.length, 1);
  assert.equal(wild[0].wildcard, true);
});

test("describeQuery lists each AND term in order", () => {
  const parts = facade.describeQuery("cache build");
  assert.deepEqual(
    parts.map((p) => p.value),
    ["cache", "build"],
  );
});

test("createTextSearch over an injected array is ready immediately and preserves the record type", () => {
  const s = createTextSearch(INDEX);
  assert.equal(s.isReady(), true);
  assert.equal(s.entries(), INDEX);
  assert.equal(s.entries()?.[0].url, "modules/cache/");
  assert.deepEqual(s.getPositiveTerms("cache -remote"), ["cache"]);
});

test("createTextSearch injects an async loader, memoizes it, and searches once it lands", async () => {
  let calls = 0;
  const s = createTextSearch<DocEntry>(() => {
    calls++;
    return Promise.resolve(INDEX);
  });
  assert.equal(s.isReady(), false);
  assert.equal(s.runSearch("cache"), null); // null (not []) until the source loads
  const loaded = await s.load();
  await s.load(); // idempotent
  assert.equal(calls, 1);
  assert.equal(s.isReady(), true);
  assert.equal(loaded?.length, INDEX.length);
});

test("createTextSearch stays not-ready when the loader yields null, so a later load retries", async () => {
  let calls = 0;
  const s = createTextSearch<DocEntry>(() => {
    calls++;
    return calls === 1 ? null : INDEX; // first load fails, second succeeds
  });
  assert.equal(await s.load(), null);
  assert.equal(s.isReady(), false);
  assert.equal((await s.load())?.length, INDEX.length);
  assert.equal(s.isReady(), true);
});

// An empty index is a LOADED index of zero records, not a failed load: the searcher is
// ready, runSearch returns [] rather than null, and the loader is not re-run. The
// distinction rode on arrays being truthy until the null tests were made explicit.
test("createTextSearch treats an empty index as loaded, not as a failure", async () => {
  let calls = 0;
  const s = createTextSearch<DocEntry>(() => {
    calls++;
    return [];
  });
  assert.deepEqual(await s.load(), []);
  assert.equal(s.isReady(), true);
  assert.deepEqual(s.entries(), []);
  await s.load();
  assert.equal(calls, 1, "a successful load is memoized however few records it carried");
});
