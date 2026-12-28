import { api, h, iconButton } from "./ui.js";

/** Shows the end of a log: args are { title, paths } for files, or { title, kind, id } for a service. */
export function openLogs(win, args) {
  win.setTitle(`${args.title} (Logs)`);
  win.body.classList.add("logs-body");
  let text = "", seq = 0, timer = 0;
  const file = h("select", { "aria-label": "Log file", onchange: () => { text = ""; load(true); } }, (args.paths ?? []).map((p) => h("option", { value: p }, p)));
  const search = h("input", { type: "search", placeholder: "Show lines with…", "aria-label": "Show only lines with this text", oninput: () => draw() });
  const live = h("input", { type: "checkbox", checked: true });
  const out = h("pre", { class: "log", tabindex: "0", role: "log", "aria-live": "off", "aria-label": "Log" });
  win.body.append(h("div", { class: "toolbar" }, args.paths?.length > 1 && file, search, h("span", { class: "grow" }), h("label", { class: "check" }, live, "Live"), iconButton("refresh", "Refresh", () => load())), out);

  function draw(end) {
    const stay = !end && out.scrollHeight - out.scrollTop - out.clientHeight > 40 ? out.scrollTop : null;
    const q = search.value.toLowerCase();
    const shown = q ? text.split("\n").filter((l) => l.toLowerCase().includes(q)).join("\n") : text;
    if (out.textContent !== shown) out.textContent = shown || (q ? "No lines match." : "Nothing has been written yet.");
    out.scrollTop = stay ?? out.scrollHeight;
  }
  async function load(end) {
    const id = ++seq;
    const query = args.paths ? `path=${encodeURIComponent(file.value)}` : `kind=${args.kind}&id=${encodeURIComponent(args.id)}`;
    try {
      const next = (await api("GET", `/api/log?${query}`)).text;
      if (id !== seq) return;
      if (next !== text || end) { text = next; draw(end); }
    } catch (err) {
      if (id === seq && err.status !== 401 && err.status !== 0) { live.checked = false; text = ""; out.textContent = `This log can’t be shown: ${err.message}`; }
    }
  }
  const tick = async () => {
    if (live.checked && !document.hidden && !win.min) await load();
    if (out.isConnected) timer = setTimeout(tick, 3000);
  };
  win.onClose = () => clearTimeout(timer);
  timer = setTimeout(tick, 3000);
  return load(true);
}
