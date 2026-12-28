import { api, ask, bytes, duration, h, iconButton, menu, report, toast } from "./ui.js";
import { launch } from "./wm.js";
import { field } from "./clone.js";

const STATE = { running: ["Running", "A"], stopped: ["Stopped", ""], failed: ["Failed", "D"], starting: ["Changing", "M"] };
const MANAGER = { systemd: "", pm2: "PM2", supervisor: "Supervisor", docker: "Docker" };
const DONE = { start: "Started", stop: "Stopped", restart: "Restarted", enable: "Starts with the server from now on", disable: "No longer starts with the server" };
// Stopping these can lock people out of the server, or end this very desktop.
const VITAL = /^(ssh|sshd|termindos|systemd-|networking|NetworkManager|dbus|nginx|apache2|ufw)/;

const button = (label, onclick, title) => h("button", { type: "button", onclick, title }, label);
export const plural = (n, word) => `${n} ${word}${n === 1 ? "" : "s"}`;

/** Starts, stops or restarts a service, or types the sudo command if this desktop may not do it. */
export async function control(s, op) {
  if (op === "stop" || (op !== "start" && VITAL.test(s.name))) {
    const { button: ok } = await ask({ title: `${op[0].toUpperCase()}${op.slice(1)} ${s.name}?`, danger: true, buttons: [["ok", op[0].toUpperCase() + op.slice(1)]],
      text: VITAL.test(s.name) ? "Other things on this server depend on it. You could lose your websites, this desktop or your way in until it runs again." : "Whatever depends on it stops working until you start it again." });
    if (!ok) return false;
  }
  if (!s.direct) {
    launch("terminal", { run: s.kind === "systemd" ? `sudo systemctl ${op} ${s.id}` : `sudo ${s.kind}ctl ${op} ${s.id}`, enter: true });
    return false;
  }
  await api("POST", "/api/services", { kind: s.kind, id: s.id, user: s.user, op });
  toast(`${DONE[op]}: ${s.name}`);
  return true;
}

/** One service with its controls. "open" counts the connections on each port. */
export function serviceRow(s, ports, changed) {
  const [label, cls] = STATE[s.state];
  const run = (op) => async (e) => {
    const b = e?.currentTarget;
    if (b) b.disabled = true;
    try { if (await control(s, op)) await changed(); } catch (err) { report(err); }
    if (b) b.disabled = false;
  };
  const logs = () => launch("logs", s.logs.length ? { title: s.name, paths: s.logs } : { title: s.name, kind: s.kind, id: s.id });
  const more = (e) => {
    const r = e.currentTarget.getBoundingClientRect();
    menu(r.right - 200, r.bottom + 4, [
      s.state !== "stopped" && { label: "Stop…", danger: true, run: run("stop") },
      s.boot === "disabled" && { label: "Start with the server", run: run("enable") },
      s.boot === "enabled" && { label: "Don’t start with the server", run: run("disable") },
      s.dir && { label: "Open its folder", run: () => launch("files", { path: s.dir }) },
    ].filter(Boolean));
  };
  const hasMore = s.state !== "stopped" || s.boot === "enabled" || s.boot === "disabled" || s.dir;
  const open = ports.filter((p) => s.ports.includes(p.port));
  return h("div", { class: "hub-row" }, h("span", { class: `state c-${cls}` }, label),
    h("div", {}, h("strong", {}, s.name), s.about && s.about !== s.name && h("span", { class: "dim cut", title: s.about }, s.about),
      h("span", { class: "dim" }, [MANAGER[s.kind], s.user && `user ${s.user}`, s.state === "running" && s.memory && bytes(s.memory), s.since && `up ${duration((Date.now() - s.since) / 1000)}`,
        s.restarts > 0 && plural(s.restarts, "restart"), ...open.map((p) => `port ${p.port}, ${plural(p.open, "open connection")}`),
        s.state !== "running" && s.detail, s.boot === "disabled" && s.state === "running" && "won’t start with the server"].filter(Boolean).join(" · "))),
    h("div", { class: "row-actions" }, s.state === "stopped" || s.state === "failed" ? button("Start", run("start")) : button("Restart", run("restart")), button("Logs", logs),
      hasMore && iconButton("more", `More for ${s.name}`, more)));
}

/** Every route on which a website lets WebSockets through. */
export const socketsOf = (sites) => sites.flatMap((site) => site.proxies.filter((p) => p.socket).map((p) => ({ ...p, site })));

export function socketRow(p, ports, services) {
  const on = ports.find((x) => x.port === p.port);
  const program = services.find((s) => s.key === on?.service)?.name ?? on?.process;
  return h("div", { class: "hub-row" }, h("span", { class: `state c-${on ? "A" : "D"}` }, on ? "Ready" : "Down"),
    h("div", {}, h("strong", {}, `${p.site.tls ? "wss" : "ws"}://${p.site.name || "this server"}${p.path.startsWith("/") ? p.path : "/"}`),
      h("span", { class: "dim" }, on ? [`port ${p.port}`, program, plural(on.open, "open connection")].filter(Boolean).join(" · ") : `Nothing listens on port ${p.port}, so connections fail.`)),
    h("div", { class: "row-actions" }, button("Test…", () => testSocket(p, on))));
}

