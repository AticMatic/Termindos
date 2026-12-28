import { api, h, glyph, icon, menu, prefs, report, setPref, toast, ApiError, basename, rawURL } from "./ui.js";
import { apps, focused, launch, restore, windows } from "./wm.js";
import { openTerminal } from "./terminal.js";
import { openFiles, TRASH } from "./files.js";
import { openEditor } from "./editor.js";
import { openGit } from "./git.js";
import { openGitHub } from "./github.js";
import { findPanels, links, openLink } from "./links.js";
import { openStore } from "./store.js";
import { userMenu } from "./user.js";
import { openMonitor } from "./monitor.js";
import { openProjects } from "./projects.js";
import { openServices } from "./services.js";
import { openTasks } from "./tasks.js";
import { openLogs } from "./logs.js";
import { noticeUpdate } from "./update.js";
import { openSettings, WALLPAPERS } from "./settings.js";

const $ = (id) => document.getElementById(id);
const root = document.documentElement;
let me = null, started = false;

function openViewer(win, { path }) {
  win.setTitle(basename(path));
  win.body.classList.add("viewer-body");
  const src = rawURL(path);
  const onerror = () => win.body.replaceChildren(h("p", { class: "empty" }, "This file can’t be shown."));
  win.body.append(/\.(mp4|webm|mov)$/i.test(path) ? h("video", { src, controls: true, onerror })
    : /\.(mp3|wav|ogg|m4a|flac)$/i.test(path) ? h("audio", { src, controls: true, onerror })
    : h("img", { src, alt: basename(path), onerror }));
}

Object.assign(apps, {
  files: { name: "Files", icon: "files", w: 860, h: 540, pinned: true, open: (w, a) => openFiles(w, a, me.home) },
  terminal: { name: "Terminal", icon: "terminal", w: 780, h: 480, pinned: true, open: openTerminal },
  projects: { name: "Projects", icon: "projects", w: 1020, h: 640, pinned: true, single: true, open: (w, a) => openProjects(w, a, me) },
  git: { name: "Git", icon: "git", w: 980, h: 620, pinned: true, open: (w, a) => openGit(w, a, me.home) },
  github: { name: "GitHub", icon: "github", w: 980, h: 620, pinned: true, open: (w, a) => openGitHub(w, a, me.home) },
  services: { name: "Services", icon: "services", w: 900, h: 600, pinned: true, single: true, open: openServices },
  tasks: { name: "Scheduled Tasks", icon: "tasks", w: 860, h: 560, pinned: true, open: (w, a) => openTasks(w, a, me) },
  store: { name: "Store", icon: "store", w: 900, h: 600, pinned: true, single: true, open: (w, a) => openStore(w, a, me) },
  editor: { name: "Editor", icon: "editor", w: 820, h: 560, open: openEditor },
  monitor: { name: "System Monitor", icon: "monitor", w: 820, h: 600, pinned: true, single: true, open: openMonitor },
  settings: { name: "Settings", icon: "settings", w: 640, h: 600, pinned: true, single: true, open: (w) => openSettings(w, me, signOut) },
  logs: { name: "Logs", icon: "logs", w: 860, h: 520, open: openLogs },
  viewer: { name: "Viewer", icon: "image", w: 760, h: 560, open: openViewer },
});
const startable = Object.keys(apps).filter((id) => apps[id].pinned);

// --- appearance -----------------------------------------------------------

const darkQuery = matchMedia("(prefers-color-scheme: dark)");
function applyPrefs() {
  root.dataset.layout = prefs.layout === "taskbar" ? "taskbar" : "dock";
  root.dataset.theme = prefs.theme === "auto" ? (darkQuery.matches ? "dark" : "light") : prefs.theme;
  const wall = WALLPAPERS.some(([id]) => id === prefs.wallpaper) ? prefs.wallpaper : "dusk";
  $("wall").style.backgroundImage = `url("/wallpapers/${wall}.svg")`;
}
applyPrefs();
addEventListener("prefs", applyPrefs);
darkQuery.addEventListener("change", applyPrefs);

const time = new Intl.DateTimeFormat(undefined, { hour: "numeric", minute: "2-digit" });
const day = new Intl.DateTimeFormat(undefined, { weekday: "short", month: "short", day: "numeric" });
const longDay = new Intl.DateTimeFormat(undefined, { weekday: "long", month: "long", day: "numeric" });
function tick() {
  const now = new Date();
  $("clock").textContent = `${day.format(now)}  ${time.format(now)}`;
  $("lock-time").textContent = time.format(now);
  $("lock-date").textContent = longDay.format(now);
  setTimeout(tick, 60000 - (now % 60000) + 20);
}
tick();

// --- dock and launcher ----------------------------------------------------

function clickApp(id, button) {
  const mine = windows.filter((w) => w.app === id);
  if (!mine.length) return launch(id);
  if (mine.length > 1) {
    const r = button.getBoundingClientRect();
    return menu(r.left, r.top - 8 - 34 * mine.length, mine.map((w) => ({ label: w.titleEl.textContent, run: () => w.focus() })));
  }
  if (focused() === mine[0]) mine[0].minimize(); else mine[0].focus();
}

