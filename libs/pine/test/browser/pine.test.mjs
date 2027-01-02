// Drives pine.js through a fake page whose clock only the test moves.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../pine.js", import.meta.url), "utf8");

class Element {
  constructor(tag) {
    this.tag = tag;
    this.style = {};
    this.dataset = {};
    this.children = [];
  }
  appendChild(child) {
    child.parent = this;
    this.children.push(child);
    return child;
  }
  attachShadow() {
    this.shadowRoot = new Element("shadow");
    return this.shadowRoot;
  }
  remove() {
    if (this.parent) this.parent.children = this.parent.children.filter((c) => c !== this);
  }
}

// studio is a page whose scripts use the microphone. said is each thing pine
// was told, and asked what it had been told when the browser asked the person.
const studio = ({ refuses = false } = {}) => {
  const said = [], asked = [];
  class Track {
    readyState = "live";
    constructor(kind = "audio") { this.kind = kind; }
    stop() { this.readyState = "ended"; }
    clone() { return Object.assign(new Track(this.kind), { readyState: this.readyState }); }
  }
  // A browser copies a stream's tracks without calling their clone.
  const copy = Track.prototype.clone;
  class Stream {
    constructor(tracks) { this.tracks = tracks; }
    getTracks() { return this.tracks; }
    getAudioTracks() { return this.tracks.filter((t) => t.kind === "audio"); }
    clone() { return new Stream(this.tracks.map((t) => copy.call(t))); }
  }
  class MediaDevices {
    async getUserMedia(wants) {
      asked.push(said.at(-1));
      if (refuses) return Promise.reject(new Error("refused"));
      return new Stream([...(wants.audio ? [new Track()] : []), ...(wants.video ? [new Track("video")] : [])]);
    }
  }
  const devices = new MediaDevices();
  class Navigator { webkitGetUserMedia() { said.push("went round pine"); } }
  const navigator = Object.assign(new Navigator(), { mediaDevices: devices });
  const page = open({ more: { MediaDevices, MediaStream: Stream, MediaStreamTrack: Track, Navigator, navigator } });
  const turn = async () => { for (let i = 0; i < 5; i++) { await new Promise((done) => setImmediate(done)); page.advance(250); } };
  const shows = () => page.world.pineMicrophone((use) => said.push(use));
  const listen = async (wants = { audio: true }) => {
    const got = devices.getUserMedia(wants);
    got.catch(() => {});
    await turn();
    return got;
  };
  return { said, asked, turn, shows, listen, devices, navigator, page };
};

// open runs pine.js on an empty page. fetch answers with response, or never.
// scheme is what the page's color-scheme says, if it has one.
const open = ({ still = false, response, scheme, more = {} } = {}) => {
  let now = 0;
  const timers = [];
  const guards = [];
  const heard = {};
  const body = new Element("body");
  const setTimer = (fn, ms = 0) => timers.push({ due: now + ms, fn });
  const page = {
    body,
    advance(ms) {
      const end = now + ms;
      for (;;) {
        const next = timers.filter((t) => t.fn && t.due <= end).sort((a, b) => a.due - b.due)[0];
        if (!next) break;
        now = next.due;
        const { fn } = next;
        next.fn = null;
        fn();
      }
      now = end;
    },
    start: () => heard["pine:started"](),
    // send reports whether the app below the game hears the event.
    send(type, more = {}) {
      let reached = true;
      const event = {
        type, timeStamp: now, isPrimary: true, cancelable: true, repeat: false,
        preventDefault() {}, stopImmediatePropagation() { reached = false; }, ...more,
      };
      for (const guard of guards.filter((g) => g.type === type)) guard.fn(event);
      return reached;
    },
    press: (more) => ["pointerdown", "pointerup", "mousedown", "mouseup", "click"].map((type) => page.send(type, more)),
    get room() { return body.children.find((c) => c.tag === "pine-loading").dataset.room; },
    get scheme() { return body.children.find((c) => c.tag === "pine-loading").style.colorScheme; },
    get game() { return body.children.find((c) => c.tag === "pine-loading")?.shadowRoot; },
    get said() { return page.game?.children.find((c) => c.role === "status")?.textContent; },
    get tiers() { return page.game.children.find((c) => c.tag === "div").children.length; },
  };
  page.world = {
    ...more,
    setInterval: (fn, ms) => {
      const timer = { due: now + ms, over: false };
      const tick = () => { timer.due += ms; fn(); timer.fn = timer.over ? null : tick; };
      timer.fn = tick;
      return timers.push(timer);
    },
    clearInterval: (id) => { if (timers[id - 1]) Object.assign(timers[id - 1], { fn: null, over: true }); },
    URL, Promise, Error,
    console: { error() {} },
    document: {
      body, head: { appendChild: (el) => el.onload() }, readyState: "complete", documentElement: {},
      currentScript: { src: "http://page/pine.js" },
      createElement: (tag) => new Element(tag),
      querySelector: () => (scheme ? { content: scheme } : null),
      addEventListener: (type, fn) => { heard[type] = fn; },
    },
    matchMedia: () => ({ matches: still }),
    getComputedStyle: () => ({ colorScheme: "normal", transform: "" }),
    DOMMatrix: class { m41 = 0; },
    addEventListener: (type, fn) => guards.push({ type, fn }),
    setTimeout: setTimer,
    clearTimeout: (id) => { if (timers[id - 1]) timers[id - 1].fn = null; },
    requestAnimationFrame: (fn) => setTimer(fn, 16),
    performance: { now: () => now },
    fetch: () => (response ? Promise.resolve(response) : new Promise(() => {})),
  };
  vm.runInNewContext(source, page.world);
  return page;
};

const none = [false, false, false, false, false];
const all = [true, true, true, true, true];

