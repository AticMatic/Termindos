import { api, ask, basename, bytes, dirname, download, glyph, h, icon, iconButton, join, menu, prefs, rawURL, report, setPref, toast, when } from "./ui.js";
import { launch, save } from "./wm.js";

export const TRASH = "trash:";
const MEDIA = /\.(png|jpe?g|gif|webp|avif|svg|bmp|ico|mp4|webm|mov|mp3|wav|ogg|m4a|flac)$/i;
const PICTURE = /\.(png|jpe?g|gif|webp|avif|svg|bmp|ico)$/i;
const ARCHIVE = /\.(zip|gz|tgz|xz|bz2|zst|7z|rar|tar|deb|iso|bin|so|o|pdf|docx?|xlsx?)$/i;

let clipboard = null; // { op: "copy" | "move", paths }
const changedDir = new EventTarget(); // lets every Files window showing a folder refresh
const touch = (...dirs) => changedDir.dispatchEvent(new CustomEvent("change", { detail: dirs }));

export function openPath(path) {
  if (MEDIA.test(path)) launch("viewer", { path });
  else if (ARCHIVE.test(path)) download(path);
  else launch("editor", { path });
}

/** "notes.txt" -> "notes 2.txt" until the name is free. */
export function freeName(name, taken) {
  if (!taken.has(name)) return name;
  const dot = name.lastIndexOf(".");
  const [stem, ext] = dot > 0 ? [name.slice(0, dot), name.slice(dot)] : [name, ""];
  let i = 2;
  while (taken.has(`${stem} ${i}${ext}`)) i++;
  return `${stem} ${i}${ext}`;
}

const badName = (n) => !n || n === "." || n === ".." || n.includes("/");

function put(url, file, onprogress) {
  return new Promise((resolve, reject) => { // XHR because fetch cannot report upload progress
    const x = new XMLHttpRequest();
    x.open("PUT", url);
    x.upload.onprogress = (e) => onprogress(e.loaded);
    x.onerror = () => reject(new Error(`Upload of ${file.name} was interrupted`));
    x.onload = () => {
      if (x.status < 300) return resolve();
      if (x.status === 401) dispatchEvent(new Event("signed-out"));
      let message = `Upload failed (${x.status})`;
      try { message = JSON.parse(x.responseText).error; } catch { /* keep the generic message */ }
      reject(Object.assign(new Error(message), { status: x.status }));
    };
    x.send(file);
  });
}

