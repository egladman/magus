// Binary-interface twin of opencode-plugin.test.ts.
//
// That file proves the plugin ASKS magus correctly (the argv shape, stdin-not-argv,
// the top-level `hook` subcommand) against a Bun.spawn shim that never runs a real
// process. It cannot catch the other half: a future `magus shell` flag or behavior
// change that the plugin's call no longer matches. That is the OpenCode incident's
// exact class - the plugin invoked a removed subcommand for weeks because nothing
// executed it against a real binary.
//
// This file closes that gap by supplying a Bun.spawn shim that DELEGATES to
// node:child_process.spawn and actually runs the resolved magus binary, then drives
// the plugin's real exported functions (not a hand-rolled `spawnSync` call) through
// three cases that exercise all three verdicts.
//
// Recorded shim (opencode-plugin.test.ts) = invocation shape.
// Live shim (this file) = binary interface.

import assert from "node:assert/strict";
import { spawn as nodeSpawn, spawnSync } from "node:child_process";
import { accessSync, constants, copyFileSync, mkdirSync, mkdtempSync, rmSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import { MagusGuard } from "./opencode-plugin.installed.ts";

const HERE = path.dirname(fileURLToPath(import.meta.url));
// docs/guides/integrations/agents -> repo root.
const WORKSPACE_ROOT = path.resolve(HERE, "../../../..");
const OPENCODE_SPELL = path.join(WORKSPACE_ROOT, "libs/spell/harness/opencode");
// One empty job store and one empty cache for every case in this file; see the env pins in
// the spawn shim.
const stateHome = mkdtempSync(path.join(os.tmpdir(), "magus-guard-live-"));
const cacheHome = mkdtempSync(path.join(os.tmpdir(), "magus-guard-live-cache-"));

function isExecutable(candidate: string): boolean {
  try {
    accessSync(candidate, constants.X_OK);
    return true;
  } catch {
    return false;
  }
}

/** env without BAGGAGE, the W3C channel a lease claim rides in. */
function withoutBaggage(env: NodeJS.ProcessEnv): NodeJS.ProcessEnv {
  const { BAGGAGE: _, ...rest } = env;
  return rest;
}

function resolveOnPath(name: string): string | null {
  for (const dir of (process.env.PATH ?? "").split(path.delimiter)) {
    if (dir === "") continue;
    const candidate = path.join(dir, name);
    if (isExecutable(candidate)) return candidate;
  }
  return null;
}

/**
 * __MAGUS_BIN, else ./magus at the workspace root, else magus on PATH -
 * the same order docs/guides/integrations/agents.md documents for __MAGUS_BIN
 * itself. Returns null when none resolves; every case below skips rather than
 * fails, because a fresh clone has no binary and a gate that needed one would
 * fail on checkout.
 */
function resolveMagusBinary(): string | null {
  const envBin = process.env.__MAGUS_BIN;
  if (envBin && isExecutable(envBin)) return envBin;
  const rootBin = path.join(WORKSPACE_ROOT, "magus");
  if (isExecutable(rootBin)) return rootBin;
  return resolveOnPath("magus");
}

const magusBin = resolveMagusBinary();
const skip =
  magusBin === null
    ? "no magus binary found (set __MAGUS_BIN, build ./magus at the workspace root, or put magus on PATH)"
    : false;
if (magusBin === null) {
  console.warn(`[opencode-plugin.live.test] skipping: ${skip}`);
}

test("installed probe exits after its real Wasm-backed assertions", () => {
  const root = mkdtempSync(path.join(os.tmpdir(), "magus-opencode-probe-"));
  const pluginDir = path.join(root, ".opencode/plugins");
  const runtimeDir = path.join(root, ".opencode/magus");
  try {
    mkdirSync(pluginDir, { recursive: true });
    mkdirSync(runtimeDir, { recursive: true });
    copyFileSync(path.join(OPENCODE_SPELL, "plugins/magus.js"), path.join(pluginDir, "magus.js"));
    copyFileSync(path.join(OPENCODE_SPELL, "probe.ts"), path.join(runtimeDir, "probe.ts"));
    copyFileSync(
      path.join(OPENCODE_SPELL, "gen/wasm_exec.js"),
      path.join(runtimeDir, "wasm_exec.js"),
    );
    copyFileSync(
      path.join(OPENCODE_SPELL, "gen/magus-opencode.wasm"),
      path.join(runtimeDir, "magus-opencode.wasm"),
    );

    const result = spawnSync(process.execPath, [path.join(runtimeDir, "probe.ts")], {
      cwd: root,
      encoding: "utf8",
      timeout: 8_000,
    });
    assert.equal(
      result.error,
      undefined,
      `probe child failed to launch or timed out: ${result.error?.message ?? ""}`,
    );
    assert.equal(result.signal, null, "probe child must exit normally");
    assert.equal(result.status, 0, result.stderr);
    assert.equal(
      result.stdout,
      "opencode-probe: assertions passed\n",
      "all guard assertions must complete before successful exit",
    );
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

/** `bin` is argv[0] as the plugin spreads it; `argv` is everything after it. */
type SpawnCall = { bin: string; argv: string[]; stdin: string };

/**
 * Installs a Bun.spawn shim that runs a REAL child process via
 * node:child_process.spawn, mirroring the shape of the recorded shim in
 * opencode-plugin.test.ts (same argv/stdin capture) but backed by the resolved
 * magus binary instead of a canned reply.
 */
function stubBunWithRealChild(bin: string): SpawnCall[] {
  // The plugin resolves its own binary (__MAGUS_BIN, ./magus from ITS cwd, PATH).
  // Under the test runner the cwd is this directory, so without the env pin it falls
  // through to PATH - a released magus that may predate the subcommands under test.
  process.env.__MAGUS_BIN = bin;
  const calls: SpawnCall[] = [];
  const spawn = (spawned: string[], opts: { stdin?: Uint8Array }) => {
    const stdin = opts.stdin ? new TextDecoder().decode(opts.stdin) : "";
    calls.push({ bin: spawned[0], argv: spawned.slice(1), stdin });

    const child = nodeSpawn(spawned[0], spawned.slice(1), {
      cwd: WORKSPACE_ROOT,
      stdio: ["pipe", "pipe", "ignore"],
      // An EMPTY job store, because the guard reads the real one otherwise. The lease
      // advisory is appended to a PASS, so a developer holding any lease over the paths
      // below turns these cases red on a tree that is fine; the store resolves from
      // <XDG state>/magus/jobs and offers no other seam to redirect it.
      //
      // An EMPTY cache for the same reason: a rule that reads the workspace's run log would
      // otherwise answer from this checkout's own history.
      //
      // No BAGGAGE: a worker running these tests under its own lease would hand the child
      // a lease the empty job store never declared, and every case would be refused for it.
      env: {
        ...withoutBaggage(process.env),
        XDG_STATE_HOME: stateHome,
        MAGUS_CACHE_DIR: cacheHome,
      },
    });
    child.stdin.end(opts.stdin ?? new Uint8Array());

    const stdout = new ReadableStream<Uint8Array>({
      start(controller) {
        child.stdout.on("data", (chunk: Buffer) => controller.enqueue(new Uint8Array(chunk)));
        child.stdout.on("end", () => controller.close());
      },
    });
    const exited = new Promise<number>((resolve) => {
      child.on("close", (code) => resolve(code ?? 0));
    });
    return { stdout, exited };
  };
  (globalThis as unknown as { Bun: unknown }).Bun = { spawn };
  return calls;
}

/** Collects console.warn for the duration of `body`. */
async function withWarnings(body: () => Promise<void>): Promise<string[]> {
  const warnings: string[] = [];
  const original = console.warn;
  console.warn = (...args: unknown[]) => {
    warnings.push(args.join(" "));
  };
  try {
    await body();
  } finally {
    console.warn = original;
  }
  return warnings;
}

/** The slice of PluginInput these cases touch: no session has a parent, every call is a root's. */
const pluginInput = {
  directory: WORKSPACE_ROOT,
  client: { session: { get: async () => ({ data: {} }) } },
};

async function hooks() {
  const plugin = MagusGuard as unknown as (input: unknown) => Promise<{
    "tool.execute.before": (
      input: { tool: string; callID: string; sessionID?: string },
      output: { args: Record<string, unknown> },
    ) => Promise<void>;
    "tool.execute.after": (
      input: { callID: string; sessionID?: string },
      output: { output: string },
    ) => Promise<void>;
  }>;
  return await plugin(pluginInput);
}

test("live: bash arm denies git stash with the whole-tree reason", { skip }, async () => {
  stubBunWithRealChild(magusBin as string);
  const h = await hooks();
  await assert.rejects(
    h["tool.execute.before"]({ tool: "bash", callID: "c1" }, { args: { command: "git stash" } }),
    /whole-tree/,
  );
});

test("live: bash arm advises once on a CI status read and denies a watched one", {
  skip,
}, async () => {
  stubBunWithRealChild(magusBin as string);
  const h = await hooks();
  // once() keys on the session, so a fresh id keeps a rerun from finding the advice spent.
  const sessionID = `live-ci-${process.pid}-${Date.now()}`;
  const warnings = await withWarnings(async () => {
    await h["tool.execute.before"](
      { tool: "bash", callID: "c1", sessionID },
      { args: { command: "gh pr checks 5" } },
    );
  });
  assert.deepEqual(warnings, [], "the advice rides in the call's own result, not a warning");

  const result = { output: "checks listed" };
  await h["tool.execute.after"]({ callID: "c1", sessionID }, result);
  assert.match(result.output, /hack\/ci\/show-failures\.buzz/);

  await assert.rejects(
    h["tool.execute.before"](
      { tool: "bash", callID: "c2", sessionID },
      { args: { command: "gh pr checks 5 --watch" } },
    ),
    /hack\/ci\/show-failures\.buzz/,
  );
});

test("live: edit arm passes on a path that is not a declared output", { skip }, async () => {
  stubBunWithRealChild(magusBin as string);
  const h = await hooks();
  const warnings = await withWarnings(async () => {
    await h["tool.execute.before"](
      { tool: "edit", callID: "c1" },
      { args: { filePath: "cmd/magus/agent.go" } },
    );
  });
  assert.deepEqual(warnings, []);

  const result = { output: "edited" };
  await h["tool.execute.after"]({ callID: "c1" }, result);
  assert.equal(result.output, "edited", "a pass leaves the tool result alone");
});
