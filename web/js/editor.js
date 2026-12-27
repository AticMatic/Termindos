import { api, ApiError, ask, basename, download, h, rawURL, report, toast, toError } from "./ui.js";

const LIMIT = 5 << 20;
const dirtyEditors = new Set();
addEventListener("beforeunload", (e) => { if (dirtyEditors.size) e.preventDefault(); });

export async function openEditor(win, args) {
  const gutter = h("pre", { class: "gutter", "aria-hidden": "true" });
  const area = h("textarea", { class: "code", wrap: "off", spellcheck: "false", autocapitalize: "off", autocomplete: "off", "aria-label": "File contents" });
  const pos = h("span"), info = h("span");
  const saveBtn = h("button", { type: "button", class: "primary", onclick: () => save() }, "Save");
  win.body.classList.add("editor-body");
  win.body.append(h("div", { class: "toolbar" }, h("span", { class: "path" }, args.path), saveBtn),
    h("div", { class: "code-wrap" }, gutter, area), h("div", { class: "statusbar" }, pos, info));

  let mtime = "", saved = "", crlf = false, lines = 0, saving = null;

  async function fetchText() {
    let res;
    try { res = await fetch(rawURL(args.path)); } catch { throw new ApiError(0, "Can’t reach your server"); }
    if (!res.ok) throw await toError(res);
    if (Number(res.headers.get("Content-Length")) > LIMIT) {
      res.body.cancel();
      throw new Error("too-big");
    }
    const text = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(await res.arrayBuffer());
    if (text.includes("\0")) throw new TypeError("binary");
    return { text, mtime: res.headers.get("X-Mtime") };
  }

  async function read() {
    const f = await fetchText();
    // A textarea turns every line ending into \n, so remember what to write back.
    crlf = f.text.includes("\r\n");
    area.readOnly = /\r(?!\n)/.test(f.text) || (crlf && /(^|[^\r])\n/.test(f.text));
    area.value = f.text;
    saved = area.value;
    mtime = f.mtime;
    info.textContent = `UTF-8 ${crlf ? "CRLF" : "LF"}${area.readOnly ? ", read-only: mixed line endings" : ""}`;
    update();
  }

  function update() {
    const n = area.value.split("\n").length;
    if (n !== lines) {
      lines = n;
      gutter.textContent = Array.from({ length: n }, (_, i) => i + 1).join("\n") + "\n\n";
      gutter.scrollTop = area.scrollTop;
    }
    const dirty = area.value !== saved;
    dirty ? dirtyEditors.add(win) : dirtyEditors.delete(win);
    saveBtn.disabled = !dirty;
    win.setTitle(`${dirty ? "• " : ""}${basename(args.path)}`);
    cursor();
  }
  function cursor() {
    const before = area.value.slice(0, area.selectionStart);
    pos.textContent = `Line ${before.split("\n").length}, column ${before.length - before.lastIndexOf("\n")}`;
  }

  /** Resolves to true once the text on screen is on disk. */
  const save = () => (saving ??= write().finally(() => { saving = null; }));

  async function write(force = false) {
    if (area.readOnly) return true;
    const text = area.value;
    try {
      const res = await fetch(rawURL(args.path, force ? "" : `&mtime=${mtime}`), { method: "PUT", body: crlf ? text.replaceAll("\n", "\r\n") : text });
      if (!res.ok) throw await toError(res);
      mtime = String((await res.json()).mtime);
      saved = text;
      update();
      return area.value === saved;
    } catch (err) {
      if (err.status === 409) {
        const { button } = await ask({
          title: "This file changed on disk", danger: true, text: "Something else saved it after you opened it. Overwriting loses that version; reloading loses yours.",
          buttons: [["reload", "Reload"], ["force", "Overwrite"]],
        });
        if (button === "force") return write(true);
        if (button === "reload") await read().catch(report);
      } else if (err.status === 403) {
        toast("You don’t have permission to save this file. Use sudo in a terminal.", { error: true });
      } else {
        report(err instanceof TypeError ? new Error("Can’t reach your server. Your text is still here.") : err);
      }
      return false;
    }
  }

  area.addEventListener("input", update);
  area.addEventListener("scroll", () => { gutter.scrollTop = area.scrollTop; });
  area.addEventListener("keyup", cursor);
  area.addEventListener("click", cursor);
  win.el.addEventListener("keydown", (e) => {
    if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === "s") { e.preventDefault(); save(); }
  });
  let escaped = false; // Escape then Tab leaves the editor, so keyboard users are not trapped
  area.addEventListener("keydown", (e) => {
    if (e.key === "Tab" && !escaped && !e.shiftKey && !e.ctrlKey && !area.readOnly) {
      e.preventDefault();
      document.execCommand("insertText", false, "\t"); // keeps the undo history, unlike setting value
    }
    escaped = e.key === "Escape";
  });

  win.beforeClose = async () => {
    if (area.value === saved) return true;
    const { button } = await ask({ title: `Save changes to “${basename(args.path)}”?`, buttons: [["discard", "Don’t save"], ["save", "Save"]] });
    return button === "discard" || (button === "save" && (await save()));
  };
  win.onClose = () => dirtyEditors.delete(win);
  win.onFocus = () => area.focus({ preventScroll: true });

  try {
    await read();
  } catch (err) {
    if (err.message !== "too-big" && !(err instanceof TypeError)) throw err;
    win.destroy();
    const { button } = await ask({ title: `“${basename(args.path)}” can’t be edited here`, text: err.message === "too-big" ? "It is larger than 5 MB." : "It isn’t a UTF-8 text file.", buttons: [["ok", "Download"]] });
    if (button) download(args.path);
    return;
  }
  area.setSelectionRange(0, 0);
  cursor();
  if (!win.min) win.onFocus();
}
