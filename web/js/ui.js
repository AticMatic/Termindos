// Small DOM, dialog and API helpers shared by every app.

export function h(tag, props = {}, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (v == null || v === false) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "style") Object.assign(el.style, v);
    else if (k === "data") Object.assign(el.dataset, v);
    else el.setAttribute(k, v === true ? "" : v);
  }
  el.append(...children.flat().filter((c) => c != null && c !== false));
  return el;
}

const GLYPHS = {
  back: "M10 3 5 8l5 5", forward: "m6 3 5 5-5 5", up: "M8 13V3M4 7l4-4 4 4", refresh: "M13 8a5 5 0 1 1-1.5-3.5L13 6M13 2.5V6H9.500",
  grid: "M3 3h4v4H3zM9 3h4v4H9zM3 9h4v4H3zM9 9h4v4H9z", list: "M3 4h10M3 8h10M3 12h10", plus: "M8 3v10M3 8h10",
  upload: "M8 11V3M5 6l3-3 3 3M3 13h10", close: "m4.500 4.500 7 7M11.500 4.500l-7 7", min: "M4 8h8", max: "M4.500 4.500h7v7h-7z",
  apps: "M3.500 3.500h.01M8 3.500h.01M12.500 3.500h.01M3.500 8h.01M8 8h.01M12.500 8h.01M3.500 12.500h.01M8 12.500h.01M12.500 12.500h.01",
  home: "M3 7.500 8 3l5 4.500V13H3z", disk: "M3 4h10v8H3zM5 9.500h3", trash: "M3 5h10M6 5V3h4v2M4.500 5l.5 8h6l.5-8", folder: "M2.500 4h4l1.500 1.500h5.500V12.500h-11z",
  branch: "M5 6v4M5 6a1.500 1.500 0 1 0 0-3 1.500 1.500 0 0 0 0 3M5 13a1.500 1.500 0 1 0 0-3 1.500 1.500 0 0 0 0 3M11 6a1.500 1.500 0 1 0 0-3 1.500 1.500 0 0 0 0 3M11 6c0 3-6 1.500-6 4",
  undo: "M6 3 3 6l3 3M3 6h6.500a3.500 3.500 0 0 1 0 7H6", terminal: "m3.500 4.500 3.500 3.500-3.500 3.500M8.500 12h4", pin: "M6 2.500h4M6.500 2.500v4L4.500 9h7l-2-2.500v-4M8 9v4.500",
  more: "M3 8a.5.5 0 1 0 1 0 .5.5 0 1 0-1 0M7.500 8a.5.5 0 1 0 1 0 .5.5 0 1 0-1 0M12 8a.5.5 0 1 0 1 0 .5.5 0 1 0-1 0",
  lock: "M4 7.500h8V13H4zM5.500 7.500V5a2.500 2.500 0 0 1 5 0v2.500", gear: "M8 5.500a2.500 2.500 0 1 0 0 5 2.500 2.500 0 0 0 0-5M8 2v2M8 12v2M2 8h2M12 8h2M3.800 3.800l1.400 1.400M10.800 10.800l1.400 1.400M12.200 3.800l-1.400 1.400M5.200 10.800l-1.400 1.400",
};

export function glyph(name) {
  const NS = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(NS, "svg");
  svg.setAttribute("viewBox", "0 0 16 16");
  svg.setAttribute("aria-hidden", "true");
  svg.classList.add("glyph");
  const path = document.createElementNS(NS, "path");
  path.setAttribute("d", GLYPHS[name]);
  svg.append(path);
  return svg;
}

export const iconButton = (name, label, onclick) =>
  h("button", { class: "icon-btn", type: "button", "aria-label": label, title: label, onclick }, glyph(name));

export const icon = (name) => h("img", { src: `/icons/${name}.svg`, alt: "", draggable: "false" });

// --- server ---------------------------------------------------------------

export class ApiError extends Error {
  constructor(status, message) { super(message); this.status = status; }
}

export async function toError(res) {
  if (res.status === 401) dispatchEvent(new Event("signed-out"));
  const body = await res.json().catch(() => ({}));
  return new ApiError(res.status, body.error || `Server error ${res.status}`);
}

export async function api(method, path, body) {
  let res;
  try {
    res = await fetch(path, { method, body: body === undefined ? undefined : JSON.stringify(body) });
  } catch {
    throw new ApiError(0, "Can’t reach your server");
  }
  if (!res.ok) throw await toError(res);
  return res.status === 204 ? null : res.json();
}

export const rawURL = (path, extra = "") => `/api/fs/raw?path=${encodeURIComponent(path)}${extra}`;

export function download(path) {
  const a = h("a", { href: rawURL(path), download: basename(path) });
  document.body.append(a);
  a.click();
  a.remove();
}

// --- paths and formats ----------------------------------------------------

export const basename = (p) => p.slice(p.lastIndexOf("/") + 1) || "/";
export const dirname = (p) => p.slice(0, p.lastIndexOf("/")) || "/";
export const join = (dir, name) => (dir === "/" ? "/" : dir + "/") + name;

export function bytes(n) {
  if (n < 1000) return `${n} B`;
  let i = -1;
  do { n /= 1024; i++; } while (n >= 1000 && i < 4);
  return `${n < 10 ? n.toFixed(1) : Math.round(n)} ${["KB", "MB", "GB", "TB", "PB"][i]}`;
}

const dateFormat = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });
export const when = (ms) => dateFormat.format(ms);

