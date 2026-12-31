// Opens every screen a program lists in a real browser and measures what was
// drawn. An app lists its own screens and gets the same checks.
//
//   node screens.mjs <built pages> <list of screens>
//
// Set CHROME to a Chrome or Chromium that is not in a usual place.
import { spawn } from "node:child_process";
import { existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { extname, join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { breaks, measure } from "./measure.mjs";

const SIZES = [
  { width: 1200, height: 740, touch: false },
  { width: 900, height: 800, touch: true },
  { width: 390, height: 800, touch: true },
];
const TYPES = { ".html": "text/html", ".js": "text/javascript", ".wasm": "application/wasm", ".css": "text/css" };
const CHROMES = [
  process.env.CHROME,
  "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
  "/Applications/Chromium.app/Contents/MacOS/Chromium",
  "/usr/bin/google-chrome",
  "/usr/bin/chromium",
];

const sleep = (ms) => new Promise((done) => setTimeout(done, ms));

const serve = (root) => new Promise((done) => {
  const server = createServer((req, res) => {
    const file = resolve(root, "." + new URL(req.url, "http://localhost").pathname);
    if (!file.startsWith(root) || !existsSync(file)) return res.writeHead(404).end();
    res.writeHead(200, { "content-type": TYPES[extname(file)] ?? "text/plain" }).end(readFileSync(file));
  });
  server.listen(0, "127.0.0.1", () => done(server));
});

// connect speaks to Chrome directly, so the repository needs no browser driver.
const connect = async (chrome) => {
  const profile = mkdtempSync(join(tmpdir(), "pine-screens-"));
  const browser = spawn(chrome, ["--headless=new", "--disable-gpu", "--no-first-run", "--force-prefers-reduced-motion",
    `--user-data-dir=${profile}`, "--remote-debugging-port=0", "about:blank"], { stdio: "ignore" });
  const gone = new Promise((done) => browser.once("exit", done));
  const close = async () => {
    browser.kill();
    await gone;
    rmSync(profile, { recursive: true, force: true, maxRetries: 5 });
  };
  const portFile = join(profile, "DevToolsActivePort");
  for (let i = 0; i < 150 && !existsSync(portFile); i++) await sleep(100);
  if (!existsSync(portFile)) return { error: `${chrome} never opened its debugging port`, close };
  await sleep(100);
  const port = readFileSync(portFile, "utf8").split("\n")[0];
  const pages = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
  const socket = new WebSocket(pages.find((p) => p.type === "page").webSocketDebuggerUrl);
  await new Promise((done) => { socket.onopen = done; });
  let last = 0;
  const waiting = new Map();
  socket.onmessage = (m) => {
    const reply = JSON.parse(m.data);
    waiting.get(reply.id)?.(reply);
    waiting.delete(reply.id);
  };
  const send = (method, params = {}) => new Promise((done) => {
    waiting.set(++last, (reply) => done(reply.error ? { failed: `${method}: ${reply.error.message}` } : reply.result));
    socket.send(JSON.stringify({ id: last, method, params }));
  });
  return { send, close };
};

const main = async () => {
  const [pages, list] = process.argv.slice(2);
  const chrome = CHROMES.find((path) => path && existsSync(path));
  if (!chrome) return ["No Chrome or Chromium was found, so nothing was measured. Set CHROME to one."];
  const { screens } = await import(pathToFileURL(resolve(list)));
  const server = await serve(resolve(pages));
  const { send, close, error } = await connect(chrome);
  const found = [];
  const run = async (expression) => {
    const got = await send("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true });
    if (got.failed || got.exceptionDetails) return { failed: got.failed ?? got.exceptionDetails.exception?.description };
    return { value: got.result.value };
  };
  const key = async (name, code) => {
    for (const type of ["keyDown", "keyUp"]) await send("Input.dispatchKeyEvent", { type, key: name, code: name, windowsVirtualKeyCode: code });
  };

  const open = async (screen, size, text) => {
    await send("Emulation.setDeviceMetricsOverride", { width: size.width, height: size.height, deviceScaleFactor: 1, mobile: size.touch });
    await send("Emulation.setTouchEmulationEnabled", { enabled: size.touch, maxTouchPoints: size.touch ? 5 : 1 });
    const sized = await send("Page.setFontSizes", { fontSizes: { standard: 16 * text, fixed: 13 * text } });
    if (sized.failed) return sized.failed;
    await send("Page.navigate", { url: "about:blank" });
    await send("Page.navigate", { url: `http://127.0.0.1:${server.address().port}/${screen.path}` });
    const ready = `new Promise((done) => { const from = Date.now(); const look = () => document.querySelector(".app, [role=alert]") ? done(true) : Date.now() - from > 15000 ? done(false) : setTimeout(look, 30); look(); })`;
    for (let i = 0; i < 3; i++) {
      const drawn = await run(ready);
      if (drawn.value) break;
      if (i === 2) return `never drew: ${drawn.failed ?? "no app after 15 seconds"}`;
      await sleep(200);
    }
    for (const step of screen.steps ?? []) {
      const pressed = await run(`(async () => {
        const at = ${JSON.stringify(step.split("|"))}.map((id) => document.getElementById(id)).find((el) => el?.checkVisibility({ visibilityProperty: true }));
        if (!at) return false;
        at.click();
        await new Promise((done) => setTimeout(done, 60));
        return true;
      })()`);
      if (!pressed.value) return `has no ${step} to press${pressed.failed ? `: ${pressed.failed}` : ""}`;
    }
    return "";
  };

  // walk presses Tab until focus comes round. It starts wherever the last
  // click was, so it passes the end of the page once on the way.
  const walk = async () => {
    let ends = 0;
    await run(`document.activeElement?.blur(); window.reached = new Set(); window.ringless = new Set(); 1`);
    for (let i = 0; i < 150; i++) {
      await key("Tab", 9);
      const next = await run(`(() => {
        const at = document.activeElement;
        if (!at || at === document.body) return "out";
        if (window.reached.has(at)) return "round";
        window.reached.add(at);
        const ring = at.matches(".option input") ? at.closest(".option") : at;
        const style = getComputedStyle(ring);
        if (style.outlineStyle === "none" || parseFloat(style.outlineWidth) < 2) window.ringless.add(at);
        return "";
      })()`);
      if (next.value === "round") break;
      if (next.value === "out" && ++ends > 2) break;
    }
  };

  const judge = async (where, touch) => {
    const got = await run(`(${measure})(${JSON.stringify({ touch })})`);
    if (got.failed) found.push(`${where}: could not be measured: ${got.failed}`);
    return (got.value ?? []).map((fault) => ({ ...fault, where }));
  };

  if (error) {
    found.push(error);
  } else {
    await send("Page.enable");
    let looked = 0;
    const seen = new Map();
    const note = ({ where, rule, says }) => {
      const line = `${says} [${rule}]`;
      seen.set(line, [...(seen.get(line) ?? []), where]);
    };
    for (const screen of screens) {
      for (const size of SIZES) {
        if (screen.only && !screen.only.includes(size.width)) continue;
        for (const text of [1, 2]) {
          const where = `${screen.name} at ${size.width}x${size.height}, ${text * 100}% text`;
          const failed = await open(screen, size, text);
          if (failed) { found.push(`${where}: ${failed}`); continue; }
          await walk();
          for (const scheme of ["light", "dark"]) {
            await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }, { name: "prefers-reduced-motion", value: "reduce" }] });
            for (const fault of await judge(`${where}, ${scheme}`, size.touch)) note(fault);
            looked++;
          }
        }
      }
    }
    for (const [line, places] of seen) found.push(`${places[0]}${places.length > 1 ? ` and ${places.length - 1} more` : ""}: ${line}`);

    // A check that cannot fail proves nothing, so each one meets a page broken for it.
    let proved = 0;
    await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] });
    for (const broken of breaks) {
      const screen = screens.find((s) => s.name === broken.on);
      if (!screen) { found.push(`no screen is named ${broken.on}, so ${broken.rule} goes unproved`); continue; }
      const size = SIZES[broken.phone ? 2 : 0];
      const failed = await open(screen, size, 1);
      if (failed) { found.push(`${broken.on}: ${failed}`); continue; }
      await run(`(() => { const s = document.createElement("style"); s.textContent = ${JSON.stringify(broken.css ?? "")}; document.body.append(s); ${broken.js ?? ""}; })()`);
      await walk();
      const faults = await judge(`${broken.on}, broken`, size.touch);
      if (faults.some((f) => f.rule === broken.rule)) proved++;
      else found.push(`the page was broken for ${broken.rule} and nothing noticed: ${broken.css ?? broken.js}`);
      if (process.env.PINE_SHOW) for (const f of faults.filter((f) => f.rule === broken.rule).slice(0, 1)) console.log(`broken for ${f.rule}: ${f.says}`);
    }
    console.log(`measured ${looked} screens; ${proved} of ${breaks.length} deliberate breaks were caught`);
  }
  await close();
  server.close();
  return found;
};

const found = await main();
for (const line of found) console.error(line);
process.exitCode = found.length > 0 ? 1 : 0;