test("a tap during the game drops a tier and reaches nothing else", () => {
  const page = open();
  page.advance(500);
  const before = page.tiers;
  assert.deepEqual(page.press(), none);
  assert.equal(page.tiers, before + 1);
});

test("a press begun in the game stays the game's after the app appears", () => {
  const page = open();
  page.advance(500);
  page.send("pointerdown");
  page.start();
  page.advance(5000);
  assert.deepEqual(["pointerup", "mousedown", "mouseup", "click"].map((type) => page.send(type)), none.slice(1));
  assert.deepEqual(page.press(), all);
});

test("a tap aimed at the game that lands just after it is ignored", () => {
  const page = open();
  page.advance(500);
  page.start();
  page.advance(400);
  assert.equal(page.game, undefined);
  assert.deepEqual(page.press(), none);
  page.advance(200);
  assert.deepEqual(page.press(), all);
});

test("a tap that waited while the runtime started is ignored", () => {
  const page = open();
  page.advance(5000);
  page.start();
  page.advance(2000);
  assert.deepEqual(page.press({ timeStamp: 4900 }), none);
});

test("a second finger down with the game's finger is the game's too", () => {
  const page = open();
  page.advance(500);
  page.send("pointerdown");
  page.start();
  page.advance(5000);
  assert.equal(page.send("pointerdown", { isPrimary: false }), false);
});

test("a key held across the change presses nothing", () => {
  const page = open();
  page.advance(500);
  assert.equal(page.send("keydown", { key: " " }), false);
  page.start();
  page.advance(5000);
  assert.equal(page.send("keydown", { key: " ", repeat: true }), false);
  assert.equal(page.send("keyup", { key: " " }), false);
  assert.equal(page.send("keydown", { key: " " }), true);
});

test("keys the game does not use pass through it", () => {
  const page = open();
  page.advance(500);
  assert.equal(page.send("keydown", { key: "Tab" }), true);
});

test("a quick load never shows the game or holds a tap", () => {
  const page = open();
  page.advance(300);
  page.start();
  assert.deepEqual(page.press(), all);
  page.advance(1000);
  assert.equal(page.game, undefined);
});

test("reduced motion shows a still tree and no game", () => {
  const page = open({ still: true });
  page.advance(500);
  const before = page.tiers;
  page.press();
  assert.equal(page.tiers, before);
  assert.equal(page.said, "Loading");
});

test("the microphone waits for the sign, which is up before the person is asked", async () => {
  const s = studio();
  const early = s.listen();
  await s.turn();
  assert.deepEqual(s.asked, []);
  s.shows();
  await s.turn();
  await early;
  assert.deepEqual(s.asked, ["asking"]);
  assert.equal(s.said.at(-1), "on");
});

test("the sign stays until the last of two streams stops", async () => {
  const s = studio();
  s.shows();
  const [first, second] = [await s.listen(), await s.listen()];
  first.tracks[0].stop();
  await s.turn();
  assert.equal(s.said.at(-1), "on");
  second.tracks[0].stop();
  await s.turn();
  assert.equal(s.said.at(-1), "");
});

test("a microphone the browser ends takes the sign down", async () => {
  const s = studio();
  s.shows();
  (await s.listen()).tracks[0].readyState = "ended";
  await s.turn();
  assert.equal(s.said.at(-1), "");
});

test("a refused microphone takes the sign down and tells the script", async () => {
  const s = studio({ refuses: true });
  s.shows();
  await assert.rejects(s.listen(), /refused/);
  assert.deepEqual(s.said, ["", "asking", ""]);
});

test("a script that never says it finished keeps the sign up", async () => {
  const s = studio();
  s.shows();
  await s.listen();
  for (let i = 0; i < 20; i++) await s.turn();
  assert.equal(s.said.at(-1), "on");
});

test("a copy of a track or a stream keeps the sign up after the first ends", async () => {
  const s = studio();
  s.shows();
  for (const copied of [(stream) => stream.tracks[0].clone(), (stream) => stream.clone().tracks[0]]) {
    const stream = await s.listen();
    const copy = copied(stream);
    stream.tracks[0].stop();
    await s.turn();
    assert.equal(s.said.at(-1), "on");
    copy.stop();
    await s.turn();
    assert.equal(s.said.at(-1), "");
  }
});

test("a camera alone has no sign, and the old way in has one", async () => {
  const s = studio();
  s.shows();
  await s.listen({ video: true });
  assert.deepEqual(s.said, [""]);
  s.navigator.webkitGetUserMedia({ audio: true }, () => {}, () => {});
  await s.turn();
  assert.equal(s.said.at(-1), "on");
});

test("a script cannot put the browser's own microphone back", () => {
  const { devices } = studio();
  const ours = devices.getUserMedia;
  assert.throws(() => { Object.getPrototypeOf(devices).getUserMedia = () => {}; });
  assert.equal(devices.getUserMedia, ours);
});

test("a page for a dark room is dark while it loads", () => {
  const [usual, dark] = [open(), open({ scheme: "dark" })];
  for (const page of [usual, dark]) page.advance(500);
  assert.equal(usual.scheme, "light dark");
  assert.equal(dark.scheme, "dark");
  assert.deepEqual([usual.room, dark.room], [undefined, "dark"]);
});

test("a slow load says so", () => {
  const page = open();
  page.advance(10001);
  assert.match(page.said, /^Still loading/);
});

test("a failed load says so and guards its button from the game's taps", async () => {
  const page = open({ response: { ok: false, status: 404 } });
  page.advance(500);
  await new Promise((done) => setImmediate(done));
  assert.match(page.said, /did not load/);
  page.advance(20000);
  assert.match(page.said, /did not load/);
  assert.equal(page.game.children.at(-1).textContent, "Try again");
  assert.deepEqual(page.press(), all);
});