export function duration(s) {
  const d = Math.floor(s / 86400), hr = Math.floor(s / 3600) % 24, m = Math.floor(s / 60) % 60;
  return d ? `${d} d ${hr} h` : hr ? `${hr} h ${m} min` : `${m} min`;
}

// --- preferences ----------------------------------------------------------

export const prefs = {
  layout: "dock", theme: "auto", wallpaper: "dusk", fontSize: 14, fileView: "grid", showHidden: false, pins: [], links: {},
  ...load("termindos.prefs", {}),
};

export function load(key, fallback) {
  try { return JSON.parse(localStorage.getItem(key)) ?? fallback; } catch { return fallback; }
}

export function setPref(key, value) {
  prefs[key] = value;
  localStorage.setItem("termindos.prefs", JSON.stringify(prefs));
  dispatchEvent(new Event("prefs"));
}

// --- toasts, dialogs, menus -----------------------------------------------

export function toast(text, { error = false, sticky = false, buttons = [] } = {}) {
  const label = h("span", {}, text);
  const el = h("div", { class: error ? "toast error" : "toast" }, label, ...buttons.map(([name, onclick]) => h("button", { type: "button", onclick }, name)));
  document.getElementById("toasts").append(el);
  const close = () => el.remove();
  if (!sticky) setTimeout(close, error ? 7000 : 3500);
  return { update: (t) => (label.textContent = t), close };
}

export const report = (err) => toast(err.message, { error: true });

/** Shows a modal and resolves to { button, value }; button is null when dismissed. */
export function ask({ title, text, input, buttons = [["ok", "OK"]], danger = false }) {
  return new Promise((resolve) => {
    const field = input === undefined ? null : h("input", { type: "text", "aria-label": title, value: input, autocomplete: "off", spellcheck: "false" });
    const primary = buttons.at(-1)[0];
    let settled = false;
    const finish = (button) => { // the dialog's own close event can arrive late, so do not wait for it
      if (settled) return;
      settled = true;
      resolve({ button, value: field?.value });
      dlg.close();
      dlg.remove();
    };
    const cancel = h("button", { type: "button", onclick: () => finish(null) }, "Cancel");
    const dlg = h("dialog", { class: "ask", "aria-label": title, onclose: () => finish(null) },
      h("form", { method: "dialog", onsubmit: (e) => { e.preventDefault(); finish(e.submitter?.value ?? primary); } },
        h("h2", {}, title), text && h("p", {}, text), field,
        h("div", { class: "buttons" }, cancel,
          buttons.map(([value, label]) => h("button", { value, class: value === primary ? (danger ? "primary danger" : "primary") : null }, label)))));
    document.body.append(dlg);
    dlg.showModal();
    if (field) {
      field.focus();
      const dot = input.lastIndexOf(".");
      field.setSelectionRange(0, dot > 0 ? dot : input.length);
    } else {
      (danger ? cancel : dlg.querySelector(".primary")).focus(); // a stray Enter must not destroy anything
    }
    // Enter must trigger the main action, not the first submit button in the row.
    field?.addEventListener("keydown", (e) => {
      if (e.key === "Enter") { e.preventDefault(); dlg.querySelector(".primary").click(); }
    });
  });
}

/** Explains how to give this desktop's user admin rights. passwd is last: pasted lines after it would become the password. */
export const adminHelp = (user) => ["To give this user admin rights, log in to the server over SSH as root and run:",
  h("code", { class: "commands" }, `usermod -aG sudo ${user}\nsystemctl restart termindos\npasswd ${user}`),
  `The last line sets the password sudo asks for; skip it if ${user} already has one. The restart closes open terminals.`];

let openMenu = null;

/** Opens a menu at x,y. Items are { label, run, disabled, danger }, { info } for plain text, or null for a divider. */
export function menu(x, y, items) {
  openMenu?.();
  const before = document.activeElement;
  const el = h("div", { class: "menu", role: "menu" }, items.map((it) => it === null ? h("hr") : it.info ? h("div", { class: "menu-info" }, it.info) :
    h("button", { role: "menuitem", type: "button", disabled: it.disabled, class: it.danger ? "danger" : null,
      onclick: () => { close(true); it.run(); } }, it.label)));
  const outside = (e) => { if (!el.contains(e.target)) close(false); };
  function close(refocus) {
    if (openMenu !== close) return;
    openMenu = null;
    el.remove();
    removeEventListener("pointerdown", outside, true);
    removeEventListener("blur", close);
    if (refocus) before?.focus?.();
  }
  el.addEventListener("keydown", (e) => {
    const all = [...el.querySelectorAll("button:enabled")];
    const i = all.indexOf(document.activeElement);
    if (e.key === "ArrowDown") all[(i + 1) % all.length].focus();
    else if (e.key === "ArrowUp") all.at(i <= 0 ? -1 : i - 1).focus();
    else if (e.key === "Escape") close(true);
    else if (e.key === "Tab") close(true);
    else return;
    e.preventDefault();
    e.stopPropagation();
  });
  el.addEventListener("contextmenu", (e) => e.preventDefault());
  document.body.append(el);
  const r = el.getBoundingClientRect();
  el.style.left = `${Math.max(4, Math.min(x, innerWidth - r.width - 4))}px`;
  el.style.top = `${Math.max(4, Math.min(y, innerHeight - r.height - 4))}px`;
  openMenu = close;
  addEventListener("pointerdown", outside, true);
  addEventListener("blur", close);
  el.querySelector("button:enabled")?.focus();
}