function testSocket(p, on) {
  const path = h("input", { type: "text", value: p.path.startsWith("/") ? p.path : "/", spellcheck: "false", autocapitalize: "off" });
  const result = h("p", { role: "status" });
  const test = h("button", { class: "primary" }, "Test");
  const dlg = h("dialog", { class: "ask", "aria-label": "Test a WebSocket", onclose: () => dlg.remove() }, h("form", { onsubmit: async (e) => {
    e.preventDefault();
    test.disabled = true;
    result.textContent = "Connecting…";
    try {
      const r = await api("POST", "/api/services/socket", { port: p.port, path: path.value.trim(), host: p.site.name });
      result.textContent = r.ok ? "It works. The program accepted a WebSocket connection." : `The program answered “${r.status} ${r.text}” instead of opening a WebSocket. It may use another path${r.status === 401 || r.status === 403 ? " or want a sign-in first" : ""}.`;
    } catch (err) { result.textContent = err.message; }
    test.disabled = false;
  } }, h("h2", {}, "Test a WebSocket"), h("p", {}, `Connects to port ${p.port} on this server${on ? "" : ", where nothing listens right now"}. Socket.IO uses the path /socket.io/?EIO=4&transport=websocket.`), field("Path", path), result,
    h("div", { class: "buttons" }, h("button", { type: "button", onclick: () => dlg.close() }, "Close"), test)));
  document.body.append(dlg);
  dlg.showModal();
  path.select();
}

const TABS = { apps: "Apps and web", ports: "WebSockets and ports", all: "Everything" };

export function openServices(win, args) {
  win.body.classList.add("hub-body");
  let data = null, tab = TABS[args.tab] ? args.tab : "apps", seq = 0;
  const search = h("input", { type: "search", placeholder: "Search services", "aria-label": "Search services", oninput: () => draw() });
  const tabs = h("div", { class: "tabs", role: "tablist" }, Object.entries(TABS).map(([id, label]) => h("button", { type: "button", role: "tab", data: { tab: id }, onclick: () => { tab = args.tab = id; draw(); } }, label)));
  const list = h("div", { class: "hub-items scroll" }, h("p", { class: "empty" }, "Looking at what runs on this server…"));
  win.body.append(h("div", { class: "toolbar" }, search, h("span", { class: "grow" }), iconButton("refresh", "Refresh", () => refresh())), tabs, list);

  function draw() {
    for (const b of tabs.children) b.setAttribute("aria-selected", b.dataset.tab === tab);
    if (!data) return;
    const q = search.value.trim().toLowerCase(), top = list.scrollTop;
    const match = (...text) => text.join(" ").toLowerCase().includes(q);
    let rows;
    if (tab === "ports") {
      const sockets = socketsOf(data.sites).filter((p) => match(p.site.name, p.path, p.port));
      const ports = data.ports.filter((p) => match(p.port, p.process, p.user, p.service));
      rows = [h("h3", {}, "WebSockets"), ...sockets.map((p) => socketRow(p, data.ports, data.services)),
        !sockets.length && h("p", { class: "dim note" }, "No website here passes WebSockets on. Programs that take them directly are listed below by port."),
        h("h3", {}, "Open ports"), ...ports.map(portRow),
        ports.some((p) => !p.pid) && h("p", { class: "dim note" }, "Some programs belong to other users, so this desktop can’t see their names.")].filter(Boolean);
    } else {
      const order = { failed: 0, starting: 1, running: 2, stopped: 3 };
      const shown = data.services.filter((s) => (tab === "all" || s.own) && match(s.name, s.about, s.user, s.kind)).sort((a, b) => order[a.state] - order[b.state] || a.name.localeCompare(b.name));
      rows = shown.map((s) => serviceRow(s, data.ports, refresh));
      if (!rows.length) rows = [h("p", { class: "empty" }, q ? "Nothing matches your search." : "No services found.")];
    }
    list.replaceChildren(...rows);
    list.scrollTop = top;
  }

  function portRow(p) {
    const s = data.services.find((x) => x.key === p.service);
    const site = data.sites.find((x) => x.proxies.some((y) => y.port === p.port));
    return h("div", { class: "hub-row" }, h("span", { class: "state" }, p.port), h("div", {}, h("strong", {}, s?.name || p.process || "Unknown program"),
      h("span", { class: "dim" }, [p.local ? "only from this server" : "reachable from outside unless a firewall blocks it", plural(p.open, "open connection"), `user ${p.user}`, site?.name && `serves ${site.name}`].filter(Boolean).join(" · "))));
  }

  async function refresh() {
    const id = ++seq;
    try {
      const next = await api("GET", "/api/services");
      if (id !== seq) return;
      data = next;
      draw();
    } catch (err) {
      if (id === seq && err.status !== 401) list.replaceChildren(h("p", { class: "empty" }, err.message));
    }
  }
  const timer = setInterval(() => { if (!document.hidden && !win.min && !document.querySelector(".menu, dialog[open]") && !list.contains(document.activeElement)) refresh(); }, 10000);
  addEventListener("signed-in", refresh);
  win.onClose = () => { clearInterval(timer); removeEventListener("signed-in", refresh); };
  draw();
  return refresh();
}
