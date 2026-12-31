// settings.ts - client-side console settings, persisted via the durable-cell primitive. Pure
// read/write with no DOM: the Settings app edits these, and the dashboard
// transport / boot read them. Distinct from the server's own resolved config (which the status API
// reports read-only) - these are BROWSER-side UI prefs the operator controls and never leave the
// machine. The clamp/trim validation lives in the getters, not the storage layer.
import type { Result } from "../gen/magus/types";
import { persisted } from "./persist";

// The insight/refresh poll interval, in ms. The live pool/health/runs arrive over the status SSE
// (push, not polled); this governs the one pollable feed, the VCS insight lenses. Default 20s, the
// value the transport used before this was configurable. Clamped to a sane range on read.
export const DEFAULT_POLL_MS = 20000;
const MIN_POLL_MS = 2000;
const MAX_POLL_MS = 300000;

const pollMs = persisted<number>("console-poll-ms", DEFAULT_POLL_MS);
const host = persisted<string>("console-host", "");

export function getPollMs(): number {
  const v = pollMs.get();
  if (Number.isFinite(v) && v >= MIN_POLL_MS && v <= MAX_POLL_MS) return v;
  return DEFAULT_POLL_MS;
}

export function setPollMs(ms: number): void {
  pollMs.set(ms);
}

// Durably save the poll interval WITHOUT applying it to the running session (Settings "Save"): it
// takes effect on the next load. See persist.persistOnly.
export function savePollMs(ms: number): void {
  pollMs.persistOnly(ms);
}

// An explicit default server host (host:port) to connect to when the URL carries no explicit attach
// (#port) and no remembered server - the "loopback URL override". Stored canonical (a bare port typed
// in Settings is expanded to 127.0.0.1:port before it lands here). "" means unset.
export function getDefaultHost(): string {
  return host.get().trim();
}

// Whether the last write of one preference reached storage. Await it after a set or a save.
export function settingWritten(
  name: "poll" | "host" | "focusRing" | "motion" | "nodeShapes",
): Promise<Result<void, Error>> {
  return { poll: pollMs, host, focusRing, motion, nodeShapes }[name].flushed();
}

// Each app bundle holds its own copy of the host cell, and the storage event reaches only OTHER
// tabs, so a live change is also announced in-document for the copies in this one.
export const DEFAULT_HOST_EVENT = "magus:default-host";

if (typeof document !== "undefined") {
  document.addEventListener(DEFAULT_HOST_EVENT, (e) => {
    const next = (e as CustomEvent<unknown>).detail;
    if (typeof next === "string" && host.get() !== next) host.set(next);
  });
}

// setDefaultHost applies a host to the running session. Subscribers fire only on a real change.
export function setDefaultHost(value: string): void {
  const next = value.trim();
  if (host.get() === next) {
    // An earlier write of this value may have failed, so store it again.
    host.persistOnly(next);
    return;
  }
  host.set(next);
  if (typeof document !== "undefined") {
    document.dispatchEvent(new CustomEvent(DEFAULT_HOST_EVENT, { detail: next }));
  }
}

// subscribeDefaultHost calls fn each time the default host is applied live, from Settings in this
// document or another tab. A durable-only Save does not fire it in the tab that saved (see
// persist.persistOnly for the cross-tab caveat). Returns the unsubscribe.
export function subscribeDefaultHost(fn: () => void): () => void {
  return host.subscribe(() => fn());
}

// The last server the dashboard reached, so a reload resumes it. The dashboard writes it; every
// app may read it as the fallback after the Settings address.
const rememberedHost = persisted<string | null>("dashboard-server", null);

export function getRememberedHost(): string | null {
  return rememberedHost.get();
}

export function rememberHost(value: string): void {
  rememberedHost.set(value);
}

// Durably save the default host WITHOUT applying it to the running session (Settings "Save").
export function saveDefaultHost(value: string): void {
  host.persistOnly(value.trim());
}

// Whether the split-pane focus outline is always shown, or only during keyboard navigation (the
// default). Off matches the browser's native :focus-visible behavior (no outline after a mouse click);
// On adds :root[data-focus-ring="always"] so the focused pane's outline shows regardless of input
// method. Distinct from theme (a repaint) - this only toggles an attribute, so it never needs a reload.
const focusRing = persisted<boolean>("console-focus-ring", false);

export function getFocusRing(): boolean {
  return focusRing.get();
}

// set = persist AND apply. The two were separate exports every caller had to remember to pair, and
// a set without its apply is a preference that is saved and invisible until the next load - which is
// what savePollMs-style persistOnly is FOR. Boot still calls applyFocusRing on its own, because
// there is nothing to persist there.
export function setFocusRing(on: boolean): void {
  focusRing.set(on);
  applyFocusRing(on);
}

// Durably save the focus-ring preference WITHOUT applying it to the running session (Settings "Save"):
// it takes effect on the next load. See persist.persistOnly.
export function saveFocusRing(on: boolean): void {
  focusRing.persistOnly(on);
}

// applyFocusRing reflects the preference onto the document root so the CSS keyed on
// :root[data-focus-ring="always"] takes effect. Call once at boot with the persisted value
// (getFocusRing()), and again whenever Settings applies a change live (Save & Apply).
export function applyFocusRing(on: boolean): void {
  if (on) document.documentElement.setAttribute("data-focus-ring", "always");
  else document.documentElement.removeAttribute("data-focus-ring");
}

// "auto" honors prefers-reduced-motion and nothing more; "reduced" stills the console regardless
// of the OS. Both exist because the OS setting is all-or-nothing across every site a person visits,
// and the graph's simulation never fully stops on its own. Mirrors the docs site, attribute name
// included.
export type MotionPref = "auto" | "reduced";

const motion = persisted<MotionPref>("console-motion", "auto");

export function getMotion(): MotionPref {
  return motion.get();
}

export function setMotion(v: MotionPref): void {
  motion.set(v);
  applyMotion(v);
}

// Durably save WITHOUT applying to the running session (Settings "Save"). See persist.persistOnly.
export function saveMotion(v: MotionPref): void {
  motion.persistOnly(v);
}

// theme.ts sets the same attribute pre-paint from the stored value, so nothing outside this module
// needs to call this: setMotion is the live path.
function applyMotion(v: MotionPref): void {
  if (v === "reduced") document.documentElement.setAttribute("data-motion", "reduced");
  else document.documentElement.removeAttribute("data-motion");
}

// On by default: color alone cannot separate twenty kinds for a color-blind reader (graph/shapes.ts
// carries the measurement), and SC 1.4.1 asks for a second channel rather than a better palette.
const nodeShapes = persisted<boolean>("console-node-shapes", true);

export function getNodeShapes(): boolean {
  return nodeShapes.get();
}

export function setNodeShapes(on: boolean): void {
  nodeShapes.set(on);
  applyNodeShapes(on);
}

// Durably save WITHOUT applying to the running session (Settings "Save"). See persist.persistOnly.
export function saveNodeShapes(on: boolean): void {
  nodeShapes.persistOnly(on);
}

// An attribute rather than a shared cell: the graph is a separate bundle painting to a canvas, and
// one MutationObserver over the root covers this and data-motion together.
export function applyNodeShapes(on: boolean): void {
  if (on) document.documentElement.removeAttribute("data-node-shapes");
  else document.documentElement.setAttribute("data-node-shapes", "off");
}
