// pineBuild makes a new part of the page from the steps Go wrote.
globalThis.pineBuild = (json) => {
  const steps = JSON.parse(json);
  let at = 0;
  const build = () => {
    const tag = steps[at++];
    if (tag === "") return document.createTextNode(steps[at++]);
    const el = document.createElement(tag);
    for (let n = steps[at++]; n > 0; n--) el.setAttribute(steps[at++], steps[at++]);
    for (let n = steps[at++]; n > 0; n--) el.append(build());
    return el;
  };
  return build();
};

// Stands in front of every way a script has to the microphone, so pine can show
// that it is on. It goes by which sound tracks are live, never by what a script
// says, and the microphone waits for the sign.
(() => {
  const live = new Set();
  const tells = [];
  let asking = 0, said = "", watch, ready;
  const shows = new Promise((done) => { ready = done; });
  const say = () => {
    const now = live.size ? "on" : asking ? "asking" : "";
    if (now === said) return;
    said = now;
    for (const tell of tells) tell(said);
  };
  // No event tells of a track that its own script stopped.
  const look = () => {
    for (const track of live) if (track.readyState === "ended") live.delete(track);
    if (!live.size) watch = clearInterval(watch);
    say();
  };
  const keep = (tracks) => {
    for (const track of tracks) live.add(track);
    watch ??= setInterval(look, 200);
    look();
  };
  const wrap = (on, name, make) => {
    const was = on?.[name];
    if (was) Object.defineProperty(on, name, { value: make(was), writable: false, configurable: false });
  };
  wrap(globalThis.MediaDevices?.prototype, "getUserMedia", (was) => async function (wants) {
    if (!wants?.audio) return was.call(this, wants);
    await shows;
    asking++;
    say();
    try {
      await new Promise((drawn) => setTimeout(drawn));
      const stream = await was.call(this, wants);
      keep(stream.getAudioTracks());
      return stream;
    } finally {
      asking--;
      say();
    }
  });
  for (const name of ["getUserMedia", "webkitGetUserMedia", "mozGetUserMedia"]) {
    wrap(globalThis.Navigator?.prototype, name, () => (wants, got, failed) => { navigator.mediaDevices.getUserMedia(wants).then(got, failed); });
  }
  wrap(globalThis.MediaStreamTrack?.prototype, "clone", (was) => function () {
    const copy = was.call(this);
    if (live.has(this)) keep([copy]);
    return copy;
  });
  wrap(globalThis.MediaStream?.prototype, "clone", (was) => function () {
    const copy = was.call(this);
    if (this.getAudioTracks().some((track) => live.has(track))) keep(copy.getAudioTracks());
    return copy;
  });
  Object.defineProperty(globalThis, "pineMicrophone", { value: (tell) => {
    tells.push(tell);
    ready();
    shows.then(() => tell(said));
  } });
  const first = document.querySelector("script");
  if (first && first !== document.currentScript) console.error("pine: a script comes before pine.js, and could turn on the microphone with no sign: put pine.js first");
})();