async function appMenu(id, x, y) {
  const mine = windows.filter((w) => w.app === id);
  const items = [];
  if (apps[id].pinned && !(apps[id].single && mine.length)) items.push({ label: apps[id].single ? "Open" : "New window", run: () => launch(id) });
  if (id === "terminal") {
    const here = new Set(mine.map((w) => w.args.id));
    const others = await api("GET", "/api/term").then((l) => l.filter((t) => !here.has(t.id)), () => []);
    if (others.length) items.push(null, ...others.map((t) => ({ label: `Reopen terminal from ${time.format(new Date(t.created))}${t.busy ? " (running)" : ""}`, run: () => launch("terminal", { id: t.id }) })));
  }
  if (mine.length) items.push(null, ...mine.map((w) => ({ label: w.titleEl.textContent, run: () => w.focus() })), null,
    { label: mine.length > 1 ? "Close all windows" : "Close window", run: async () => { for (const w of mine) await w.close(); } });
  if (items[0] === null) items.shift();
  menu(x, y, items);
}

function drawDock() {
  const extra = [...new Set(windows.map((w) => w.app))].filter((id) => !apps[id].pinned);
  const top = focused();
  $("dock").replaceChildren(
    h("button", { class: "dock-app start", type: "button", "aria-label": "All apps", title: "All apps", onclick: toggleLauncher }, glyph("apps")),
    ...[...startable, ...extra].map((id) => {
      const open = windows.some((w) => w.app === id);
      return h("button", { type: "button", class: `dock-app${open ? " open" : ""}${top?.app === id ? " active" : ""}`, "aria-label": apps[id].name, title: apps[id].name,
        onclick: (e) => clickApp(id, e.currentTarget),
        oncontextmenu: (e) => { e.preventDefault(); e.stopPropagation(); appMenu(id, e.clientX, e.clientY); } }, icon(apps[id].icon));
    }));
  $("active-app").textContent = top ? apps[top.app].name : "Desktop";
}
let dockQueued = false;
addEventListener("windows", () => { // a drag or title change can fire this many times a frame
  if (dockQueued) return;
  dockQueued = true;
  queueMicrotask(() => { dockQueued = false; drawDock(); });
});

let launcher = null;
function toggleLauncher() {
  if (launcher) return launcher.close();
  const list = h("div", { class: "launch-list" });
  const search = h("input", { type: "search", placeholder: "Search apps", "aria-label": "Search apps", oninput: () => draw() });
  const run = (fn) => { launcher.close(); fn(); };
  const draw = () => {
    const q = search.value.trim().toLowerCase();
    list.replaceChildren(...startable.filter((id) => apps[id].name.toLowerCase().includes(q)).map((id) =>
      h("button", { type: "button", onclick: () => run(() => launch(id)) }, icon(apps[id].icon), apps[id].name)),
      ...links().filter((l) => !l.hidden && l.name.toLowerCase().includes(q)).map((l) => h("button", { type: "button", onclick: () => run(() => openLink(l)) }, icon("link"), l.name)));
    if (!list.children.length) list.append(h("p", { class: "empty" }, "No matching app"));
  };
  launcher = h("dialog", { class: "launcher", "aria-label": "All apps" }, search, list,
    h("div", { class: "launch-foot" }, h("button", { type: "button", "aria-haspopup": "menu", onclick: (e) => { userMenu(e.currentTarget, () => signOut(false)); launcher.close(); } }, `${me.user}@${me.host}`), h("button", { type: "button", onclick: () => run(() => signOut(false)) }, glyph("lock"), "Lock")));
  search.addEventListener("keydown", (e) => { if (e.key === "Enter") list.querySelector("button")?.click(); });
  launcher.addEventListener("click", (e) => { if (e.target === launcher) launcher.close(); });
  launcher.addEventListener("close", () => { launcher.remove(); launcher = null; });
  document.body.append(launcher);
  draw();
  launcher.showModal();
}

// --- desktop --------------------------------------------------------------