export function openFiles(win, args, home) {
  args.path ??= home;
  let entries = [], shown = [], anchor = 0, loadId = 0;
  const selected = new Set();
  const back = [], forward = [];

  const crumbs = h("div", { class: "crumbs" });
  const pane = h("div", { class: "files", role: "listbox", "aria-multiselectable": "true", "aria-label": "Files", tabindex: "0" });
  const status = h("div", { class: "statusbar", role: "status" });
  const picker = h("input", { type: "file", multiple: true, hidden: true, onchange: () => { upload([...picker.files]); picker.value = ""; } });
  const backBtn = iconButton("back", "Back", () => step(back, forward));
  const fwdBtn = iconButton("forward", "Forward", () => step(forward, back));
  const upBtn = iconButton("up", "Parent folder", () => go(dirname(args.path)));
  const viewBtn = iconButton("list", "Switch between grid and list", () => setPref("fileView", prefs.fileView === "grid" ? "list" : "grid"));
  const addBtn = iconButton("plus", "New", (e) => { const r = e.currentTarget.getBoundingClientRect(); menu(r.left, r.bottom + 4, newItems()); });
  const places = h("nav", { class: "places", "aria-label": "Places" });
  let found = { folders: [], drives: [] };
  function drawPlaces() {
    const place = (path, label, g, extra) => h("button", { type: "button", data: { path }, title: path === TRASH ? label : path, onclick: () => go(path),
      oncontextmenu: (e) => { e.preventDefault(); e.stopPropagation(); if (path !== TRASH) menu(e.clientX, e.clientY, folderItems(path)); } },
    glyph(g), h("span", { class: "label" }, label, extra && h("small", {}, extra)));
    const room = (d) => d?.total ? `${bytes(d.free)} free` : null;
    const section = (title, items) => items.length ? [h("h3", {}, title), ...items] : [];
    places.replaceChildren(place(home, "Home", "home"), place("/", "Computer", "disk", room(found.drives.find((d) => d.path === "/"))), place(TRASH, "Trash", "trash"),
      ...section("Pinned", prefs.pins.map((p) => place(p, basename(p), "pin"))),
      ...section("Drives", found.drives.filter((d) => d.path !== "/").map((d) => place(d.path, d.name, "disk", room(d)))),
      ...section("Folders", found.folders.map((p) => place(p, p, "folder"))));
    markPlace();
  }
  const markPlace = () => { for (const b of places.children) b.classList.toggle("current", b.dataset.path === args.path); };
  const loadPlaces = () => api("GET", "/api/places").then((p) => { found = p; drawPlaces(); }, () => {}); // the fixed places still work
  const folderItems = (path) => [
    { label: "Open terminal here", run: () => launch("terminal", { cwd: path }) },
    { label: "Open in Git", run: () => launch("git", { path }) },
    prefs.pins.includes(path) ? { label: "Unpin from sidebar", run: () => setPref("pins", prefs.pins.filter((p) => p !== path)) }
      : { label: "Pin to sidebar", run: () => setPref("pins", [...prefs.pins, path]) },
  ];

  win.body.classList.add("files-body");
  win.body.append(h("div", { class: "toolbar" }, backBtn, fwdBtn, upBtn, crumbs, addBtn, viewBtn), places, pane, status, picker);

  const inTrash = () => args.path === TRASH;
  const full = (name) => join(args.path, name);
  const chosen = () => shown.filter((e) => selected.has(e.name));

  function go(path) {
    if (path === args.path) return refresh();
    back.push(args.path);
    forward.length = 0;
    show(path);
  }
  function step(from, to) {
    if (!from.length) return;
    to.push(args.path);
    show(from.pop());
  }
  function show(path) {
    args.path = path;
    selected.clear();
    anchor = 0;
    save();
    return refresh();
  }

  async function refresh() {
    const id = ++loadId, path = args.path;
    win.setTitle(inTrash() ? "Trash" : path === home ? "Home" : basename(path));
    drawChrome();
    try {
      const list = await api("GET", inTrash() ? "/api/fs/trash" : `/api/fs/list?path=${encodeURIComponent(path)}`);
      if (id !== loadId) return; // the user has moved on
      entries = list.sort((a, b) => b.dir - a.dir || a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: "base" }));
      draw();
    } catch (err) {
      if (id !== loadId) return;
      entries = shown = [];
      pane.replaceChildren(h("p", { class: "empty" }, err.message));
      status.textContent = "";
    }
  }

  function drawChrome() {
    backBtn.disabled = !back.length;
    fwdBtn.disabled = !forward.length;
    upBtn.disabled = inTrash() || args.path === "/";
    addBtn.disabled = inTrash();
    const parts = inTrash() ? [] : args.path.split("/").filter(Boolean);
    crumbs.replaceChildren(h("button", { type: "button", onclick: () => go(inTrash() ? TRASH : "/") }, inTrash() ? "Trash" : "/"),
      ...parts.map((p, i) => h("button", { type: "button", onclick: () => go("/" + parts.slice(0, i + 1).join("/")) }, p)));
    crumbs.scrollLeft = crumbs.scrollWidth;
    markPlace();
  }

  function draw() {
    pane.dataset.view = prefs.fileView;
    shown = entries.filter((e) => prefs.showHidden || inTrash() || !e.name.startsWith("."));
    for (const name of selected) if (!shown.some((e) => e.name === name)) selected.delete(name);
    pane.replaceChildren(...shown.map((e, i) => {
      const art = e.dir ? icon("folder") : icon(PICTURE.test(e.name) ? "image" : "file");
      return h("div", { class: e.link ? "item link" : "item", role: "option", id: `${win.uid}-${i}`, data: { i }, title: e.from ? `From ${e.from}` : e.name },
        art, h("span", { class: "name" }, e.name), h("span", { class: "size" }, e.dir ? "" : bytes(e.size)), h("span", { class: "date" }, when(e.mtime)), h("span", { class: "mode" }, e.mode));
    }));
    if (!shown.length) pane.append(h("p", { class: "empty" }, inTrash() ? "Trash is empty" : "This folder is empty. Drop files here to upload them."));
    mark();
  }

  function mark() {
    for (const el of pane.querySelectorAll(".item")) el.setAttribute("aria-selected", selected.has(shown[el.dataset.i].name));
    const cur = pane.querySelector(`[data-i="${anchor}"]`);
    if (cur && selected.size) pane.setAttribute("aria-activedescendant", cur.id); else pane.removeAttribute("aria-activedescendant");
    const sel = chosen(), size = sel.reduce((n, e) => n + (e.dir ? 0 : e.size), 0);
    status.textContent = sel.length ? `${sel.length} of ${shown.length} selected${size ? `, ${bytes(size)}` : ""}` : `${shown.length} item${shown.length === 1 ? "" : "s"}`;
  }

  function select(i, e) {
    if (e?.shiftKey) {
      selected.clear();
      for (let k = Math.min(anchor, i); k <= Math.max(anchor, i); k++) selected.add(shown[k].name);
    } else {
      const name = shown[i].name;
      if (e?.ctrlKey || e?.metaKey) selected.has(name) ? selected.delete(name) : selected.add(name);
      else { selected.clear(); selected.add(name); }
      anchor = i;
    }
    mark();
  }

  function open(e) {
    if (inTrash()) return toast("Restore this item to open it.");
    if (e.dir) go(full(e.name)); else openPath(full(e.name));
  }

  /** Runs one operation per item, reports the first failure, and refreshes either way. */
  async function each(items, fn, ...dirs) {
    try { for (const it of items) await fn(it); } catch (err) { report(err); }
    touch(args.path, ...dirs);
  }

  async function create(kind) {
    const taken = new Set(entries.map((e) => e.name));
    const { button, value } = await ask({ title: kind === "dir" ? "New folder" : "New file", input: freeName(kind === "dir" ? "New folder" : "untitled.txt", taken), buttons: [["ok", "Create"]] });
    if (!button) return;
    if (badName(value)) return toast("Names can’t be empty or contain “/”.", { error: true });
    await each([value], async (name) => {
      if (kind === "dir") await api("POST", "/api/fs/mkdir", { path: full(name) });
      else await put(rawURL(full(name), "&new=1"), new Blob([]), () => {});
    });
    selected.clear();
    selected.add(value);
  }

  async function rename(e) {
    const { button, value } = await ask({ title: "Rename", input: e.name, buttons: [["ok", "Rename"]] });
    if (!button || value === e.name) return;
    if (badName(value)) return toast("Names can’t be empty or contain “/”.", { error: true });
    await each([e], () => api("POST", "/api/fs/move", { from: full(e.name), to: full(value) }));
  }

  async function paste() {
    if (!clipboard || inTrash()) return;
    const { op, paths } = clipboard, dest = args.path;
    if (op === "move") clipboard = null;
    const taken = new Set(entries.map((e) => e.name));
    await each(paths, async (from) => {
      if (op === "move" && dirname(from) === dest) return;
      const name = freeName(basename(from), taken);
      taken.add(name);
      await api("POST", `/api/fs/${op}`, { from, to: join(dest, name) });
    }, ...paths.map(dirname));
  }

  async function upload(list) {
    if (inTrash() || !list.length) return;
    const dest = args.path, note = toast("Uploading…", { sticky: true });
    try {
      for (const [i, file] of list.entries()) {
        const progress = (n) => note.update(`Uploading ${file.name} (${i + 1} of ${list.length}), ${file.size ? Math.floor((n / file.size) * 100) : 100}%`);
        const target = join(dest, file.name);
        try {
          await put(rawURL(target, "&new=1"), file, progress);
        } catch (err) {
          if (err.status !== 409) throw err;
          const { button } = await ask({ title: `Replace “${file.name}”?`, text: "A file with this name is already here. Its contents will be lost.", danger: true, buttons: [["ok", "Replace"]] });
          if (button) await put(rawURL(target), file, progress);
        }
      }
    } catch (err) { report(err); }
    note.close();
    touch(dest);
  }

  async function remove() {
    const items = chosen();
    if (!items.length) return;
    if (!inTrash()) return each(items, (e) => api("POST", "/api/fs/trash", { path: full(e.name) }), TRASH);
    return destroy(items);
  }
  async function destroy(items) {
    const what = items.length === 1 ? `“${items[0].name}”` : `${items.length} items`;
    const { button } = await ask({ title: `Delete ${what} forever?`, text: "This can’t be undone.", danger: true, buttons: [["ok", "Delete forever"]] });
    if (button) await each(items, (e) => api("POST", "/api/fs/empty", { name: e.name }));
  }

  const newItems = () => [
    { label: "New folder", run: () => create("dir") },
    { label: "New file", run: () => create("file") },
    { label: "Upload files…", run: () => picker.click() },
  ];

  function contextItems() {
    const sel = chosen(), one = sel.length === 1 ? sel[0] : null;
    if (inTrash()) return sel.length ? [
      { label: "Restore", run: () => each(sel, (e) => api("POST", "/api/fs/restore", { name: e.name }), ...sel.map((e) => dirname(e.from ?? "/"))) },
      { label: "Delete forever…", danger: true, run: () => destroy(sel) },
    ] : [{ label: "Empty Trash…", danger: true, disabled: !entries.length, run: () => destroy(entries) }];
    if (!sel.length) return [...newItems(), null,
      { label: "Paste", disabled: !clipboard, run: paste },
      ...folderItems(args.path), null,
      { label: prefs.showHidden ? "Hide hidden files" : "Show hidden files", run: () => setPref("showHidden", !prefs.showHidden) },
      { label: "Refresh", run: refresh }];
    const paths = sel.map((e) => full(e.name));
    return [
      one && { label: "Open", run: () => open(one) },
      one && !one.dir && { label: "Open in Editor", run: () => launch("editor", { path: paths[0] }) },
      ...(one?.dir ? folderItems(paths[0]) : []),
      one && !one.dir && { label: "Download", run: () => download(paths[0]) },
      one ? null : false,
      { label: "Cut", run: () => { clipboard = { op: "move", paths }; } },
      { label: "Copy", run: () => { clipboard = { op: "copy", paths }; } },
      one && { label: "Rename…", run: () => rename(one) }, null,
      { label: "Move to Trash", danger: true, run: remove },
    ].filter((x) => x === null || x);
  }

  const itemOf = (e) => { const el = e.target.closest(".item"); return el ? Number(el.dataset.i) : -1; };
  pane.addEventListener("click", (e) => {
    const i = itemOf(e);
    if (i >= 0) select(i, e); else { selected.clear(); mark(); }
  });
  let lastTouch = "mouse";
  pane.addEventListener("pointerdown", (e) => { lastTouch = e.pointerType; });
  pane.addEventListener("click", (e) => { const i = itemOf(e); if (i >= 0 && lastTouch === "touch") open(shown[i]); });
  pane.addEventListener("dblclick", (e) => { const i = itemOf(e); if (i >= 0 && lastTouch !== "touch") open(shown[i]); });
  pane.addEventListener("contextmenu", (e) => {
    e.preventDefault();
    e.stopPropagation();
    const i = itemOf(e);
    if (i < 0) { selected.clear(); mark(); } else if (!selected.has(shown[i].name)) select(i);
    menu(e.clientX, e.clientY, contextItems());
  });
  pane.addEventListener("keydown", (e) => {
    const mod = e.ctrlKey || e.metaKey, key = e.key;
    if (e.altKey) return;
    const cols = prefs.fileView === "grid" ? getComputedStyle(pane).gridTemplateColumns.split(" ").length : 1;
    const delta = { ArrowDown: cols, ArrowUp: -cols, ArrowRight: 1, ArrowLeft: -1 }[key];
    const sel = chosen();
    if (delta && shown.length) {
      const i = selected.size ? Math.max(0, Math.min(shown.length - 1, anchor + delta)) : 0;
      select(i);
      pane.querySelector(`[data-i="${i}"]`).scrollIntoView({ block: "nearest" });
    } else if (key === "Enter" && sel.length === 1) open(sel[0]);
    else if (key === "Backspace" && !e.metaKey && !upBtn.disabled) go(dirname(args.path));
    else if (key === "Delete" || (key === "Backspace" && e.metaKey)) remove();
    else if (key === "F2" && sel.length === 1 && !inTrash()) rename(sel[0]);
    else if (mod && key === "a") { shown.forEach((x) => selected.add(x.name)); mark(); }
    else if (mod && (key === "c" || key === "x") && sel.length && !inTrash()) clipboard = { op: key === "c" ? "copy" : "move", paths: sel.map((x) => full(x.name)) };
    else if (mod && key === "v") paste();
    else if (key === "ContextMenu" || (key === "F10" && e.shiftKey)) {
      const r = (pane.querySelector('[aria-selected="true"]') ?? pane).getBoundingClientRect();
      menu(r.left + 20, r.top + 20, contextItems());
    } else return;
    e.preventDefault();
  });

  pane.addEventListener("dragover", (e) => {
    if (!e.dataTransfer.types.includes("Files") || inTrash()) return;
    e.preventDefault();
    pane.classList.add("drop");
  });
  pane.addEventListener("dragleave", () => pane.classList.remove("drop"));
  pane.addEventListener("drop", (e) => {
    e.preventDefault();
    pane.classList.remove("drop");
    const items = [...e.dataTransfer.items].filter((i) => i.kind === "file");
    if (items.some((i) => i.webkitGetAsEntry?.()?.isDirectory)) toast("Folders can’t be uploaded. Zip them first.", { error: true });
    upload(items.filter((i) => !i.webkitGetAsEntry?.()?.isDirectory).map((i) => i.getAsFile()).filter(Boolean));
  });

  const onChange = (e) => { if (e.detail.includes(args.path)) refresh(); };
  const onPrefs = () => { draw(); drawPlaces(); };
  changedDir.addEventListener("change", onChange);
  addEventListener("prefs", onPrefs);
  addEventListener("signed-in", refresh);
  drawPlaces();
  loadPlaces();
  win.onClose = () => {
    changedDir.removeEventListener("change", onChange);
    removeEventListener("prefs", onPrefs);
    removeEventListener("signed-in", refresh);
  };
  win.onFocus = () => pane.focus({ preventScroll: true });
  if (!win.min) win.onFocus();
  return refresh();
}
