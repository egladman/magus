// measure runs inside the page, so it uses nothing from outside itself.
export const measure = ({ touch }) => {
  const found = [];
  const say = (rule, says) => found.push({ rule, says });
  const all = (css, from = document) => [...from.querySelectorAll(css)];
  const px = (n) => Math.round(n * 10) / 10;
  // Words kept for a screen reader are clipped to nothing.
  const clipped = (el) => getComputedStyle(el).clipPath !== "none";
  const shown = (el) => el.checkVisibility({ visibilityProperty: true }) && !el.closest("[inert]") && !clipped(el);
  const title = (el) => (el.getAttribute("aria-label") || el.closest("label")?.querySelector(".of")?.textContent || el.textContent || el.id).trim().slice(0, 40);
  const PANES = { top: "the header", detail: "the detail", sheet: "the sheet", list: "the list", places: "the places", status: "the status line", ear: "the microphone's sign", app: "the page" };
  const paneOf = (el) => el.closest(".sheet, .detail, .top, .list, .places, .status, .ear");
  const paneName = (pane) => PANES[Object.keys(PANES).find((name) => pane.classList.contains(name))];
  // A scrolled strip or a sticky bar covers what passes under it, so those are apart.
  const layer = (el) => el.closest(".strip, .lead, .answers, .reach, .cards, .lines, .grp, .cols, .sheet, .detail, .top, .list, .places, .status, .ear");
  const NEAR = 8;
  const EDGE = 16;

  const refused = document.querySelector("[role=alert]:not(.sheet *)");
  if (refused) say("refused", `pine refused the screen: ${refused.textContent}`);

  const controls = all("button, input, select, textarea, a[href]").filter(shown);
  const solid = controls.filter((el) => el.matches(".b, .shot, .code, .undo, .line input, .line select, .line textarea"));

  // Corners
  const corner = getComputedStyle(document.documentElement).getPropertyValue("--corner").trim();
  for (const el of controls.filter((el) => el.matches(".b, .place, .row, .shot, .line :is(input, select, textarea)"))) {
    const got = getComputedStyle(el).borderTopLeftRadius;
    if (got !== corner) say("corner", `${title(el)} has a corner of ${got}; its neighbours have ${corner}`);
  }

  // A picture's buttons start under its name
  for (const el of all(".taken.failed .acts").filter(shown)) {
    const first = all(".b", el).find(shown);
    const off = first.getBoundingClientRect().left - el.closest(".taken").querySelector("h3").getBoundingClientRect().left;
    if (Math.abs(off) > 1) say("edge", `${title(first)} starts ${px(off)} from the name above it`);
  }

  // A picture still to take is one short row, and its empty box is the only button
  for (const el of all(".taken:has(.slot)").filter(shown)) {
    const buttons = all(".b", el).filter(shown);
    const name = el.querySelector("h3").getBoundingClientRect();
    const box = buttons[0]?.getBoundingClientRect();
    if (buttons.length !== 1) say("slot", `${title(el)} has ${buttons.length} buttons; its empty box is the one`);
    else if (name.top > box.bottom || name.left < box.right) say("slot", `${title(el)} is not beside its empty box`);
  }

  // Options start under the words that ask for them
  for (const el of all(".options").filter(shown)) {
    const asks = el.closest(".sheet, .guide")?.querySelector("h2");
    const off = asks ? el.getBoundingClientRect().left - asks.getBoundingClientRect().left : 0;
    if (Math.abs(off) > 1) say("edge", `the options start ${px(off)} from the question above them`);
  }

  // Gaps between controls, and from each to its pane's edge
  for (const [i, a] of solid.entries()) {
    const p = a.getBoundingClientRect();
    const pane = paneOf(a);
    const box = pane.getBoundingClientRect();
    const left = p.left - box.left - pane.clientLeft;
    const right = box.left + pane.clientLeft + pane.clientWidth - p.right;
    for (const [side, room] of [["left", left], ["right", right]]) {
      if (room < EDGE - 0.5) say("gap", `${title(a)} is ${px(room)} from the ${side} edge of ${paneName(pane)}; at least ${EDGE}`);
    }
    for (const b of solid.slice(i + 1)) {
      if (layer(a) !== layer(b)) continue;
      const q = b.getBoundingClientRect();
      const across = Math.max(q.left - p.right, p.left - q.right);
      const down = Math.max(q.top - p.bottom, p.top - q.bottom);
      if (Math.max(across, down) < NEAR - 0.5) say("gap", `${title(a)} is ${px(Math.max(across, down))} from ${title(b)}; at least ${NEAR}`);
    }
  }

  // One width down a column of buttons
  for (const group of all(".group").filter(shown)) {
    const wide = all(".line .b", group).filter(shown);
    for (const b of wide.slice(1)) {
      const [w, first] = [b.offsetWidth, wide[0].offsetWidth];
      if (Math.abs(w - first) > 1) say("width", `${title(b)} is ${w} wide under ${title(wide[0])}, which is ${first}; one column has one width`);
    }
  }

  // One height for buttons of one line, and air round them in a bar
  const wraps = (el) => {
    const label = el.querySelector(".label");
    return label && label.offsetHeight > 2 * parseFloat(getComputedStyle(label).fontSize);
  };
  const root = getComputedStyle(document.documentElement);
  const high = parseFloat(root.getPropertyValue("--hit")) * parseFloat(root.fontSize);
  for (const b of controls.filter((el) => el.matches(".b, .undo, .code, .close, .mode") && !el.closest(".reach") && !wraps(el))) {
    if (Math.abs(b.offsetHeight - high) > 1) say("height", `${title(b)} is ${b.offsetHeight} high in ${paneName(paneOf(b))}; every button is ${px(high)}`);
  }
  for (const bar of all(".top, .status, .answers, .lead, .places").filter(shown)) {
    if (bar.matches(".lead") && getComputedStyle(bar).position !== "sticky") continue;
    const box = bar.getBoundingClientRect();
    for (const b of all("button:not(.place), .close", bar).filter(shown)) {
      const p = b.getBoundingClientRect();
      const air = Math.min(p.top - box.top, box.bottom - p.bottom);
      if (air < NEAR - 0.5) say("bar", `${title(b)} has ${px(air)} above or below it in its bar; at least ${NEAR}`);
    }
  }

  // Words of a node, as the boxes they are drawn in
  const inked = (el) => {
    const walk = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
    const boxes = [];
    while (walk.nextNode()) {
      if (!walk.currentNode.data.trim() || !shown(walk.currentNode.parentElement)) continue;
      const range = document.createRange();
      range.selectNodeContents(walk.currentNode);
      boxes.push(...range.getClientRects());
    }
    return boxes;
  };
  const reach = (el) => { const boxes = inked(el); return boxes.length ? Math.max(...boxes.map((r) => r.right)) - Math.min(...boxes.map((r) => r.left)) : 0; };
  const rem = parseFloat(getComputedStyle(document.documentElement).fontSize);

  for (const group of all(".group").filter(shown)) {
    // Rows that wrap keep apart
    const lines = all(".line", group).filter((el) => shown(el) && inked(el).length);
    for (const [i, el] of lines.slice(1).entries()) {
      const gap = Math.min(...inked(el).map((r) => r.top)) - Math.max(...inked(lines[i]).map((r) => r.bottom));
      if (gap < 7) say("air", `${title(el)} is ${px(gap)} under ${title(lines[i])}; at least 7 between rows`);
    }

    // A label wraps only when the values beside it need the room
    const pairs = lines.filter((el) => !el.matches(".long")).map((el) => [el.querySelector(".of"), el.querySelector(".is")]).filter(([of, is]) => of && is);
    const beside = pairs.filter(([of, is]) => is.getBoundingClientRect().left > of.getBoundingClientRect().left + 1);
    const folded = (el) => new Set(inked(el).map((r) => Math.round(r.top))).size > 1;
    const wraps = beside.some(([, is]) => folded(is)) ? null : beside.find(([of]) => folded(of));
    const spare = Math.min(...beside.map(([, is]) => is.getBoundingClientRect().width - reach(is)));
    if (wraps && spare > 24) say("room", `${title(wraps[0])} wraps while every value beside it has ${px(spare)} to spare`);
  }

  // Labels on one edge, values on another. A group with a longer label moves its own values.
  for (const pane of all(".detail, .waits").filter(shown)) {
    const edges = { labels: [], values: [] };
    const moved = new Map();
    for (const el of all(".group .of", pane).filter(shown)) edges.labels.push([el, el.getBoundingClientRect().left]);
    for (const el of all(".line:not(.long) :is(.is, input, select, textarea)", pane).filter(shown)) {
      const style = getComputedStyle(el);
      const at = [el, el.getBoundingClientRect().left + parseFloat(style.borderLeftWidth) + parseFloat(style.paddingLeft)];
      const group = el.closest(".group");
      if (!group || !all(".of", group).some((of) => reach(of) > 6.5 * rem)) edges.values.push(at);
      else moved.set(group, [...(moved.get(group) ?? []), at]);
    }
    for (const [group, list] of moved) edges[`values under ${title(group.querySelector("h3") ?? group)}`] = list;
    for (const [kind, list] of Object.entries(edges)) {
      for (const [el, x] of list.slice(1)) {
        if (Math.abs(x - list[0][1]) > 1) say("edge", `${title(el)} starts ${px(x - list[0][1])} from ${title(list[0][0])}; ${kind} share one left edge`);
      }
    }
  }

  // The title, the headings and the rows of a list start on one line
  const starts = [...[...(document.querySelector(".top")?.children ?? [])].filter(shown).slice(0, 1), ...all(".grp").filter((el) => el.checkVisibility() && !el.closest("[inert]")), ...all(".why").filter(shown), ...all(".row > :first-child").filter(shown)].map((el) => {
    const inside = el.matches("button") ? 0 : parseFloat(getComputedStyle(el).paddingLeft);
    return [el, el.getBoundingClientRect().left + inside];
  });
  for (const [el, x] of starts.slice(1)) {
    if (Math.abs(x - starts[0][1]) > 0.5) say("edge", `${title(el.closest(".row") ?? el)} starts ${px(x - starts[0][1])} from ${title(starts[0][0])}; a list has one left edge`);
  }

  // Everything the program gave is in view
  const closed = document.querySelector(".selecting:not(.open)") && !document.querySelector(".top .menu")?.checkVisibility();
  for (const el of all("[id^='act-']")) {
    const pane = paneOf(el);
    if (!pane?.checkVisibility({ visibilityProperty: true }) || el.closest("[inert]")) continue;
    if (!shown(el) && !(closed && el.closest(".group"))) say("hidden", `${title(el)} is not in view in ${paneName(pane)}, and nothing says so`);
  }
  // Choosing several puts the places away until Done.
  if (document.querySelector(".place") && all(".list").some(shown) && !document.querySelector(".selecting") && !all(".place, .menu").some(shown)) say("hidden", "nothing in view leads to the other places");
  for (const row of all(".row").filter(shown)) {
    for (const el of all(".name, .next, .value", row)) {
      if (el.textContent && !shown(el)) say("hidden", `the ${el.classList[0]} of ${title(row)} is not in view`);
    }
    const name = row.querySelector(".name");
    const least = 4 * parseFloat(getComputedStyle(name).fontSize);
    if (name.scrollWidth > name.clientWidth && name.clientWidth < least) say("cut", `the name in ${title(row)} has ${name.clientWidth} to show itself in; at least ${least}`);
  }

  // Words of one line stand on one line
  const middle = (el) => { const r = el.getClientRects()[0]; return (r.top + r.bottom) / 2; };
  for (const line of all(".line.long").filter(shown)) {
    const undo = line.querySelector(".b");
    if (undo && Math.abs(middle(undo) - middle(line.querySelector(".of"))) > 1.5) say("row", `${title(undo)} is not on the line of its label`);
  }
  const table = all(".cols").some((el) => el.checkVisibility());
  for (const row of all(".row").filter(shown)) {
    const cells = all(table ? ".name, .code, .who, .where, .next, .value, .floor, .date" : ".who, .where", row).filter((el) => el.textContent && shown(el));
    const words = document.createRange();
    const wide = cells.reduce((sum, el) => { words.selectNodeContents(el); return sum + words.getBoundingClientRect().width; }, 0);
    if (!table && wide > row.clientWidth / 2) continue;
    for (const el of cells.slice(1)) {
      const off = middle(el) - middle(cells[0]);
      if (Math.abs(off) > 1.5) say("row", `the ${el.classList[0]} of ${title(row)} is ${px(off)} off the line of its ${cells[0].classList[0]}`);
    }
  }
  for (const sign of all(".sign").filter((el) => el.checkVisibility() && !el.closest("[inert]"))) {
    const range = document.createRange();
    range.setStart(sign.nextSibling, 0);
    range.setEnd(sign.nextSibling, 1);
    if (Math.abs(middle(sign) - middle(range)) > 4) say("row", `the ${sign.textContent} of "${sign.nextSibling.textContent.slice(0, 40)}" is on another line`);
  }

  // A code copied by hand reads from arm's length, on one line
  // A camera needs every square, large, black on white, with its empty edge.
  for (const el of all(".scan").filter(shown)) {
    const box = el.getBoundingClientRect();
    const squares = Number(decodeURIComponent(el.src).match(/viewBox='\S+ \S+ (\d+)/)?.[1]);
    const each = Math.min(box.width, box.height) / squares;
    if (!(each >= 3)) say("scan", `each square of ${title(el)} is ${px(each)}; at least 3 for a camera`);
    if (Math.abs(box.width - box.height) > 1) say("scan", `${title(el)} is ${px(box.width)} by ${px(box.height)}, and a code is square`);
    const pane = paneOf(el).getBoundingClientRect();
    if (box.left < pane.left || box.right > pane.right) say("scan", `${title(el)} runs past ${paneName(paneOf(el))}`);
    for (let at = el; at; at = at.parentElement) {
      const style = getComputedStyle(at);
      if (style.filter !== "none" || style.opacity !== "1" || style.mixBlendMode !== "normal") say("scan", `${title(el)} is tinted`);
    }
    if (parseFloat(getComputedStyle(el).borderRadius) > 0) say("scan", `${title(el)} has its corners cut`);
  }

  for (const el of all(".mark > :first-child").filter(shown)) {
    const size = parseFloat(getComputedStyle(el).fontSize);
    if (size < 48) say("far", `the code ${title(el)} is ${px(size)} high; at least 48 to be read from arm's length`);
    if (el.getClientRects().length > 1) say("far", `the code ${title(el)} breaks over ${el.getClientRects().length} lines`);
  }

  // Equal answers look equal, and stand apart from Cancel
  for (const group of all(".equals").filter(shown)) {
    const buttons = all(".b", group);
    const [first] = buttons;
    for (const b of buttons) {
      const same = Math.abs(b.offsetWidth - first.offsetWidth) <= 1 && Math.abs(b.getBoundingClientRect().left - first.getBoundingClientRect().left) <= 1;
      if (!same) say("equal", `${title(b)} is not drawn level with ${title(first)}, and they are equal answers`);
      if (getComputedStyle(b).backgroundColor !== getComputedStyle(first).backgroundColor) say("equal", `${title(b)} stands out from ${title(first)}, and they are equal answers`);
    }
    const apart = group.parentElement.querySelector(".answers .b").getBoundingClientRect().top - buttons.at(-1).getBoundingClientRect().bottom;
    const between = parseFloat(getComputedStyle(group).rowGap);
    if (group.parentElement.scrollHeight <= group.parentElement.clientHeight + 1 && apart < 2 * between) say("equal", `Cancel is ${px(apart)} from the answers, which are ${px(between)} from each other`);
  }

  // What was found is read, so its words start where the question's do
  for (const b of all(".question .acts .b").filter(shown)) {
    const words = document.createRange();
    words.selectNodeContents(b);
    if (words.getBoundingClientRect().left - b.getBoundingClientRect().left > 1.25 * rem) say("found", `${title(b)} is a line to read and does not start at its left`);
  }

  // Words are cut or scrolled only once their sheet fills the window. The
  // panes scroll by nature, and a field holds what the person typed. News of
  // what was scanned ends in an ellipsis and opens, so a camera keeps its place.
  const spare = (sheet) => innerHeight - (document.querySelector(".ear")?.getBoundingClientRect().height ?? 0) - sheet.getBoundingClientRect().height;
  for (const el of all("body *").filter((el) => el.clientHeight > 0 && el.scrollHeight > el.clientHeight + 1)) {
    if (getComputedStyle(el).overflowY === "visible" || el.matches(".list, .detail, .places, .strip, .cards, .heard, .tell summary, input, textarea, select") || !shown(el)) continue;
    if (el.clientHeight >= innerHeight - 1 && getComputedStyle(el).overflowY !== "hidden") continue;
    const sheet = el.closest(".sheet");
    const goes = `${title(el) || el.localName} needs ${px(el.scrollHeight)} and shows ${px(el.clientHeight)}`;
    if (!sheet || (el !== sheet && !el.matches(".lines"))) say("room", `${goes}; words are never cut or scrolled in a box of their own`);
    else if (spare(sheet) > 2 * rem + 1) say("room", `${goes} while the window has ${px(spare(sheet))} to spare`);
  }

  // A sheet that goes on below its answers shows it
  for (const el of all(".sheet").filter((el) => shown(el) && el.scrollHeight - el.clientHeight > 1 && el.scrollTop < 1)) {
    const fade = getComputedStyle(el.querySelector(".answers"), "::before");
    const arrow = getComputedStyle(el.querySelector(".answers"), "::after");
    if (!(parseFloat(fade.height) >= 1.5 * rem && (fade.opacity === "1" || fade.animationName === "below") && fade.content !== "none" && fade.backgroundImage.includes("gradient"))) say("below", `the sheet goes on under ${title(el.querySelector(".answers"))} and does not show it`);
    else if (arrow.content === "none" || !arrow.maskImage.includes("url") || arrow.animationName !== "below") say("below", `the sheet goes on under ${title(el.querySelector(".answers"))} and no arrow says so`);
  }

  for (const el of all(".lines").filter((el) => shown(el) && el.scrollHeight - el.clientHeight - el.scrollTop > 1)) {
    const fade = getComputedStyle(el, "::after");
    if (fade.content === "none" || fade.animationName !== "below" || parseFloat(fade.height) < 1.5 * rem) say("below", `${title(el)} goes on below and does not show it`);
  }

  // Every place has a picture beside its name
  for (const el of all(".place:not(.close) .ic").filter(shown)) {
    if (!getComputedStyle(el).maskImage.includes("url")) say("symbol", `${title(el.closest(".place"))} has no picture beside its name`);
  }

  // Icons along the bottom are level, however long a place's name is
  const icons = all(".places:not(.all) .place .ic").filter((el) => shown(el) && getComputedStyle(el.closest(".places")).display === "grid");
  for (const icon of icons.slice(1)) {
    const off = icon.getBoundingClientRect().top - icons[0].getBoundingClientRect().top;
    if (Math.abs(off) > 0.5) say("row", `the icon of ${title(icon.closest(".place"))} is ${px(off)} from the first place's; they stand on one line`);
  }

  // More only when the places do not fit, and never beside an ellipsis
  const more = document.getElementById("places-more");
  if (more && shown(more)) {
    const places = all(".places .place:not(.more, .close)");
    const each = 3.5 * parseFloat(getComputedStyle(document.documentElement).fontSize);
    const style = getComputedStyle(more.parentElement);
    const room = more.parentElement.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight);
    if (places.length * each <= room) say("more", `More hides places that fit: ${places.length} need ${px(places.length * each)} of ${px(room)}`);
  }
  for (const el of controls.filter((el) => /^(More|…|\.\.\.)$/.test(el.textContent.trim()))) {
    const beside = [...el.parentElement.children].find((other) => other !== el && shown(other) && /(…|\.\.\.)$/.test(other.textContent.trim()));
    if (beside) say("more", `${title(el)} is beside ${title(beside)}, and both promise more`);
  }

  // Text: nothing cut off, nothing over anything else, and enough contrast
  const colour = (css) => {
    const [r, g, b, a = 1] = css.match(/[\d.]+/g).map(Number);
    return { r, g, b, a };
  };
  const over = (top, under) => ({
    r: top.r * top.a + under.r * (1 - top.a), g: top.g * top.a + under.g * (1 - top.a), b: top.b * top.a + under.b * (1 - top.a), a: 1,
  });
  const behind = (el) => {
    const layers = [];
    for (let at = el; at; at = at.parentElement) {
      const c = colour(getComputedStyle(at).backgroundColor);
      if (c.a > 0) layers.push(c);
      if (c.a === 1) break;
    }
    return layers.reverse().reduce((under, top) => over(top, under), { r: 255, g: 255, b: 255, a: 1 });
  };
  const bright = ({ r, g, b }) => {
    const [x, y, z] = [r, g, b].map((v) => { const s = v / 255; return s <= 0.04045 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4; });
    return 0.2126 * x + 0.7152 * y + 0.0722 * z;
  };
  const contrast = (el, css) => {
    const under = behind(el);
    const [hi, lo] = [bright(over(colour(css), under)), bright(under)].sort((a, b) => b - a);
    return (hi + 0.05) / (lo + 0.05);
  };

  // While a page loads there is only the loading screen, which keeps to its room
  const loading = document.querySelector("pine-loading");
  if (loading) {
    const dark = document.querySelector("meta[name=color-scheme]")?.content === "dark";
    const under = colour(getComputedStyle(loading).backgroundColor);
    for (const el of [loading, ...all(":not(style)", loading.shadowRoot)]) {
      const style = getComputedStyle(el);
      const words = [...el.childNodes].filter((n) => n.nodeType === Node.TEXT_NODE).map((n) => n.data.trim()).join("");
      const fills = [style.backgroundColor, ...(style.backgroundImage.match(/rgba?\([^)]*\)/g) ?? [])].map(colour).filter((c) => c.a > 0);
      if (dark && fills.some((c) => bright(c) > 0.06)) say("room", `the loading screen's ${el.className || el.localName} is filled with light`);
      if (!words) continue;
      const ink = bright(colour(style.color));
      const [hi, lo] = [ink, bright(el === loading ? under : fills[0] ?? under)].sort((a, b) => b - a);
      if (dark && ink > 0.62) say("room", `"${words}" is too bright while it loads`);
      if ((hi + 0.05) / (lo + 0.05) < 4.5) say("contrast", `"${words}" has a contrast of ${((hi + 0.05) / (lo + 0.05)).toFixed(2)} while it loads; at least 4.5`);
    }
    return found;
  }

  const texts = [];
  const nodes = document.createTreeWalker(document.querySelector(".app")?.parentElement ?? document.body, NodeFilter.SHOW_TEXT);
  while (nodes.nextNode()) {
    const el = nodes.currentNode.parentElement;
    if (!nodes.currentNode.data.trim() || el.closest("style, script, option, textarea") || !shown(el)) continue;
    const range = document.createRange();
    range.selectNodeContents(nodes.currentNode);
    texts.push({ el, says: nodes.currentNode.data.trim().slice(0, 40), rects: [...range.getClientRects()] });
  }
  for (const t of texts) {
    const holder = t.el.closest("button, .option, .sheet, .detail, .top, .status, .places, .list, .ear");
    const box = holder.getBoundingClientRect();
    const trimmed = t.el.closest(".row");
    for (const r of trimmed ? [] : t.rects) {
      const past = Math.max(box.left - r.left, r.right - box.right);
      if (past > 1) { say("cut", `"${t.says}" runs ${px(past)} past ${holder.matches("button") ? "its button" : paneName(holder) ?? "its option"}`); break; }
    }
    if (!t.el.closest(":disabled")) {
      const ratio = contrast(t.el, getComputedStyle(t.el).color);
      if (ratio < 4.5) say("contrast", `"${t.says}" has a contrast of ${ratio.toFixed(2)}; at least 4.5`);
    }
  }
  for (const el of controls.filter((el) => el.placeholder && !el.value)) {
    const ratio = contrast(el, getComputedStyle(el, "::placeholder").color);
    if (ratio < 4.5) say("contrast", `"${el.placeholder}" has a contrast of ${ratio.toFixed(2)}; at least 4.5`);
  }
  for (const [i, a] of texts.entries()) {
    for (const b of texts.slice(i + 1)) {
      if (a.el.closest(".row") || layer(a.el) !== layer(b.el)) continue;
      const hit = a.rects.some((p) => b.rects.some((q) => Math.min(p.right, q.right) - Math.max(p.left, q.left) > 1 && Math.min(p.bottom, q.bottom) - Math.max(p.top, q.top) > 3));
      if (hit) say("overlap", `"${a.says}" is drawn over "${b.says}"`);
    }
  }
  for (const pane of all(".detail, .sheet, .list, .top, .places, .status").filter(shown)) {
    if (pane.scrollWidth > pane.clientWidth + 1) say("cut", `${paneName(pane)} is ${pane.scrollWidth} wide in a space of ${pane.clientWidth}`);
  }

  // A stage is read from across a room, and its buttons never leave the window
  for (const stage of all(".glance").filter(shown)) {
    // Tabbing to a button scrolls it into view, so look from the top again.
    const pane = stage.parentElement;
    const scrolled = pane.scrollTop;
    pane.scrollTop = 0;
    const words = stage.querySelector(".says.short");
    // A narrow stage has room for words a fifth as high as it is wide.
    const least = Math.min(4.5 * parseFloat(root.fontSize), stage.clientWidth / 5);
    if (words && parseFloat(getComputedStyle(words).fontSize) < least) say("stage", `${title(words)} is ${px(parseFloat(getComputedStyle(words).fontSize))} high, too small to read from across a room; at least ${px(least)}`);
    const buttons = all(".reach .b", stage);
    const held = buttons.length > 0 && getComputedStyle(stage.querySelector(".reach")).position === "sticky";
    const tallest = Math.max(...buttons.map((b) => b.offsetHeight));
    for (const b of buttons) {
      const box = b.getBoundingClientRect();
      if (held && (box.bottom > innerHeight + 0.5 || box.top < 0)) say("stage", `${title(b)} is out of the window`);
      if (held && words && box.top < words.getBoundingClientRect().bottom && box.bottom < innerHeight / 2) say("stage", `${title(b)} is above ${title(words)}, out of a thumb's reach`);
      if (b.offsetHeight < 1.25 * high || (!wraps(b) && tallest - b.offsetHeight > 1 && !buttons.some(wraps))) say("stage", `${title(b)} is ${b.offsetHeight} high; a stage's buttons are all ${px(1.3 * high)} or more`);
    }
    const bar = stage.querySelector(".reach")?.getBoundingClientRect();
    for (const b of all(".question .b", stage)) {
      if (held && b.getBoundingClientRect().bottom > bar.top + 0.5) say("stage", `${title(b)} is behind the stage's buttons`);
    }
    pane.scrollTop = scrolled;
  }

  // News comes and goes beside a picture a person is aiming, so it has its room
  // at all times, and the newest card is in view under it.
  for (const scene of all(".scene").filter(shown)) {
    for (const pane of [scene.parentElement, ...all(".cards", scene)]) pane.scrollTop = 0;
    const tell = scene.querySelector(".tell");
    const two = 2 * parseFloat(getComputedStyle(tell).lineHeight);
    if (tell.offsetHeight < two - 1 || (tell.offsetHeight > two + 8 && !tell.matches(".due"))) say("scene", `the news has ${px(tell.offsetHeight)} of room; it is two lines, ${px(two)}, with words or without`);
    const view = scene.querySelector("canvas")?.getBoundingClientRect();
    const name = scene.querySelector(".scanned h2")?.getBoundingClientRect();
    if (view && view.height > innerHeight * 0.62) say("scene", `the picture is ${px(view.height)} high in a window of ${innerHeight}, which leaves no room for what it reads`);
    if (parseFloat(root.fontSize) < 24 && name && (name.top < 0 || name.top > innerHeight * 0.75)) say("scene", `the open card starts ${px(name.top)} down a window of ${innerHeight}, out of view`);
  }

  // However many cards wait, each keeps all its words and an edge of its own
  for (const stack of all(".cards").filter(shown)) {
    const cards = [...stack.children];
    for (const [i, one] of cards.entries()) {
      const words = Math.max(0, ...inked(one).map((r) => r.bottom)) - one.getBoundingClientRect().bottom;
      if (one.scrollHeight > one.clientHeight + 1 || words > 0.5) say("cards", `${title(one)} is taller than its card`);
      if (one.matches(".closed") && parseFloat(getComputedStyle(one).borderTopWidth) < 1) say("cards", `nothing shows where ${title(one)} begins`);
      const room = i + 1 < cards.length ? cards[i + 1].getBoundingClientRect().top - one.getBoundingClientRect().bottom : NEAR;
      if (room < NEAR - 0.5) say("cards", `${title(one)} is ${px(room)} from the card under it; at least ${NEAR}`);
    }
  }

  // A long list opens at its marked line, and Tab stops in it once
  for (const list of all(".lines").filter(shown)) {
    const marked = list.querySelector("[aria-current]");
    const stops = list.querySelectorAll("[tabindex='0']").length;
    if (stops !== 1) say("lines", `Tab stops ${stops} times among the lines; once, and the arrow keys do the rest`);
    if (!marked) continue;
    // Tab has scrolled it since, so look where it opened
    list.scrollTop = window.openedAt ?? list.scrollTop;
    const [line, box] = [marked.getBoundingClientRect(), list.getBoundingClientRect()];
    if (line.top < box.top - 1 || line.bottom > box.bottom + 1) say("lines", `${title(marked)} is marked and out of view`);
    if (Number(getComputedStyle(marked).fontWeight) < 600) say("lines", `only colour marks ${title(marked)}`);
  }

  // The sign that the microphone is on covers nothing, and nothing covers it
  for (const ear of all(".ear")) {
    const box = ear.getBoundingClientRect();
    const over = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2);
    if (!ear.contains(over) || box.top < 0 || box.width < innerWidth - 1) say("ear", "the microphone is on, and its sign is covered or out of view");
    if (ear.scrollWidth > ear.clientWidth || ear.scrollHeight > ear.clientHeight + 1) say("ear", "the microphone's sign is cut");
    for (const el of all(".app, .sheet")) if (el.getBoundingClientRect().top < box.bottom - 0.5) say("ear", `the microphone's sign covers ${paneName(el)}`);
    if (!document.title.startsWith(`${ear.firstChild.textContent}: `)) say("ear", `the title is ${document.title}, and another tab would not show that the microphone is on`);
  }

  // In a dark room nothing is filled with light but a code to scan, which a camera has to read,
  // and a mark no larger than a letter and the space around it
  const html = document.documentElement;
  if (html.dataset.room === "dark") {
    const ink = bright(colour(getComputedStyle(document.body).color));
    if (getComputedStyle(html).colorScheme !== "dark") say("room", "the browser draws its own parts light");
    if (getComputedStyle(html).scrollbarColor === "auto") say("room", "the scrollbar is the browser's own, which is bright");
    const bars = document.querySelector("meta[name=theme-color]");
    const back = colour(getComputedStyle(document.body).backgroundColor);
    const asked = (bars?.content.match(/[\da-f]{2}/gi) ?? []).map((n) => parseInt(n, 16)).join();
    if (asked !== [back.r, back.g, back.b].join()) say("room", `the browser's bars are ${bars?.content ?? "its own colour"}, unlike the page`);
    const mark = 2 * parseFloat(getComputedStyle(html).fontSize);
    const large = (el) => { const box = el.getBoundingClientRect(); return Math.min(box.width, box.height) > mark || Math.max(box.width, box.height) > mark * 2; };
    for (const el of all("body, body *").filter((el) => shown(el) && !el.matches(".ic") && large(el))) {
      const fill = colour(getComputedStyle(el).backgroundColor);
      if (fill.a > 0 && bright(fill) > 0.06) say("room", `${title(el)} is filled with light`);
    }
    for (const t of texts) if (bright(colour(getComputedStyle(t.el).color)) > 0.62) say("room", `"${t.says}" is too bright`);
    const button = Object.assign(document.createElement("i"), { style: "background: var(--button)" });
    document.body.append(button);
    const most = bright(colour(getComputedStyle(button).backgroundColor));
    button.remove();
    for (const ear of all(".ear").filter(shown)) {
      if (bright(colour(getComputedStyle(ear).color)) > ink) say("room", "the microphone's sign is brighter than the words");
      if (bright(colour(getComputedStyle(ear).backgroundColor)) > most) say("room", "the microphone's sign is lit more than a button");
    }
    for (const el of all("h1").filter(shown)) if (bright(colour(getComputedStyle(el).color)) >= ink) say("room", `the title ${title(el)} is as bright as the words`);
  }

  // A thing to do is a card with its name, why and button, and only one on the page leads
  for (const job of all(".job").filter(shown)) {
    const name = job.querySelector("h3")?.textContent ?? "";
    if (!name || !job.querySelector(".reason")?.textContent) say("job", "a thing to do has no name or does not say why");
    const buttons = [...job.querySelectorAll(".does .b")];
    if (buttons.length < 1 || buttons.length > 2) say("job", `${name} has ${buttons.length} buttons`);
    for (const b of buttons) if (!b.getAttribute("aria-label")?.includes(name)) say("job", `${b.textContent} does not tell a screen reader it is for ${name}`);
  }
  if (all(".home .b.main").filter(shown).length > 1) say("job", "more than one button on Home is the main one");
  if (all(".job").length > 4 && document.getElementById("jobs-more")?.textContent !== "Show Fewer") say("job", "more than four things to do are shown before anybody asked");

  // A press never leaves a keyboard with nowhere to go on from
  if (window.pressed && (!window.openedOn || window.openedOn === document.body)) say("focus", "a press left the keyboard focus on nothing");

  // A sheet takes the focus when it opens, so a keyboard is never left under it
  for (const sheet of all(".sheet").filter(shown)) {
    const coming = !sheet.hasAttribute("aria-modal");
    if (window.openedOn && !coming && !sheet.contains(window.openedOn)) say("focus", "the sheet opened and the keyboard focus is not in it");
    if (coming && sheet.contains(window.openedOn)) say("focus", "the sheet is still coming and has the keyboard focus");
  }

  // A sheet has a way out a finger can press
  for (const sheet of all(".sheet").filter(shown)) {
    const out = [...sheet.querySelectorAll("button")].find((b) => /^(Cancel|Close|Done)$/.test(b.textContent.trim()) && shown(b) && !b.disabled);
    if (!out) say("out", "the sheet has no Cancel, Close or Done to press");
  }

  // An answer that destroys something is never the filled one, and waits for its word
  const filled = getComputedStyle(document.documentElement).getPropertyValue("--fill") && Object.assign(document.createElement("i"), { style: "background: var(--fill)" });
  if (filled) document.body.append(filled);
  for (const b of all(".b.bad")) if (getComputedStyle(b).backgroundColor === getComputedStyle(filled).backgroundColor) say("destroys", `${title(b)} destroys something and is the filled one`);
  filled?.remove();
  for (const holds of all(".holds")) {
    const told = all(`[aria-describedby="${holds.id}"]`);
    const typed = told.find((el) => el.matches("input"));
    const answer = told.find((el) => el.matches("button"));
    const word = document.querySelector(".sheet .word")?.textContent.toLowerCase();
    if (!typed || !answer || !shown(holds)) say("holds", "nothing says why the answer cannot be pressed yet");
    else if (answer.disabled === (typed.value.trim().toLowerCase() === word)) say("holds", `${title(answer)} ${answer.disabled ? "cannot" : "can"} be pressed with "${typed.value}" typed`);
  }

  // What a browser threw is for the console
  const raw = document.body.innerText.match(/\b([A-Z]\w*(Error|Exception)|\[object \w+\])/);
  if (raw) say("raw", `the page shows ${raw[0]}, which means nothing to a person`);

  // An empty box is empty
  for (const el of all("input, textarea")) if (el.placeholder === "None") say("none", `${title(el)} shows None as if it were typed`);

  // The foot takes room only for words
  for (const foot of all(".status")) {
    if (!foot.innerText.trim() && foot.offsetHeight > 0) say("foot", `the status line says nothing and is ${foot.offsetHeight} high`);
  }

  // A name that takes the focus to be read out is not a control, so it has no ring
  const before = document.activeElement;
  for (const name of all(":is(h1, h2, h3)[tabindex='-1']").filter(shown)) {
    name.focus({ preventScroll: true, focusVisible: true });
    if (getComputedStyle(name).outlineStyle !== "none") say("ring", `${title(name)} cannot be pressed and is drawn with a focus ring`);
  }
  before?.focus({ preventScroll: true });

  const page = document.documentElement;
  if (page.scrollHeight > page.clientHeight + 1) say("cut", `the page is ${page.scrollHeight} high in a window of ${page.clientHeight}, so all of it scrolls`);

  // Fingers
  if (touch) {
    for (const el of controls) {
      const box = (el.matches(".option input, .b input") ? el.closest(".option, .b") : el).getBoundingClientRect();
      if (Math.min(box.width, box.height) < 43.5) say("touch", `${title(el)} is ${px(box.width)} by ${px(box.height)}; at least 44 by 44 for a finger`);
    }
  }

  // Keyboard, from the walk made before this ran
  if (window.reached) {
    for (const el of controls) {
      if (el.disabled || window.reached.has(el)) continue;
      if (el.matches(".row") && all(".row").some((r) => window.reached.has(r))) continue;
      if (el.matches(".lines .pick") && all(".lines .pick").some((l) => window.reached.has(l))) continue;
      if (el.type === "radio" && all("input[type=radio]").some((r) => r.name === el.name && window.reached.has(r))) continue;
      say("keyboard", `Tab never reaches ${title(el)}`);
    }
    for (const el of window.ringless) if (el.isConnected) say("ring", `${title(el)} shows no focus ring`);
  }
  return found;
};