// Loads a pine page's runtime. While that takes, a tree gains a tier for each
// fifth downloaded, and a tap drops one more on it. A page cannot change this.
(() => {
  const here = document.currentScript.src;
  const still = matchMedia("(prefers-reduced-motion: reduce)").matches;
  // The dark room's colors are those of views.css, which arrives with the runtime.
  const STYLE = `
:host{all:initial;position:fixed;inset:0;z-index:2147483647;display:grid;place-content:center;justify-items:center;overflow:hidden;background:Canvas;color:CanvasText;font:1rem/1.5 system-ui,sans-serif;text-align:center;touch-action:none;user-select:none;-webkit-user-select:none}
div{position:relative;width:0;height:430px;transform-origin:50% 0}
@media(max-height:540px){div{transform:scale(.55);margin-bottom:-193px}}
i{position:absolute;left:-40px;width:80px;height:48px;transform-origin:50% 0;clip-path:polygon(50% 0,100% 100%,0 100%);background:linear-gradient(90deg,#2f9e6e 50%,#1b6b4a 0)}
.live i{transition:transform .35s cubic-bezier(.3,1.3,.6,1),opacity .35s}
.mine{background:linear-gradient(90deg,#9bd770 50%,#5fa83f 0)}
.trunk{left:-6px;width:12px;height:16px;clip-path:none;background:#8a5a3c}
.next{animation:a 1.3s ease-in-out infinite alternate}
@keyframes a{0%{transform:translateX(-120px)}to{transform:translateX(120px)}}
p{margin:0;max-width:18rem}
button{font:inherit;padding:.5rem 1.25rem;margin-top:1rem}
:host([data-failed]){overflow:auto;place-content:safe center;touch-action:auto}
:host([data-room=dark]){background:#12100e;color:#cdbfac}
:host([data-room=dark]) i{background:linear-gradient(90deg,#35432a 50%,#232c1c 0)}
:host([data-room=dark]) .mine{background:linear-gradient(90deg,#4d3a22 50%,#352817 0)}
:host([data-room=dark]) .trunk{background:#30281f}
:host([data-room=dark]) button{background:#231e19;color:inherit;border:1px solid #4a4036;border-radius:5px}`;
  const tiers = []; // newest first, each {el, x}
  let host, stage, trunk, next, status, hint, top;
  let loaded = 0, grown = 0, started = false;

  const make = (parent, tag, props) => parent.appendChild(Object.assign(document.createElement(tag), props));
  const move = (el, x, y, rest) => { el.style.transform = `translate(${x}px,${y}px)${rest}`; };
  const piece = (className, x, y, rest = "") => {
    const el = make(stage, "i", { className });
    move(el, x, y, rest);
    el.offsetWidth; // makes the browser animate from here
    return el;
  };
  const leave = (el, x, rest) => {
    move(el, x, 380, rest);
    el.style.opacity = 0;
    setTimeout(() => el.remove(), 400);
  };
  // Each tier is a fifth wider than the one above it, down to the trunk.
  const add = (el, x) => {
    tiers.unshift({ el, x });
    if (tiers.length > 6) leave(tiers.pop().el, x, "");
    const n = tiers.length, base = 1.2 ** n;
    top = 410 - 30 * base;
    move(trunk, tiers[n - 1].x, top + 14 * base, `scale(${base})`);
    for (let i = n; i--;) {
      const size = 1.2 ** i;
      top -= 26 * size;
      move(tiers[i].el, tiers[i].x, top, `scale(${size})`);
    }
  };
  const grow = () => {
    while (host && grown < Math.floor(loaded * 5)) {
      const { x } = tiers[0];
      grown++;
      if (still) tiers[5 - grown].el.style.opacity = 1;
      else add(piece("", x, top, "scale(0)"), x);
    }
  };
  const drop = () => {
    if (!next) return;
    const x = new DOMMatrix(getComputedStyle(next).transform).m41;
    const off = x - tiers[0].x;
    const el = piece("mine", x, 0);
    if (Math.abs(off) > 40) leave(el, x, `rotate(${Math.sign(off) * 120}deg)`);
    else add(el, Math.abs(off) < 6 ? tiers[0].x : x);
  };

  // A press belongs to the game until what replaced it has been on screen for
  // half a second, and so does everything that follows from that press.
  let ends = Infinity;
  const owned = {};
  const guard = (e) => {
    const key = e.type.startsWith("key") ? e.key : "tap";
    if (!["tap", " ", "Enter"].includes(key)) return;
    const begins = e.type === "pointerdown" || (e.type === "keydown" && !e.repeat);
    if (begins) owned[key] = e.timeStamp < ends || (e.isPrimary === false && owned[key]);
    if (!owned[key]) return;
    if (e.cancelable) e.preventDefault();
    e.stopImmediatePropagation();
    if (begins) drop();
    if (e.type === "keyup" || e.type === "click") owned[key] = false;
  };
  const settle = () => {
    clearTimeout(early);
    clearTimeout(slow);
    next = null;
    requestAnimationFrame(() => setTimeout(() => { ends = performance.now() + 500; }));
  };

  const show = () => {
    if (host) return;
    host = make(document.body ?? document.documentElement, "pine-loading");
    const scheme = getComputedStyle(document.documentElement).colorScheme;
    const said = document.querySelector("meta[name=color-scheme]")?.content ?? "light dark";
    host.style.colorScheme = scheme === "normal" ? said : scheme;
    if (said === "dark") host.dataset.room = "dark";
    const root = host.attachShadow({ mode: "open" });
    make(root, "style", { textContent: STYLE });
    stage = make(root, "div", { ariaHidden: "true" });
    status = make(root, "p", { role: "status" });
    hint = make(root, "small", { ariaHidden: "true" });
    trunk = piece("trunk", 0, 0);
    if (still) {
      for (let i = 5; i--;) add(piece("", 0, 0), 0);
      for (const { el } of tiers) el.style.opacity = 0.25;
    } else {
      add(piece("", 0, 0), 0);
      next = piece("mine next", 0, 0);
      hint.textContent = "tap to stack";
      for (const type of ["pointerdown", "pointerup", "touchstart", "touchend", "mousedown", "mouseup", "click", "keydown", "keyup"]) {
        addEventListener(type, guard, { capture: true, passive: false });
      }
    }
    stage.offsetWidth; // the first tree stands still, and later moves animate
    stage.className = still ? "" : "live";
    grow();
    status.textContent = "Loading";
  };
  const fail = (err) => {
    console.error(err);
    if (started) return;
    show();
    next?.remove();
    settle();
    status.textContent = "This page did not load. Check your connection and try again.";
    hint.remove();
    host.dataset.failed = "";
    make(host.shadowRoot, "button", { textContent: "Try again", onclick: () => location.reload() });
  };
  const early = setTimeout(show, 400);
  const slow = setTimeout(() => { status.textContent = "Still loading. This is taking longer than usual."; }, 10000);
  document.addEventListener("pine:started", () => {
    started = true;
    host?.remove();
    settle();
  }, { once: true });

  // A compressed response gives its length before unpacking and its bytes
  // after, so it has no true progress to show.
  const counted = (res) => {
    const total = res.headers.get("content-encoding") ? 0 : Number(res.headers.get("content-length"));
    if (!total) return res;
    let got = 0;
    const transform = (chunk, out) => {
      got += chunk.length;
      loaded = got / total;
      grow();
      out.enqueue(chunk);
    };
    return new Response(res.body.pipeThrough(new TransformStream({ transform })), { headers: res.headers });
  };
  const load = async () => {
    const parsed = document.readyState !== "loading" || new Promise((ok) => document.addEventListener("DOMContentLoaded", ok));
    const support = new Promise((onload, onerror) => {
      make(document.head, "script", { src: new URL("wasm_exec.js", here), onload, onerror });
    });
    const [res] = await Promise.all([fetch(new URL("pine.wasm", here)), support]);
    if (!res.ok) return `pine.wasm: HTTP ${res.status}`;
    const go = new Go();
    const { instance } = await WebAssembly.instantiateStreaming(counted(res), go.importObject);
    await parsed;
    await go.run(instance);
    return "the runtime stopped";
  };
  load().then(fail, fail);
})();