function startDesktop() {
  started = true;
  $("host").textContent = `${me.user}@${me.host}`;
  $("desktop").hidden = false;
  const shortcut = (name, img, run) => h("button", { type: "button", ondblclick: run, onclick: (e) => { if (e.detail === 0 || e.pointerType === "touch") run(); } }, icon(img), h("span", {}, name));
  const drawShortcuts = () => $("shortcuts").replaceChildren(
    shortcut("Home", "folder", () => launch("files", { path: me.home })),
    shortcut("Computer", "disk", () => launch("files", { path: "/" })),
    shortcut("Trash", "trash", () => launch("files", { path: TRASH })),
    ...links().filter((l) => !l.hidden).map((l) => {
      const el = shortcut(l.name, "link", () => openLink(l));
      el.title = l.url;
      el.addEventListener("contextmenu", (e) => {
        e.preventDefault();
        menu(e.clientX, e.clientY, [{ label: "Open", run: () => openLink(l) }, { label: "Change name or address…", run: () => launch("settings") }]);
      });
      return el;
    }));
  drawShortcuts();
  addEventListener("prefs", drawShortcuts);
  findPanels();
  $("workspace").addEventListener("contextmenu", (e) => {
    if (e.target !== $("workspace") && e.target !== $("shortcuts")) return;
    e.preventDefault();
    menu(e.clientX, e.clientY, [
      { label: "New terminal", run: () => launch("terminal") },
      { label: "Open Files", run: () => launch("files") }, null,
      { label: "Next wallpaper", run: () => setPref("wallpaper", WALLPAPERS[(WALLPAPERS.findIndex(([id]) => id === prefs.wallpaper) + 1) % WALLPAPERS.length][0]) },
      { label: "Settings", run: () => launch("settings") },
    ]);
  });
  $("host").addEventListener("click", (e) => userMenu(e.currentTarget, () => signOut(false)));
  $("logo").addEventListener("click", (e) => {
    const r = e.currentTarget.getBoundingClientRect();
    menu(r.left, r.bottom + 4, [
      { label: "Settings", run: () => launch("settings") },
      { label: "Lock", run: () => signOut(false) },
    ]);
  });
  restore();
  drawDock();
  noticeUpdate();
  setInterval(noticeUpdate, 86400000);
}

addEventListener("keydown", (e) => {
  // AltGr reports Ctrl+Alt on Windows, and there it types characters.
  if (!e.ctrlKey || !e.altKey || e.getModifierState("AltGraph") || !$("lock").hidden || document.querySelector("dialog[open]")) return;
  const win = focused();
  const run = {
    KeyT: () => launch("terminal"),
    KeyW: () => win?.close(),
    KeyL: () => signOut(false),
    KeyM: () => win?.minimize(),
    Space: toggleLauncher,
    Backquote: () => windows.find((w) => !w.min)?.focus(),
    ArrowLeft: () => win?.setSnap("left"),
    ArrowRight: () => win?.setSnap("right"),
    ArrowUp: () => win?.setSnap("max"),
    ArrowDown: () => win?.setSnap(null),
  }[e.code];
  if (!run) return;
  e.preventDefault();
  e.stopPropagation();
  run();
}, true);

const linkState = () => { $("link-state").textContent = navigator.onLine ? "" : "Offline"; };
addEventListener("online", linkState);
addEventListener("offline", linkState);
linkState();

// --- sign in and lock -----------------------------------------------------

function showLock(view) {
  document.querySelectorAll("dialog[open]").forEach((d) => d.close());
  $("lock").hidden = false;
  $("desktop").inert = true;
  root.classList.add("locked");
  $("login").hidden = view !== "login";
  $("offline").hidden = view !== "offline";
  if (view === "login") $("password").focus();
}

async function enter() {
  try {
    me = await api("GET", "/api/me");
  } catch (err) {
    showLock(err instanceof ApiError && err.status === 401 ? "login" : "offline");
    return;
  }
  $("lock").hidden = true;
  $("desktop").inert = false;
  root.classList.remove("locked");
  if (started) {
    dispatchEvent(new Event("signed-in"));
    focused()?.focus();
  } else {
    startDesktop();
  }
}

async function signOut(everywhere) {
  try {
    await api("POST", `/api/logout${everywhere ? "?all=1" : ""}`);
    showLock("login");
  } catch (err) { report(err); } // still signed in, so do not pretend otherwise
}

addEventListener("signed-out", () => { if ($("lock").hidden) showLock("login"); });
$("retry").addEventListener("click", enter);
$("login").addEventListener("submit", async (e) => {
  e.preventDefault();
  const button = e.target.querySelector("button");
  button.disabled = true;
  $("login-error").textContent = "";
  try {
    await api("POST", "/api/login", { password: $("password").value, code: $("code").value });
    e.target.reset();
    await enter();
  } catch (err) {
    $("login-error").textContent = err.message;
    $("code").value = "";
    $("code").focus();
  }
  button.disabled = false;
});

enter();

// --- updates --------------------------------------------------------------

// This page keeps running the old build until it reloads. The first install also changes the controller, and is not an update.
const sw = navigator.serviceWorker;
let controlled = Boolean(sw?.controller), updateNote = null;
sw?.addEventListener("controllerchange", () => {
  if (controlled) {
    updateNote?.close();
    updateNote = toast("Termindos was updated.", { sticky: true, buttons: [["Reload", () => location.reload()], ["Later", () => updateNote.close()]] });
  }
  controlled = true;
});
sw?.register("/sw.js").then((reg) => {
  const look = () => reg.update().catch(() => {}); // an open page never looks for updates by itself
  addEventListener("focus", look);
  addEventListener("signed-in", look); // an update signs everyone out
}, () => {}); // the app works without it
