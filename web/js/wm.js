// Window manager: moving, resizing, snapping, stacking and restoring windows.
import { h, glyph, icon, load, report } from "./ui.js";

export const apps = {}; // id -> { name, icon, w, h, single, open(win, args) }; filled by main.js
export const windows = []; // back to front

const workspace = document.getElementById("workspace");
const hint = document.getElementById("snap-hint");
const STORE = "termindos.windows";
const EDGES = ["n", "s", "e", "w", "ne", "nw", "se", "sw"];
let restored = false, uid = 0; // until restored, the saved layout must not be overwritten

export const focused = () => windows.findLast((w) => !w.min) ?? null;

function changed() {
  windows.forEach((w, i) => { w.el.style.zIndex = i + 1; });
  const top = focused();
  for (const w of windows) w.el.classList.toggle("focused", w === top);
  dispatchEvent(new Event("windows"));
  save();
}

let saveTimer;
export function save() {
  clearTimeout(saveTimer);
  saveTimer = setTimeout(saveNow, 200);
}
function saveNow() {
  if (!restored) return;
  localStorage.setItem(STORE, JSON.stringify(windows.map(({ app, args, rect, snap, min }) => ({ app, args, rect, snap, min }))));
}
addEventListener("pagehide", saveNow);

export function restore() {
  for (const s of load(STORE, [])) if (apps[s.app]) launch(s.app, s.args, s);
  restored = true;
  changed();
}

export function launch(id, args = {}, saved) {
  const app = apps[id];
  const existing = app.single && windows.find((w) => w.app === id);
  if (existing) {
    existing.focus();
    return existing;
  }
  const win = new Win(id, app, args, saved);
  windows.push(win);
  workspace.append(win.el);
  changed();
  Promise.resolve(app.open(win, args)).catch((err) => { report(err); win.destroy(); });
  return win;
}

class Win {
  constructor(id, app, args, saved) {
    this.uid = `w${++uid}`;
    Object.assign(this, { app: id, args, snap: saved?.snap ?? null, min: saved?.min ?? false });
    const { clientWidth: W, clientHeight: H } = workspace;
    const w = Math.min(app.w, W - 24), ht = Math.min(app.h, H - 24), step = (windows.length % 7) * 28;
    this.rect = saved?.rect ?? { x: Math.max(12, (W - w) / 2 - 70 + step), y: Math.max(8, (H - ht) / 3 - 40 + step), w, h: ht };

    // Set by apps: beforeClose() returns false to stay open, onClose cleans up.
    this.beforeClose = this.onClose = this.onResize = this.onFocus = null;

    this.titleEl = h("span", { class: "title" }, app.name);
    this.body = h("div", { class: "body" });
    const control = (cls, label, g, fn) => h("button", { class: cls, type: "button", "aria-label": label, title: label, onclick: fn }, glyph(g));
    this.bar = h("div", { class: "titlebar" },
      h("div", { class: "controls" },
        control("c-close", "Close", "close", () => this.close()),
        control("c-min", "Minimize", "min", () => this.minimize()),
        control("c-max", "Maximize", "max", () => this.setSnap(this.snap === "max" ? null : "max"))),
      h("span", { class: "win-icon" }, icon(app.icon)), this.titleEl);
    this.el = h("section", { class: "win", role: "dialog", "aria-label": app.name, tabindex: "-1" }, this.bar, this.body,
      EDGES.map((e) => h("div", { class: `edge ${e}`, onpointerdown: (ev) => this.resize(ev, e) })));

    this.el.addEventListener("pointerdown", () => this.raise(), true);
    this.el.addEventListener("focusin", () => this.raise());
    this.bar.addEventListener("pointerdown", (e) => this.move(e));
    this.bar.addEventListener("dblclick", (e) => { if (!e.target.closest("button")) this.setSnap(this.snap === "max" ? null : "max"); });
    this.observer = new ResizeObserver(() => { if (!this.min) this.onResize?.(); });
    this.observer.observe(this.body);
    this.layout();
  }

