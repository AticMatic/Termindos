import { api, h, glyph, iconButton, report, toast, when } from "./ui.js";
import { focused, launch, save } from "./wm.js";
import { cloneFolder, cloneRepo, field } from "./clone.js";

const TABS = { pulls: "Pull requests", issues: "Issues", runs: "Actions" };
const RESULT = { success: ["Passed", "A"], failure: ["Failed", "D"], timed_out: ["Timed out", "D"], startup_failure: ["Failed", "D"], cancelled: ["Cancelled", ""], skipped: ["Skipped", ""], action_required: ["Needs approval", "M"] };
// "setup-git" lets plain git use the same sign-in, so pushing from the Git app works too.
const SIGN_IN = "gh auth login --hostname github.com --git-protocol https --web && gh auth setup-git";

const read = (what, repo = "", page = 1) => api("GET", `/api/github?what=${what}&repo=${encodeURIComponent(repo)}&page=${page}`);
const website = (url, label, cls) => h("a", { class: cls, href: url?.startsWith("https://") ? url : null, target: "_blank", rel: "noopener noreferrer" }, label);

export function openGitHub(win, args, home) {
  win.body.classList.add("git-body", "hub-body");
  let login = "", repos = [], page = 1, more = false, cloned = new Map(), repo = null, tab = TABS[args.tab] ? args.tab : "pulls", seq = 0, tabSeq = 0, wasFocused = true;

  const search = h("input", { type: "search", placeholder: "Search your repositories", "aria-label": "Search your repositories", oninput: () => drawRepos() });
  const who = h("span", { class: "dim" });
  const list = h("div", { class: "git-list" });
  const detail = h("div", { class: "hub-detail" });
  const bar = h("div", { class: "toolbar" }, search, h("span", { class: "grow" }), who, iconButton("refresh", "Refresh", () => refresh()));
  const main = h("div", { class: "git-main" }, h("div", { class: "git-side" }, list), detail);
  const page1 = (title, text, ...buttons) => win.body.replaceChildren(h("div", { class: "repo-list" }, h("h2", {}, title), text.map((t) => h("p", {}, t)), h("div", { class: "buttons" }, buttons)));
  const short = (path) => path.replace(home, "~");
  const button = (label, onclick, primary) => h("button", { type: "button", class: primary ? "primary" : null, onclick }, label);

  async function refresh() {
    const id = ++seq;
    if (!main.isConnected) win.body.replaceChildren(h("p", { class: "empty" }, "Connecting to GitHub…"));
    try {
      const me = await read("me");
      if (id !== seq) return;
      login = me.login;
      if (!me.installed) return page1("GitHub needs one small tool", ["Termindos uses GitHub’s own command line tool, “gh”. It keeps your sign-in on your server.", "Find “GitHub CLI” in the Store, install it, then come back here."],
        button("Open Store", () => launch("store"), true), button("Try again", refresh));
      if (!login) return page1("Sign in to GitHub", ["A terminal opens and shows a one-time code. Open the address it prints on any device and enter the code.", "This also lets the Git app pull and push your private repositories."],
        button("Sign in", () => launch("terminal", { run: SIGN_IN, enter: true }), true), button("I’ve signed in", refresh));
      const [first, local] = await Promise.all([read("repos"), api("GET", "/api/git/repos")]);
      if (id !== seq) return;
      repos = first; page = 1; more = first.length === 100;
      cloned = new Map(local.filter((r) => r.github).map((r) => [r.github.toLowerCase(), r.path]));
      who.textContent = `Signed in as ${login}`;
      if (!main.isConnected) win.body.replaceChildren(bar, main);
      drawRepos();
      const want = repo?.name ?? args.repo;
      if (want) show(repos.find((r) => r.name === want) ?? { name: want, url: `https://github.com/${want}` });
      else detail.replaceChildren(h("p", { class: "empty" }, "Choose a repository."));
    } catch (err) {
      if (id === seq && err.status !== 401) page1("GitHub can’t be reached", [err.message], button("Try again", refresh, true));
    }
  }

  function drawRepos() {
    const q = search.value.trim().toLowerCase();
    const shown = repos.filter((r) => `${r.name} ${r.about ?? ""} ${r.language ?? ""}`.toLowerCase().includes(q));
    list.replaceChildren(...shown.map((r) => h("button", { type: "button", class: "commit", "aria-current": String(r.name === repo?.name), onclick: () => show(r) },
      h("span", { class: "name" }, r.name),
      h("span", { class: "dim" }, [r.private ? "Private" : "Public", r.archived && "Archived", r.language, r.time && when(Date.parse(r.time))].filter(Boolean).join(", ")),
      cloned.has(r.name.toLowerCase()) && h("span", { class: "refs" }, "On this server"))));
    if (more) list.append(h("button", { type: "button", class: "commit", onclick: async () => {
      try {
        const next = await read("repos", "", page + 1);
        page++; more = next.length === 100;
        repos.push(...next);
        drawRepos();
      } catch (err) { report(err); }
    } }, "Show more repositories"));
    if (!shown.length) list.prepend(h("p", { class: "empty" }, q ? "Nothing matches your search." : "You have no repositories yet."));
  }

  function show(r) {
    repo = r;
    if (args.repo !== r.name) { args.repo = r.name; save(); }
    win.setTitle(`${r.name} (GitHub)`);
    drawRepos();
    const path = cloned.get(r.name.toLowerCase());
    const cloneBtn = path ? button("Open in Git", () => launch("git", { path }), true) : button("Clone to this server", async () => {
      cloneBtn.disabled = true;
      try {
        const dir = await cloneRepo(r.name, cloneFolder(home));
        cloned.set(r.name.toLowerCase(), dir);
        launch("git", { path: dir });
        if (repo === r) show(r);
      } catch (err) { report(err); }
      cloneBtn.disabled = false;
    }, true);
    const body = h("div", { class: "hub-items" });
    const tabs = h("div", { class: "tabs", role: "tablist" }, Object.entries(TABS).map(([id, label]) => h("button", { type: "button", role: "tab", data: { tab: id }, onclick: () => openTab(id) }, label)));
    const openTab = (id) => {
      tab = id;
      for (const b of tabs.children) b.setAttribute("aria-selected", b.dataset.tab === id);
      return loadTab(body);
    };
    detail.replaceChildren(h("div", { class: "hub-head" }, h("h2", {}, r.name), r.about && h("p", {}, r.about),
      h("div", { class: "buttons" }, cloneBtn, website(r.url, "Open on GitHub", "button")),
      h("p", { class: "dim" }, path ? `Cloned at ${short(path)}` : `Clones into ${short(cloneFolder(home))}. Change the folder in the Git app.`)), tabs, body);
    const pull = args.pull;
    delete args.pull;
    if (pull) { openTab("pulls"); tabSeq++; writePull(body, pull); } else openTab(tab);
  }

  async function loadTab(body) {
    const id = ++tabSeq, name = repo.name, kind = tab;
    body.replaceChildren(h("p", { class: "empty" }, "Loading…"));
    try {
      const items = await read(kind, name);
      if (id !== tabSeq) return;
      body.replaceChildren(
        ...(kind === "runs" ? [] : [h("div", { class: "hub-new" }, button(kind === "pulls" ? "New pull request" : "New issue", () => { tabSeq++; (kind === "pulls" ? writePull : writeIssue)(body); }))]),
        ...items.map({ pulls: pullRow, issues: issueRow, runs: runRow }[kind]));
      if (!items.length) body.append(h("p", { class: "empty" }, { pulls: "No open pull requests.", issues: "No open issues.", runs: "No workflows have run yet." }[kind]));
    } catch (err) {
      if (id === tabSeq && err.status !== 401) body.replaceChildren(h("p", { class: "empty" }, err.message));
    }
  }

  const row = (state, cls, link, meta, action) => h("div", { class: "hub-row" }, h("span", { class: `state c-${cls}` }, state), h("div", {}, link, h("span", { class: "dim" }, meta.filter(Boolean).join(", "))), action);

  function pullRow(p) {
    const path = cloned.get(repo.name.toLowerCase());
    return row(p.draft ? "Draft" : "Open", p.draft ? "" : "A", website(p.url, p.title), [`#${p.number}`, p.author, p.branch, when(Date.parse(p.time))],
      path && h("button", { type: "button", title: "Switch your copy on this server to this pull request", "aria-label": `Check out pull request ${p.number}`, onclick: async (e) => {
        const b = e.currentTarget;
        b.disabled = true;
        try { await api("POST", "/api/github", { op: "checkout", path, id: p.number }); launch("git", { path }); } catch (err) { report(err); }
        b.disabled = false;
      } }, "Check out"));
  }
  const issueRow = (i) => row("Open", "A", website(i.url, i.title), [`#${i.number}`, i.author, ...i.labels, i.comments && `${i.comments} comments`, when(Date.parse(i.time))]);
  function runRow(r) {
    const done = r.status === "completed", name = repo.name;
    const [label, cls] = done ? RESULT[r.conclusion] ?? [r.conclusion ?? "Done", ""] : [r.status === "in_progress" ? "Running" : "Waiting", "M"];
    return row(label, cls, website(r.url, r.title.split("\n")[0]), [r.name, r.branch, when(Date.parse(r.time))],
      done && h("button", { type: "button", "aria-label": `Run ${r.name} again`, onclick: async (e) => {
        const b = e.currentTarget;
        b.disabled = true;
        try { await api("POST", "/api/github", { op: "rerun", repo: name, id: r.id }); toast("Started again"); } catch (err) { b.disabled = false; report(err); }
      } }, "Run again"));
  }

  // --- new pull request or issue ---

  function form(body, label, extra, send) {
    const name = repo.name;
    const title = h("input", { type: "text", required: true, maxlength: 250 }), text = h("textarea", { rows: 8, placeholder: "You can use Markdown" });
    const ok = h("button", { class: "primary" }, label), problem = h("p", { class: "problem", role: "alert" });
    body.replaceChildren(h("form", { class: "hub-form", onsubmit: async (e) => {
      e.preventDefault();
      ok.disabled = true;
      problem.textContent = "";
      try {
        const { url } = await api("POST", "/api/github", { repo: name, title: title.value, body: text.value, ...send() });
        toast("Sent to GitHub");
        if (repo.name === name && body.isConnected) loadTab(body);
        if (url?.startsWith("https://")) open(url, "_blank", "noopener,noreferrer");
      } catch (err) { problem.textContent = err.message; ok.disabled = false; }
    } }, extra, field("Title", title), field("Description", text), problem, h("div", { class: "buttons" }, ok, button("Cancel", () => loadTab(body)))));
    title.focus();
  }
  const writeIssue = (body) => form(body, "Create issue", null, () => ({ op: "issue" }));
  async function writePull(body, { head } = {}) {
    const id = tabSeq, base = repo.branch;
    let branches;
    try { branches = await read("branches", repo.name); } catch (err) { return report(err); }
    if (id !== tabSeq) return;
    const pick = (chosen) => h("select", {}, branches.map((b) => h("option", { selected: b === chosen }, b)));
    const into = base ?? branches.find((b) => b === "main" || b === "master");
    const from = pick(head ?? branches.find((b) => b !== into)), to = pick(into);
    form(body, "Create pull request", h("div", { class: "hub-branches" }, field("From", from), field("Into", to)), () => ({ op: "pull", head: from.value, base: to.value }));
  }

  // Coming back from the terminal or the Store is when signing in may have worked.
  const onWindows = () => {
    const now = focused() === win;
    if (now && !wasFocused && !login) refresh();
    wasFocused = now;
  };
  const onSignIn = () => { if (!main.isConnected) refresh(); };
  addEventListener("windows", onWindows);
  addEventListener("signed-in", onSignIn);
  win.onClose = () => { removeEventListener("windows", onWindows); removeEventListener("signed-in", onSignIn); };
  return refresh();
}
