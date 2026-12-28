import { api, ask, h, iconButton, report } from "./ui.js";
import { focused, launch } from "./wm.js";
import { findPanels } from "./links.js";

const ALL = "All", MINE = "Installed";

export function openStore(win, args, me) {
  const sudo = me.user === "root" ? "" : "sudo ";
  let apps = [], category = ALL, seq = 0, wasFocused = true;

  const search = h("input", { type: "search", placeholder: "Search the store", "aria-label": "Search the store", oninput: () => draw() });
  const updateBtn = h("button", { type: "button", title: "Ask Ubuntu’s servers which versions are available", onclick: () => guarded(() => run(`${sudo}apt update`))() }, "Update package list");
  const tabs = h("nav", { class: "places", "aria-label": "Categories" });
  const grid = h("div", { class: "store-grid" });
  win.body.classList.add("store-body");
  win.body.append(h("div", { class: "toolbar" }, search, updateBtn, iconButton("refresh", "Refresh", () => refresh())), tabs, grid);

  const run = (command, enter = true) => launch("terminal", { run: command, enter });
  const apt = (verb, a) => run(`${sudo}apt update && ${sudo}apt ${verb} ${a.packages.join(" ")}`);

  // Asked fresh each time: the user may just have fixed it.
  async function mayInstall() {
    const { user, admin } = await api("GET", "/api/me");
    if (admin) return true;
    const { button } = await ask({ title: `${user} has no admin rights`, danger: true, buttons: [["ok", "Try anyway"]],
      text: ["Installing and removing software needs sudo. To allow it, log in to the server over SSH as root and run:",
        h("code", { class: "commands" }, `passwd ${user}\nusermod -aG sudo ${user}\nsystemctl restart termindos`),
        "The restart closes open terminals."] });
    return !!button;
  }
  const guarded = (fn) => async () => { try { if (await mayInstall()) await fn(); } catch (err) { report(err); } };

  async function install(a) {
    if (a.busy) {
      const ports = a.busy.join(" and ");
      const { button } = await ask({ title: `Port ${ports} is already in use`, danger: true, buttons: [["ok", "Install anyway"]],
        text: `Another program on this server uses port ${ports}, possibly your web server or control panel. ${a.name} can be installed, but it won’t start until you change its port or stop the other program.` });
      if (!button) return;
    }
    apt("install", a);
  }

  async function remove(a) {
    const { button } = await ask({ title: `Remove ${a.name}?`, danger: true, buttons: [["ok", "Remove"]],
      text: `${a.warning ? `${a.warning} ` : ""}Its settings and data stay on the server. Check the list in the terminal before you agree.` });
    if (button) run(`${sudo}apt remove --autoremove ${a.packages.join(" ")}`);
  }

  function card(a) {
    const newer = a.installed && a.available && a.installed !== a.available;
    const state = a.installed ? (newer ? "Update available" : "Installed") : a.other ? "Installed another way" : a.available ? "" : "Not in your package list";
    const button = (label, onclick, cls) => h("button", { type: "button", class: cls, onclick, "aria-label": `${label} ${a.name}` }, label);
    return h("article", { class: "app-card", "aria-label": a.name },
      h("div", { class: `badge b-${a.category.toLowerCase()}`, "aria-hidden": "true" }, a.name.slice(0, 2)),
      h("div", { class: "app-text" }, h("h3", {}, a.name), h("p", {}, a.about),
        h("p", { class: "dim", title: a.packages.join(" ") }, [state, !a.other && (a.installed || a.available) && `version ${a.installed || a.available}`].filter(Boolean).join(", ").replace(/^v/, "V"))),
      h("div", { class: "app-actions" },
        !a.installed && !a.other && a.available && button("Install", guarded(() => install(a)), "primary"),
        newer && button("Update", guarded(() => apt("install --only-upgrade", a)), "primary"),
        (a.installed || a.other) && a.tip && h("button", { type: "button", title: `Types “${a.tip}” in a terminal`, "aria-label": `Get started with ${a.name}`, onclick: () => run(a.tip, false) }, "Get started"),
        a.installed && button("Remove", guarded(() => remove(a)))));
  }

  function draw() {
    const q = search.value.trim().toLowerCase();
    const names = [ALL, MINE, ...new Set(apps.map((a) => a.category))];
    tabs.replaceChildren(...names.map((n) => h("button", { type: "button", class: n === category ? "current" : null, "aria-current": n === category ? "true" : null, onclick: () => { category = n; draw(); } }, n)));
    const shown = apps.filter((a) => (category === ALL || (category === MINE ? a.installed || a.other : a.category === category)) && `${a.name} ${a.about} ${a.packages.join(" ")}`.toLowerCase().includes(q));
    grid.replaceChildren(...shown.map(card));
    if (!shown.length) grid.append(h("p", { class: "empty" }, q ? "Nothing matches your search." : "Nothing here yet."));
    else if (!apps.some((a) => a.available)) grid.prepend(h("p", { class: "empty" }, "Your package list is empty. Choose “Update package list” first."));
  }

  async function refresh() {
    const id = ++seq;
    if (!apps.length) grid.replaceChildren(h("p", { class: "empty" }, "Reading the package list…"));
    try {
      const next = await api("GET", "/api/store");
      if (id !== seq) return;
      apps = next;
      const top = grid.scrollTop;
      draw();
      grid.scrollTop = top;
      findPanels(); // one may just have been installed
    } catch (err) {
      if (id === seq && err.status !== 401) grid.replaceChildren(h("p", { class: "empty" }, err.message));
    }
  }

  // Coming back from the terminal is when something has changed.
  const onWindows = () => {
    const now = focused() === win;
    if (now && !wasFocused) refresh();
    wasFocused = now;
  };
  addEventListener("windows", onWindows);
  addEventListener("signed-in", refresh);
  win.onClose = () => { removeEventListener("windows", onWindows); removeEventListener("signed-in", refresh); };
  return refresh();
}