  layout() {
    const r = this.rect, W = workspace.clientWidth, H = workspace.clientHeight;
    if (W && H) { // keep the title bar reachable when the browser shrinks
      r.x = Math.max(80 - r.w, Math.min(r.x, W - 80));
      r.y = Math.max(0, Math.min(r.y, H - 36));
    }
    Object.assign(this.el.style, { left: `${r.x}px`, top: `${r.y}px`, width: `${r.w}px`, height: `${r.h}px` });
    this.el.dataset.snap = this.snap ?? "";
    this.el.classList.toggle("minimized", this.min);
  }

  setTitle(t) {
    this.titleEl.textContent = t;
    this.el.setAttribute("aria-label", t);
    dispatchEvent(new Event("windows"));
  }

  raise() {
    if (focused() === this) return;
    windows.splice(windows.indexOf(this), 1);
    windows.push(this);
    this.min = false;
    this.layout();
    changed();
  }

  focus() {
    if (this.min) { this.min = false; this.layout(); changed(); }
    this.raise();
    if (this.onFocus) this.onFocus(); else this.el.focus({ preventScroll: true });
  }

  minimize() {
    this.min = true;
    this.layout();
    changed();
    focused()?.focus();
  }

  setSnap(snap) {
    this.snap = snap;
    this.layout();
    save();
  }

  async close() {
    if (this.beforeClose && !(await this.beforeClose())) return;
    this.destroy();
  }

  destroy() {
    if (!windows.includes(this)) return;
    this.observer.disconnect();
    windows.splice(windows.indexOf(this), 1);
    this.el.remove();
    this.onClose?.();
    changed();
    focused()?.focus();
  }

  track(e, onmove, onend) {
    const target = e.currentTarget;
    target.setPointerCapture(e.pointerId);
    workspace.classList.add("dragging");
    const stop = () => {
      target.removeEventListener("pointermove", onmove);
      target.removeEventListener("pointerup", stop);
      target.removeEventListener("pointercancel", stop);
      workspace.classList.remove("dragging");
      onend?.();
      this.layout();
      save();
    };
    target.addEventListener("pointermove", onmove);
    target.addEventListener("pointerup", stop);
    target.addEventListener("pointercancel", stop);
  }

  move(e) {
    if (e.button !== 0 || e.target.closest("button")) return;
    const area = workspace.getBoundingClientRect();
    const start = { x: e.clientX, y: e.clientY };
    let grab = { x: e.clientX - area.left - this.rect.x, y: e.clientY - area.top - this.rect.y };
    let zone = null, moved = false;
    this.track(e, (ev) => {
      if (!moved && Math.hypot(ev.clientX - start.x, ev.clientY - start.y) < 5) return;
      moved = true;
      const x = ev.clientX - area.left, y = ev.clientY - area.top;
      if (this.snap) { // pull a snapped window loose, keeping the pointer on its title bar
        grab = { x: this.rect.w * (x / area.width), y: 16 };
        this.snap = null;
      }
      this.rect.x = x - grab.x;
      this.rect.y = y - grab.y;
      this.layout();
      zone = y < 4 ? "max" : x < 12 ? "left" : x > area.width - 12 ? "right" : null;
      hint.hidden = !zone;
      hint.dataset.snap = zone ?? "";
    }, () => {
      hint.hidden = true;
      if (zone) this.snap = zone;
    });
  }

  resize(e, edge) {
    if (e.button !== 0) return;
    e.preventDefault();
    const from = { ...this.rect }, sx = e.clientX, sy = e.clientY, minW = 300, minH = 180;
    this.track(e, (ev) => {
      const dx = ev.clientX - sx, dy = ev.clientY - sy, r = this.rect;
      if (edge.includes("e")) r.w = Math.max(minW, from.w + dx);
      if (edge.includes("s")) r.h = Math.max(minH, from.h + dy);
      if (edge.includes("w")) { r.w = Math.max(minW, from.w - dx); r.x = from.x + from.w - r.w; }
      if (edge.includes("n")) { r.h = Math.max(minH, Math.min(from.h - dy, from.y + from.h)); r.y = from.y + from.h - r.h; }
      this.layout();
    });
  }
}

addEventListener("resize", () => windows.forEach((w) => w.layout()));
