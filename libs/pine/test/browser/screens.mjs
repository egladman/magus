// Opens every screen a program lists in a real browser and measures what was
// drawn. An app lists its own screens and gets the same checks.
//
//   node screens.mjs <built pages> <list of screens>
//
// Set CHROME to a Chrome or Chromium that is not in a usual place, and
// PINE_ONLY to words from screen names to measure just those. Set PINE_HTML to
// a folder to write each screen's HTML there, to compare with another build's,
// and PINE_PICTURES to one to write a picture of each screen there.
// A screen with says is not measured. It passes once the page shows that text.
// A screen with focus has the keyboard focus on that id once its steps are
// done, or on one of them where "|" parts several. One with holds has that text
// in the field it names.
// A screen with loading is measured before its program starts: waits never
// finishes the download, and fails breaks it.
// An error or warning in the console fails a screen, unless it holds one of the
// texts in logs. Each of those has to come.
import { spawn } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { extname, join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { breaks, measure } from "./measure.mjs";

const SIZES = [
  { width: 1200, height: 740, touch: false },
  { width: 900, height: 800, touch: true },
  { width: 390, height: 800, touch: true },
  { width: 375, height: 667, touch: true },
];
// BROWSERS is how many screens are measured at once. Tabs of one browser
// would wait for each other, because it only paints the one in front.
const BROWSERS = 2;
const TYPES = { ".html": "text/html", ".js": "text/javascript", ".wasm": "application/wasm", ".css": "text/css" };
const CHROMES = [
  process.env.CHROME,
  "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
  "/Applications/Chromium.app/Contents/MacOS/Chromium",
  "/usr/bin/google-chrome",
  "/usr/bin/chromium",
];

// HTML is an expression for the page's HTML, one tag to a line, with what each
// field holds now, which the HTML alone leaves out.
const HTML = `[document.body.outerHTML.replaceAll("><", ">\\n<"),
  ...[...document.querySelectorAll("input, textarea, select")].map((at) => JSON.stringify([at.id, at.type === "file" ? "" : at.value, at.checked ?? null, at.disabled]))].join("\\n")`;

// MICROPHONE stands in for the device before any script of a page runs, so no
// check hears the room. Its tracks are the browser's own, from a call nobody
// joins, and takeBack has the browser end them.
const MICROPHONE = `if (globalThis.MediaDevices) {
  const camera = MediaDevices.prototype.getUserMedia;
  const calls = [];
  MediaDevices.prototype.getUserMedia = async function (wants) {
    if (!wants?.audio) return camera.call(this, wants);
    if (!document.querySelector(".ear") || !document.title.startsWith("Microphone ")) console.error("the microphone was asked for before its sign was up");
    if (wants.audio.deviceId) throw new DOMException("no such microphone", "NotFoundError");
    const call = new RTCPeerConnection();
    calls.push(call);
    return new MediaStream([call.addTransceiver("audio").receiver.track]);
  };
  globalThis.takeBack = () => { for (const call of calls.splice(0)) call.close(); };
}`;

const sleep = (ms) => new Promise((done) => setTimeout(done, ms));

const serve = (root) => new Promise((done) => {
  const server = createServer((req, res) => {
    // A browser asks for this by itself.
    if (req.url === "/favicon.ico") return res.writeHead(204).end();
    const file = resolve(root, "." + new URL(req.url, "http://localhost").pathname.replace(/\/$/, "/index.html"));
    if (!file.startsWith(root) || !existsSync(file)) return res.writeHead(404).end();
    // Cached, the program is compiled once in each browser and not once a screen.
    res.writeHead(200, { "content-type": TYPES[extname(file)] ?? "text/plain", "cache-control": "max-age=3600" }).end(readFileSync(file));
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
  const logged = [];
  const held = { fails: false };
  socket.onmessage = (m) => {
    const reply = JSON.parse(m.data);
    // One left unanswered is a download that never ends.
    if (reply.method === "Fetch.requestPaused") {
      if (held.fails) send("Fetch.failRequest", { requestId: reply.params.requestId, errorReason: "ConnectionFailed" });
      return;
    }
    if (reply.method) {
      const says = complaint(reply);
      if (says) logged.push(says);
      return;
    }
    waiting.get(reply.id)?.(reply);
    waiting.delete(reply.id);
  };
  const send = (method, params = {}) => new Promise((done) => {
    waiting.set(++last, (reply) => done(reply.error ? { failed: `${method}: ${reply.error.message}` } : reply.result));
    socket.send(JSON.stringify({ id: last, method, params }));
  });
  for (const domain of ["Page", "Runtime", "Log"]) await send(`${domain}.enable`);
  await send("Page.addScriptToEvaluateOnNewDocument", { source: MICROPHONE });
  return { send, close, logged, held };
};

// complaint is what an event from Chrome puts in the console as an error or a
// warning, or "".
const complaint = ({ method, params }) => {
  if (method === "Runtime.exceptionThrown") {
    const { text, exception } = params.exceptionDetails;
    return `${text} ${exception?.description ?? exception?.value ?? ""}`;
  }
  if (method === "Runtime.consoleAPICalled" && ["error", "warning", "assert"].includes(params.type)) {
    return params.args.map((arg) => arg.value ?? arg.description ?? arg.type).join(" ");
  }
  const entry = params.entry;
  if (method === "Log.entryAdded" && ["error", "warning"].includes(entry.level)) return `${entry.text} ${entry.url ?? ""}`;
  return "";
};

// hand opens and measures screens in one browser.
const hand = ({ send, logged, held }, address, found) => {
  const run = async (expression) => {
    const got = await send("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true });
    if (got.failed || got.exceptionDetails) return { failed: got.failed ?? got.exceptionDetails.exception?.description };
    return { value: got.result.value };
  };
  const key = async (name, code) => {
    // Chrome presses a button on Enter only when the key brings its text.
    const text = name === "Enter" ? { text: "\r" } : {};
    await send("Input.dispatchKeyEvent", { type: "keyDown", key: name, code: name, windowsVirtualKeyCode: code, ...text });
    await send("Input.dispatchKeyEvent", { type: "keyUp", key: name, code: name, windowsVirtualKeyCode: code });
  };

  const open = async (screen, size, text) => {
    await send("Emulation.setDeviceMetricsOverride", { width: size.width, height: size.height, deviceScaleFactor: 1, mobile: size.touch });
    await send("Emulation.setTouchEmulationEnabled", { enabled: size.touch, maxTouchPoints: size.touch ? 5 : 1 });
    // Several tabs are open at once, and only one of them has the real focus.
    await send("Emulation.setFocusEmulationEnabled", { enabled: true });
    const sized = await send("Page.setFontSizes", { fontSizes: { standard: 16 * text, fixed: 13 * text } });
    if (sized.failed) return sized.failed;
    await send("Emulation.setTimezoneOverride", { timezoneId: screen.zone ? "UTC" : "" });
    await send("Page.navigate", { url: "about:blank" });
    // What one screen keeps on the device is not there for the next.
    const cleared = await send("Storage.clearDataForOrigin", { origin: address, storageTypes: "indexeddb" });
    if (cleared.failed) return cleared.failed;
    logged.length = 0;
    held.fails = screen.loading === "fails";
    await send(screen.loading ? "Fetch.enable" : "Fetch.disable", screen.loading ? { patterns: [{ urlPattern: "*/pine.wasm" }] } : {});
    // Its tree grows and its next piece swings only for a person who allows motion.
    if (screen.loading) await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }, { name: "prefers-reduced-motion", value: "no-preference" }] });
    const first = await visit(screen.path, { waits: "pine-loading", fails: "pine-loading[data-failed]" }[screen.loading]);
    if (first) return first;
    if (screen.zone) {
      const arrived = await send("Emulation.setTimezoneOverride", { timezoneId: screen.zone });
      if (arrived.failed) return arrived.failed;
    }
    for (const step of screen.steps ?? []) {
      const [ids, typed] = step.split("=");
      // return is a person who leaves the page for another and comes back.
      if (ids === "return") {
        await run(`document.dispatchEvent(new Event("visibilitychange")); new Promise((done) => setTimeout(done, 60))`);
        continue;
      }
      // reload closes the page and opens it again, for who when it names one.
      if (ids === "reload") {
        const again = await visit(typed ? `${screen.path}&who=${typed}` : screen.path);
        if (again) return again;
        continue;
      }
      if (ids === "wait") {
        await sleep(Number(typed));
        continue;
      }
      // keys are typed one by one at a person's pace, wherever the focus is.
      if (ids === "keys") {
        for (const text of typed) {
          await send("Input.dispatchKeyEvent", { type: "keyDown", key: text, text });
          await send("Input.dispatchKeyEvent", { type: "keyUp", key: text });
          await sleep(90);
        }
        continue;
      }
      if (ids.startsWith("Enter ")) {
        const to = ids.slice("Enter ".length);
        const there = async () => (await run(`${JSON.stringify(to.split("|"))}.includes(document.activeElement?.id)`)).value;
        for (let i = 0; i < 150 && !(await there()); i++) await key("Tab", 9);
        if (!(await there())) return `has no ${to} that Tab reaches`;
        await key("Enter", 13);
        await run(`window.pressed = true; new Promise((done) => setTimeout(done, 60))`);
        continue;
      }
      const pressed = await run(`(async () => {
        const find = () => ${JSON.stringify(ids.split("|"))}.map((id) => document.getElementById(id)).find((el) => el?.checkVisibility({ visibilityProperty: true }));
        let at = find();
        for (let i = 0; i < 60 && !at; i++) { await new Promise((done) => setTimeout(done, 30)); at = find(); }
        if (!at) return document.querySelector("[role=alert]")?.textContent ?? "";
        const typed = ${JSON.stringify(typed ?? null)};
        // A person presses what has the focus.
        if (typed === null) { at.focus(); at.click(); window.pressed = true; }
        else { at.focus(); at.value = typed; for (const type of ["input", "change"]) at.dispatchEvent(new Event(type, { bubbles: true })); }
        await new Promise((done) => setTimeout(done, 60));
        return true;
      })()`);
      if (pressed.value !== true) return `has no ${step} to press: ${pressed.failed ?? pressed.value}`;
    }
    return "";
  };

  // visit opens a page and answers why it drew nothing, or "".
  const visit = async (path, drawn = ".app, [role=alert]") => {
    await send("Page.navigate", { url: "about:blank" });
    await send("Page.navigate", { url: `${address}/${path}` });
    const ready = `new Promise((done) => { const from = Date.now(); const look = () => document.querySelector(${JSON.stringify(drawn)}) ? done(true) : Date.now() - from > 15000 ? done(false) : setTimeout(look, 30); look(); })`;
    for (let i = 0; i < 3; i++) {
      const up = await run(ready);
      if (up.value) break;
      if (i === 2) return `never drew: ${up.failed ?? "no app after 15 seconds"}`;
      await sleep(200);
    }
    return "";
  };

  // walk presses Tab until focus comes round. It starts wherever the last
  // click was, so it passes the end of the page once on the way. Leaving a
  // field may open another card, which has to be there before the first press.
  const walk = async () => {
    let ends = 0;
    await run(`window.openedAt = document.querySelector(".lines")?.scrollTop; window.openedOn = document.activeElement; document.activeElement?.blur(); window.reached = new Set(); window.ringless = new Set(); new Promise((done) => setTimeout(done, 60))`);
    for (let i = 0; i < 150; i++) {
      await key("Tab", 9);
      const next = await run(`(() => {
        const at = document.activeElement;
        if (!at || at === document.body) return "out";
        if (window.reached.has(at)) return "round";
        window.reached.add(at);
        const ring = at.matches(".option input, .b input") ? at.closest(".option, .b") : at;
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

  const light = (scheme) => send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }, { name: "prefers-reduced-motion", value: "reduce" }] });
  const picture = () => send("Page.captureScreenshot", { format: "png" });
  // heard is each text the console has and should not, or lacks and should have.
  const heard = async (screen) => {
    // What the page logs on its way out of a task has to arrive first.
    await run("new Promise((done) => setTimeout(done, 60))");
    const logs = screen.logs ?? [];
    return [
      ...new Set(logged.filter((says) => !logs.some((text) => says.includes(text))).map((says) => `the console says: ${says}`)),
      ...logs.filter((text) => !logged.some((says) => says.includes(text))).map((text) => `the console never says: ${text}`),
    ];
  };
  return { run, open, walk, judge, light, picture, heard };
};

const main = async () => {
  const [pages, list] = process.argv.slice(2);
  const chrome = CHROMES.find((path) => path && existsSync(path));
  if (!chrome) return ["No Chrome or Chromium was found, so nothing was measured. Set CHROME to one."];
  const only = process.env.PINE_ONLY?.split(",");
  const wanted = (name) => !only || only.some((part) => name.includes(part));
  const keep = process.env.PINE_HTML;
  if (keep) mkdirSync(keep, { recursive: true });
  const pictures = process.env.PINE_PICTURES;
  if (pictures) mkdirSync(pictures, { recursive: true });
  const { screens } = await import(pathToFileURL(resolve(list)));
  const server = await serve(resolve(pages));
  const browsers = await Promise.all(Array.from({ length: BROWSERS }, () => connect(chrome)));
  const found = browsers.flatMap(({ error }) => error ?? []);
  if (found.length === 0) {
    const address = `http://127.0.0.1:${server.address().port}`;
    let looked = 0;
    let proved = 0;
    const seen = new Map();
    const note = ({ where, rule, says }) => {
      const line = `${says} [${rule}]`;
      seen.set(line, [...(seen.get(line) ?? []), where]);
    };
    const look = (screen, size, text) => async (mine) => {
      await measured(screen, size, text)(mine);
      for (const says of await mine.heard(screen)) note({ where: `${screen.name} at ${size.width}x${size.height}, ${text * 100}% text`, rule: "console", says });
    };
    const measured = (screen, size, text) => async ({ run, open, walk, judge, light, picture }) => {
      const where = `${screen.name} at ${size.width}x${size.height}, ${text * 100}% text`;
      const failed = await open(screen, size, text);
      if (failed) return found.push(`${where}: ${failed}`);
      if (screen.says) {
        const shown = await run(`new Promise((done) => { const from = Date.now(); const look = () => { const now = document.body.innerText; now.includes(${JSON.stringify(screen.says)}) || Date.now() - from > 10000 ? done(now) : setTimeout(look, 30); }; look(); })`);
        if (!shown.value?.includes(screen.says)) found.push(`${where}: does not say "${screen.says}": ${shown.failed ?? shown.value}`);
        else if (screen.lacks && shown.value.includes(screen.lacks)) found.push(`${where}: says "${screen.lacks}", which it must not`);
        return;
      }
      if (keep && text === 1) {
        const html = await run(HTML);
        if (html.failed) return found.push(`${where}: its HTML could not be read: ${html.failed}`);
        writeFileSync(join(keep, `${screen.name} at ${size.width}.html`), html.value);
      }
      for (const scheme of pictures ? ["light", "dark"] : []) {
        await light(scheme);
        const taken = await picture();
        if (taken.failed) return found.push(`${where}: no picture could be taken: ${taken.failed}`);
        writeFileSync(join(pictures, `${screen.name} at ${size.width}${text === 1 ? "" : " large"} ${scheme}.png`), Buffer.from(taken.data, "base64"));
      }
      for (const [id, text] of Object.entries(screen.holds ?? {})) {
        const now = await run(`document.getElementById(${JSON.stringify(id)})?.value`);
        if (now.value !== text) note({ where, rule: "holds", says: `${id} holds "${now.value ?? now.failed}", not "${text}"` });
      }
      await walk();
      if (screen.focus) {
        const on = await run("window.openedOn?.id || window.openedOn?.localName");
        if (!screen.focus.split("|").includes(on.value)) note({ where, rule: "focus", says: `the keyboard focus is on ${on.value ?? on.failed}, not ${screen.focus}` });
      }
      for (const scheme of ["light", "dark"]) {
        await light(scheme);
        for (const fault of await judge(`${where}, ${scheme}`, size.touch)) note(fault);
        looked++;
      }
    };
    // A check that cannot fail proves nothing, so each one meets a page broken for it.
    const prove = (broken) => async ({ run, open, walk, judge, light }) => {
      const screen = screens.find((s) => s.name === broken.on);
      if (!screen) return found.push(`no screen is named ${broken.on}, so ${broken.rule} goes unproved`);
      const size = SIZES[broken.phone ? 2 : 0];
      await light("light");
      const failed = await open(screen, size, 1);
      if (failed) return found.push(`${broken.on}: ${failed}`);
      await run(`(() => { const s = document.createElement("style"); s.textContent = ${JSON.stringify(broken.css ?? "")}; document.body.append(s); ${broken.js ?? ""}; })()`);
      await walk();
      const faults = await judge(`${broken.on}, broken`, size.touch);
      if (faults.some((f) => f.rule === broken.rule)) proved++;
      else found.push(`the page was broken for ${broken.rule} and nothing noticed: ${broken.css ?? broken.js}`);
      if (process.env.PINE_SHOW) for (const f of faults.filter((f) => f.rule === broken.rule).slice(0, 1)) console.log(`broken for ${f.rule}: ${f.says}`);
    };
    const jobs = [
      ...screens.filter(({ name }) => wanted(name)).flatMap((screen) => SIZES.filter((size) => !screen.only || screen.only.includes(size.width)).flatMap((size) => [1, 2].map((text) => look(screen, size, text)))),
      ...breaks.filter(({ on }) => wanted(on)).map(prove),
    ];
    await Promise.all(browsers.map(async (browser) => {
      const mine = hand(browser, address, found);
      while (jobs.length > 0) await jobs.shift()(mine);
    }));
    for (const [line, places] of seen) found.push(`${places[0]}${places.length > 1 ? ` and ${places.length - 1} more` : ""}: ${line}`);
    console.log(`measured ${looked} screens; ${proved} of ${breaks.length} deliberate breaks were caught${only ? `; only screens named ${only.join(" or ")}` : ""}`);
  }
  await Promise.all(browsers.map(({ close }) => close()));
  server.close();
  return found;
};

const found = await main();
for (const line of found) console.error(line);
process.exitCode = found.length > 0 ? 1 : 0;