// breaks spoil a drawn page once for each check in measure.
export const breaks = [
  { rule: "refused", on: "one item", js: `document.body.insertAdjacentHTML("beforeend", "<p role=alert>A rule</p>")` },
  { rule: "corner", on: "one item", css: ".acts .b { border-radius: 999px; }" },
  { rule: "gap", on: "one item", css: ".group { margin-inline-end: -14px; }" },
  { rule: "gap", on: "one item", css: ".bar { gap: 2px; }" },
  { rule: "width", on: "one item", css: ".line .b { justify-self: end; }" },
  { rule: "stage", on: "a counter", css: ".says.short { font-size: 2rem; }" },
  { rule: "stage", on: "a player", phone: true, css: ".reach { transform: translateY(30rem); }" },
  { rule: "stage", on: "a player", css: ".reach .b { min-height: var(--hit); }" },
  { rule: "stage", on: "a counter", phone: true, css: ".reach { grid-row: 1; }" },
  { rule: "stage", on: "a line found by its words", phone: true, css: ".nears { display: grid !important; }" },
  { rule: "scene", on: "scanned cards", phone: true, css: ".tell { min-height: 0; }" },
  { rule: "scene", on: "scanned cards", phone: true, css: ".scene canvas { max-height: none; height: 90dvh; }" },
  { rule: "scene", on: "scanned cards", phone: true, css: ".scene { grid-template-rows: 90dvh auto; }" },
  { rule: "cards", on: "many scanned cards", phone: true, css: ".cards { grid-auto-rows: 2rem; }" },
  { rule: "cards", on: "many scanned cards", phone: true, css: ".cards { gap: 2px; }" },
  { rule: "cards", on: "many scanned cards", css: ".closed { border: 0; }" },
  { rule: "lines", on: "a line picked from a film", js: `document.querySelector(".lines").scrollTop = 0` },
  { rule: "lines", on: "a line picked from a film", js: `for (const line of document.querySelectorAll(".lines .pick")) line.tabIndex = 0` },
  { rule: "lines", on: "a line picked from a film", css: ".lines .pick[aria-current] { font-weight: 400; }" },
  { rule: "out", on: "a line picked from a film", css: "#cancel { display: none; }" },
  { rule: "destroys", on: "a word typed", css: ".b.bad { background: var(--fill); }" },
  { rule: "holds", on: "a word to type", js: `document.querySelector(".sheet .bad").disabled = false` },
  { rule: "holds", on: "a word to type", css: ".holds { display: none; }" },
  { rule: "raw", on: "a screen that may go dark", js: `document.querySelector("h1").textContent = "NotAllowedError"` },
  { rule: "none", on: "a word to type", js: `document.querySelector(".sheet input").placeholder = "None"` },
  { rule: "ear", on: "the microphone is on under a sheet", css: ".ear { z-index: 1; } .veil { inset: 0; }" },
  { rule: "ear", on: "the microphone is on", css: ".app { margin-top: 0; }" },
  { rule: "ear", on: "a script's microphone with its reason", css: ".hearing.reasoned { --ear: 1rem; }" },
  { rule: "ear", on: "the microphone is on", js: `Object.defineProperty(document, "title", { get: () => "Questions", set() {} })` },
  { rule: "foot", on: "many scanned cards", css: ".status { min-height: 1.9rem !important; }" },
  { rule: "ring", on: "many scanned cards", css: "h2:focus-visible { outline: 2px solid !important; }" },
  { rule: "cut", on: "many scanned cards", phone: true, css: ".top .b { white-space: nowrap; width: 5rem; }" },
  { rule: "equal", on: "a sleep timer", phone: true, css: ".equals { display: flex; flex-wrap: wrap; }" },
  { rule: "equal", on: "a sleep timer", css: ".equals .b:last-child { background: var(--fill); }" },
  { rule: "equal", on: "a sleep timer", css: ".sheet { gap: 0; } .sheet .answers { padding-top: 8px; }" },
  { rule: "found", on: "a line found by its words", css: ".question > .acts .b { justify-content: center; }" },
  { rule: "height", on: "one item", css: ".top .b { min-height: 0; height: 20px; }" },
  { rule: "height", on: "a deleted item", css: ".undo { min-height: 0; height: 18px; }" },
  { rule: "height", on: "the packing sheet", css: ".answers .b { min-height: 0; height: 18px; }" },
  { rule: "bar", on: "the packing sheet", css: ".sheet .answers { padding-block: 2px; }" },
  { rule: "bar", on: "a deleted item", css: ".status { padding-block: 2px !important; }" },
  { rule: "height", on: "reviewing", css: ".waits .b { min-height: 0; height: 18px; }" },
  { rule: "height", on: "history as stored", css: ".mode { min-height: 0; height: 18px; }" },
  { rule: "bar", on: "reviewing", css: ".sheet .answers { padding-block: 2px; }" },
  { rule: "bar", on: "changes waiting", css: ".status { padding-block: 2px !important; }" },
  { rule: "edge", on: "reviewing", css: ".waits .line:nth-of-type(3) .of { margin-left: 4px; }" },
  { rule: "edge", on: "one item", css: ".line:nth-of-type(2) .is { padding-left: 4px; }" },
  { rule: "edge", on: "the list", css: ".grp { padding-inline-start: 10px; }" },
  { rule: "edge", on: "the list", phone: true, css: ".row { padding-inline-start: 10px; }" },
  { rule: "hidden", on: "one item", css: ".acts .rest .b:last-child { display: none; }" },
  { rule: "hidden", on: "one item", css: ".places { display: none !important; }" },
  { rule: "row", on: "the list", css: ".row .who { display: block; margin-bottom: 10px; }" },
  { rule: "row", on: "the list", phone: true, css: ".row .who { display: block; margin-bottom: 10px; }" },
  { rule: "row", on: "the list", phone: true, css: ".place { align-content: center; }" },
  { rule: "row", on: "reviewing", css: ".held { white-space: normal; } .sign { margin-inline-end: 100%; }" },
  { rule: "row", on: "reviewing", css: ".long .b { align-self: center; margin-top: 60px; }" },
  { rule: "far", on: "a code to copy", css: ".mark { font-size: 24px; }" },
  { rule: "far", on: "a code to copy", css: ".mark { width: 100px; overflow-wrap: anywhere; }" },
  { rule: "scan", on: "connecting a phone", css: ".scan { width: 90px; }" },
  { rule: "scan", on: "connecting a phone", css: ".scan { aspect-ratio: 2; }" },
  { rule: "scan", on: "connecting a phone", css: ".sheet { opacity: .8; }" },
  { rule: "touch", on: "pictures to take", phone: true, css: ".take { min-height: 30px; }" },
  { rule: "edge", on: "a picture that failed", css: ".taken .b { margin-inline: 8px; }" },
  { rule: "slot", on: "pictures to take", css: ".slot { display: inline-flex !important; }" },
  { rule: "slot", on: "pictures to take", css: ".taken { grid-template-columns: 1fr !important; }" },
  { rule: "air", on: "what was paid for", css: ".line * { padding-block: 0 !important; }" },
  { rule: "room", on: "what was paid for", css: ".group { grid-template-columns: 6.5rem minmax(0, 1fr) auto !important; }" },
  { rule: "below", on: "connecting a phone", phone: true, css: ".answers::before { content: none !important; }" },
  { rule: "below", on: "connecting a phone", phone: true, css: ".answers::after { content: none !important; }" },
  { rule: "below", on: "a line picked from a film", phone: true, css: ".lines::after { content: none !important; }" },
  { rule: "room", on: "a text to agree to", phone: true, css: ".text { max-height: 6rem; overflow: auto; }" },
  { rule: "room", on: "a text to agree to", phone: true, css: ".sheet { max-height: 50dvh; }" },
  { rule: "room", on: "a line picked from a film", css: ".sheet > .lines { max-height: 10rem; }" },
  { rule: "room", on: "scanned cards with long words", phone: true, css: ".tell.due { max-height: 2.8em; overflow: hidden; }" },
  { rule: "symbol", on: "the list", css: ".place .ic { mask-image: none; }" },
  { rule: "ring", on: "pictures to take", css: ".b:has(input:focus-visible) { outline: none; }" },
  { rule: "edge", on: "an empty list", css: ".why { padding-inline: 0; }" },
  { rule: "keyboard", on: "a connection to finish", js: `document.querySelector("a.link").tabIndex = -1` },
  { rule: "edge", on: "home", css: ".home .why { padding-inline: 0; }" },
  { rule: "gap", on: "a guide's action", css: ".guide .answers { gap: 2px; }" },
  { rule: "cut", on: "home", phone: true, css: ".home { width: 600px; max-width: none; }" },
  { rule: "corner", on: "a secret and a file", css: ".line.asked input { border-radius: 0; }" },
  { rule: "edge", on: "ticking several", css: ".options { width: 10rem; margin-inline-start: auto; }" },
  { rule: "gap", on: "a month", css: ".period { gap: 0; } .period span { display: none; }" },
  { rule: "more", on: "the list", phone: true, js: `document.querySelectorAll(".place.far").forEach((el) => el.remove())` },
  { rule: "more", on: "one item", js: `document.querySelector(".rest").insertAdjacentHTML("beforeend", "<button class=b>…</button>")` },
  { rule: "cut", on: "one item", css: ".acts .b { width: 40px; white-space: nowrap; }" },
  { rule: "cut", on: "changes waiting", css: ".diff { position: static !important; } .detail .heard { top: 2000px; }" },
  { rule: "room", on: "a player in a dark room", css: ".b { background: #2b6be0 !important; }" },
  { rule: "room", on: "a player in a dark room", css: ".says { color: #fff; }" },
  { rule: "room", on: "a player in a dark room", css: "h1 { color: var(--ink) !important; }" },
  { rule: "room", on: "a script's microphone in a dark room", css: ".ear { color: #d9c8b0; }" },
  { rule: "room", on: "a script's microphone in a dark room", css: ".ear { background: #30281f; }" },
  { rule: "room", on: "a player in a dark room", css: ":root { color-scheme: light !important; }" },
  { rule: "room", on: "a player in a dark room", js: `document.querySelector("meta[name=theme-color]").remove()` },
  { rule: "room", on: "a player in a dark room", css: ":root { scrollbar-color: auto !important; }" },
  { rule: "room", on: "loading in a dark room", css: "pine-loading { color: #fff !important; }" },
  { rule: "room", on: "loading in a dark room", js: `document.querySelector("pine-loading").shadowRoot.querySelector("i").style.background = "linear-gradient(#2f9e6e, #1b6b4a)"` },
  { rule: "contrast", on: "loading in a dark room", css: "pine-loading { color: #4a4036 !important; }" },
  { rule: "focus", on: "a closed sheet whose button went", js: `document.activeElement.blur()` },
  { rule: "focus", on: "a sheet from another", js: `document.activeElement.blur()` },
  { rule: "focus", on: "arrivals: a lost connection while typing", js: `document.getElementById("cancel").focus()` },
  { rule: "job", on: "jobs: three", js: `document.querySelector(".job .b:not(.main)").classList.add("main")` },
  { rule: "job", on: "jobs: three", js: `document.querySelector(".job .b").removeAttribute("aria-label")` },
  { rule: "job", on: "jobs: many, all shown", js: `document.getElementById("jobs-more").remove()` },
  { rule: "overlap", on: "one item", css: ".about { margin-bottom: -60px; }" },
  { rule: "overlap", on: "ticking several", phone: true, css: ".option { flex-wrap: nowrap; } .option .label { flex: 1; }" },
  { rule: "touch", on: "one item", phone: true, css: ".b { min-height: 30px; }" },
  { rule: "contrast", on: "one item", css: ".soft, .of { color: #aaa; }" },
  { rule: "ring", on: "one item", css: ".b:focus-visible { outline: none; }" },
  { rule: "keyboard", on: "one item", js: `document.getElementById("copy").tabIndex = -1` },
];