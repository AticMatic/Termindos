import { api, ask, h, iconButton, when } from "./ui.js";
import { launch, save } from "./wm.js";
import { webURL } from "./links.js";
import { serviceRow, socketRow, socketsOf } from "./services.js";
import { inWords } from "./tasks.js";

const SOON = 21 * 86400e3; // certificates normally renew a month ahead, so three weeks left means it failed

export function openProjects(win, args, me) {
  win.body.classList.add("git-body", "hub-body");
  let projects = [], locked = [], seq = 0;
  const search = h("input", { type: "search", placeholder: "Search projects", "aria-label": "Search projects", oninput: () => drawList() });
  const list = h("div", { class: "git-list" });
  const detail = h("div", { class: "hub-detail" });
  const button = (label, onclick, cls) => h("button", { type: "button", class: cls, onclick }, label);
  win.body.append(h("div", { class: "toolbar" }, search, h("span", { class: "grow" }), iconButton("refresh", "Refresh", () => refresh())), h("div", { class: "git-main" }, h("div", { class: "git-side" }, list), detail));
  detail.append(h("p", { class: "empty" }, "Looking for your projects…"));
  const short = (path) => (path.startsWith(`${me.home}/`) ? `~${path.slice(me.home.length)}` : path);

  const trouble = (p) => (p.services.some((s) => s.state === "failed") ? "Something has failed" : p.sites.some((s) => s.expires && s.expires - Date.now() < SOON) ? "Certificate needs attention"
    : p.sites.some((s) => s.proxies.some((x) => !p.ports.some((l) => l.port === x.port))) ? "Its program isn’t running" : "");

  function drawList() {
    const q = search.value.trim().toLowerCase();
    const shown = projects.filter((p) => `${p.name} ${p.path} ${p.owner} ${p.github} ${p.kinds.join(" ")} ${p.sites.map((s) => s.aliases.join(" ")).join(" ")}`.toLowerCase().includes(q));
    list.replaceChildren(...shown.map((p) => h("button", { type: "button", class: "commit", "aria-current": String(p.path === args.path), onclick: () => show(p) },
      h("span", { class: "name" }, p.name), h("span", { class: "dim" }, [p.kinds[0], p.branch, p.owner !== me.user && p.owner].filter(Boolean).join(", ") || short(p.path)),
      trouble(p) ? h("span", { class: "refs c-D" }, trouble(p)) : p.sites.length > 0 && h("span", { class: "refs" }, "Website"))));
    if (!shown.length) list.append(h("p", { class: "empty" }, q ? "Nothing matches your search." : "No projects found."));
    if (locked.length) list.append(h("div", { class: "note" }, h("p", { class: "dim" }, `${locked.length === 1 ? "One user’s folder is" : `${locked.length} users’ folders are`} closed to ${me.user}, so their projects are missing here.`), button("Show them…", unlock)));
  }

  const unlock = () => ask({ title: "Projects of other users", text: [`${me.user} may not look inside the folders of ${locked.join(", ")}. A desktop that runs as root can see and manage them all. Log in to the server over SSH and run:`,
    h("code", { class: "commands" }, "curl -fsSLO https://raw.githubusercontent.com/AticMatic/Termindos/main/install.sh\nsudo bash install.sh --user root"), "Root can change anything on the server, so use a strong password. Git still works in each folder as the user who owns it."] });

  function show(p) {
    if (args.path !== p.path) { args.path = p.path; save(); }
    win.setTitle(`${p.name} (Projects)`);
    drawList();
    const site = p.sites.find((s) => s.name && !s.name.startsWith("*"));
    const url = site && webURL(`${site.tls ? "https" : "http"}://${site.name}`);
    const logs = [...new Set(p.sites.flatMap((s) => s.logs))];
    const foreign = p.owner !== me.user && me.admin === "root";
    const part = (title, rows, action) => rows.length > 0 && h("section", {}, h("h3", {}, title, action), rows);
    const line = (state, cls, title, meta, action) => h("div", { class: "hub-row" }, h("span", { class: `state c-${cls}` }, state), h("div", {}, h("strong", {}, title), h("span", { class: "dim" }, meta)), h("div", { class: "row-actions" }, action));
    const sockets = socketsOf(p.sites);

    detail.replaceChildren(h("div", { class: "hub-head" }, h("h2", {}, p.name),
      h("p", { class: "dim" }, [short(p.path), `owner ${p.owner}`, ...p.kinds].join(" · ")),
      h("div", { class: "buttons" }, url && h("a", { class: "button", href: url, target: "_blank", rel: "noopener noreferrer" }, "Open website"),
        p.repo && button("Git", () => launch("git", { path: p.path })), button("Files", () => launch("files", { path: p.path })),
        button("Terminal", () => launch("terminal", { cwd: p.path, ...(foreign && { run: `su -s /bin/bash ${p.owner}`, enter: true }) })),
        logs.length > 0 && button("Website logs", () => launch("logs", { title: p.name, paths: logs })),
        p.github && button("GitHub", () => launch("github", { repo: p.github })))),
    h("div", { class: "hub-items" }, ...[
      part("Websites", p.sites.map((s) => {
        const left = s.expires ? Math.ceil((s.expires - Date.now()) / 86400e3) : null;
        const cert = !s.tls ? "no HTTPS here" : left === null ? "HTTPS" : left < 0 ? `certificate expired on ${when(s.expires)}` : `certificate valid for ${left} more days`;
        const bad = left !== null && s.expires - Date.now() < SOON;
        return line(bad ? "Check" : "On", bad ? "D" : "A", s.name || "Default website", [cert, ...s.aliases.slice(1), ...s.proxies.map((x) => `${x.path || "/"} goes to port ${x.port}${p.ports.some((l) => l.port === x.port) ? "" : ", where nothing answers"}`)].join(" · "));
      })),
      part("Running programs", p.services.map((s) => serviceRow(s, p.ports, refresh))),
      part("Programs without a manager", p.ports.filter((l) => !l.service).map((l) => line("Running", "A", l.process || `Port ${l.port}`, `port ${l.port} · ${l.open} open connections · won’t come back after a restart of the server`))),
      part("WebSockets", sockets.map((s) => socketRow(s, p.ports, p.services))),
      part("Scheduled tasks", p.jobs.map((j) => line(j.enabled ? "On" : "Paused", j.enabled ? "A" : "", inWords(j.schedule), j.command, button("Open", () => launch("tasks", { find: j.command }))))),
      part("Deployment", p.deploys.map((d) => line("Found", "A", d, "Pushes may reach this server by themselves. Changes made here by hand can be overwritten.", p.github && d.startsWith("GitHub") && button("See runs", () => launch("github", { repo: p.github, tab: "runs" }))))),
      p.repo && !p.sites.length && !p.services.length && h("p", { class: "empty" }, "This project isn’t connected to a website or a running program."),
    ].filter(Boolean)));
  }

  async function refresh() {
    const id = ++seq;
    try {
      const next = await api("GET", "/api/projects");
      if (id !== seq) return;
      ({ projects, locked } = next);
      const current = projects.find((p) => p.path === args.path);
      if (current) { const top = detail.scrollTop; show(current); detail.scrollTop = top; } else {
        drawList();
        detail.replaceChildren(h("p", { class: "empty" }, projects.length ? "Choose a project to see everything that belongs to it." : "Clone a repository with the Git app, or create a website in your control panel."));
      }
    } catch (err) {
      if (id === seq && err.status !== 401) detail.replaceChildren(h("p", { class: "empty" }, err.message));
    }
  }
  addEventListener("signed-in", refresh);
  win.onClose = () => removeEventListener("signed-in", refresh);
  return refresh();
}
