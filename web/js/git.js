import { api, ask, h, icon, iconButton, glyph, join, menu, report, toast, when } from "./ui.js";
import { launch, save } from "./wm.js";
import { openPath } from "./files.js";

const MAX_LINES = 4000;
const STATUS = { A: "Added", M: "Modified", D: "Deleted", R: "Renamed", C: "Copied", T: "Type changed", "?": "New", U: "Conflict" };

function drawDiff(text, cut) {
  const lines = text.split("\n");
  if (lines.at(-1) === "") lines.pop();
  let inHunk = false; // file headers also start with + and -
  const rows = lines.slice(0, MAX_LINES).map((line) => {
    if (line.startsWith("diff --")) inHunk = false;
    const cls = line.startsWith("@@") ? "hunk" : !inHunk ? (line.startsWith("diff --") ? "file" : "meta") : line[0] === "+" ? "add" : line[0] === "-" ? "del" : "";
    if (line.startsWith("@@")) inHunk = true;
    return h("div", { class: cls }, line || " ");
  });
  const box = h("div", { class: "diff" }, h("div", { class: "diff-lines" }, rows));
  if (cut || lines.length > MAX_LINES) box.append(h("p", { class: "empty" }, "This is too long to show in full."));
  return box;
}

export function openGit(win, args) {
  win.body.classList.add("git-body");
  let repo = null, view = "changes", picked = null, busy = false, seq = 0, detailSeq = 0;

  const repoBtn = h("button", { type: "button", class: "pick", title: "All repositories", onclick: () => { args.path = null; repo = null; save(); showRepos(); } });
  const branchBtn = h("button", { type: "button", class: "pick", title: "Switch branch", onclick: (e) => branchMenu(e.currentTarget) });
  const sync = (op, label) => h("button", { type: "button", onclick: () => act(op) }, label);
  const fetchBtn = sync("fetch", "Fetch"), pullBtn = sync("pull", "Pull"), pushBtn = sync("push", "Push");
  const bar = h("div", { class: "toolbar" }, repoBtn, branchBtn, h("span", { class: "grow" }), fetchBtn, pullBtn, pushBtn,
    iconButton("terminal", "Open terminal here", () => launch("terminal", { cwd: repo.root })), iconButton("refresh", "Refresh", () => refresh()));
  const tab = (id, label) => h("button", { type: "button", role: "tab", data: { tab: id }, onclick: () => { view = id; picked = null; hint(); drawTabs(); drawList(); } }, label);
  const tabs = h("div", { class: "tabs", role: "tablist" }, tab("changes", "Changes"), tab("history", "History"));
  const list = h("div", { class: "git-list" });
  const message = h("textarea", { rows: 3, placeholder: "Describe your changes", "aria-label": "Commit message", oninput: () => drawCommit() });
  const commitBtn = h("button", { type: "button", class: "primary", onclick: commit }, "Commit");
  const commitBox = h("div", { class: "commit-box" }, message, commitBtn);
  const detail = h("div", { class: "git-detail", tabindex: "0", role: "region", "aria-label": "Details" });
  const main = h("div", { class: "git-main" }, h("div", { class: "git-side" }, tabs, list, commitBox), detail);

  const hint = (text = view === "changes" ? "Choose a file to see what changed." : "Choose a commit to see what it changed.") => { detailSeq++; detail.replaceChildren(h("p", { class: "empty" }, text)); };
  const query = (extra = "") => `?path=${encodeURIComponent(repo.root)}${extra}`;

  // --- choosing a repository ---

  async function showRepos() {
    const id = ++seq;
    win.setTitle("Git");
    win.body.replaceChildren(h("p", { class: "empty" }, "Looking for repositories…"));
    const repos = await api("GET", "/api/git/repos");
    if (id !== seq) return;
    win.body.replaceChildren(h("div", { class: "repo-list" }, h("h2", {}, "Repositories"),
      repos.map((r) => h("button", { type: "button", onclick: () => openRepo(r.path) }, glyph("branch"), h("span", { class: "path" }, r.path), h("span", { class: "dim" }, r.branch))),
      !repos.length && h("p", { class: "empty" }, "None found in your home or web folders. Clone one in a terminal with “git clone”, or right-click a folder in Files and choose “Open in Git”.")));
  }

  async function openRepo(path) {
    args.path = path;
    save();
    view = "changes";
    picked = null;
    await refresh();
  }

  async function refresh() {
    if (!args.path) return showRepos();
    const id = ++seq;
    try {
      const next = await api("GET", `/api/git/status?path=${encodeURIComponent(args.path)}`);
      if (id !== seq) return;
      const first = repo?.root !== next.root;
      repo = next;
      if (args.path !== repo.root) { args.path = repo.root; save(); }
      if (!main.isConnected) win.body.replaceChildren(bar, main);
      if (first) hint();
      draw();
    } catch (err) {
      if (id !== seq || err.status === 401) return;
      repo = null;
      win.setTitle("Git");
      win.body.replaceChildren(h("div", { class: "repo-list" }, h("h2", {}, "This repository can’t be opened"), h("pre", {}, err.message),
        h("div", { class: "buttons" }, h("button", { type: "button", onclick: () => launch("terminal", { cwd: args.path }) }, "Open terminal"), h("button", { type: "button", onclick: () => refresh() }, "Try again"), h("button", { type: "button", onclick: () => { args.path = null; save(); showRepos(); } }, "All repositories"))));
    }
  }

  // --- drawing ---

  function draw() {
    const name = repo.root.split("/").pop() || "/";
    win.setTitle(`${name} (Git)`);
    repoBtn.replaceChildren(icon("folder"), name);
    branchBtn.replaceChildren(glyph("branch"), repo.branch);
    pullBtn.textContent = repo.behind ? `Pull ${repo.behind}` : "Pull";
    pushBtn.textContent = repo.ahead ? `Push ${repo.ahead}` : "Push";
    for (const b of [repoBtn, branchBtn]) b.disabled = busy;
    fetchBtn.disabled = busy || !repo.remotes.length;
    pullBtn.disabled = busy || !repo.upstream;
    pushBtn.disabled = busy || !repo.remotes.length || repo.detached;
    drawTabs();
    drawList();
  }

  function drawTabs() {
    for (const b of tabs.children) b.setAttribute("aria-selected", b.dataset.tab === view);
    tabs.firstChild.textContent = repo.files.length ? `Changes (${repo.files.length}${repo.more ? "+" : ""})` : "Changes";
    commitBox.hidden = view !== "changes";
    drawCommit();
  }

  function drawCommit() {
    commitBtn.disabled = busy || !message.value.trim() || !repo.files.some((f) => f.staged);
    commitBtn.title = commitBtn.disabled ? "Stage at least one file and write a message" : "";
  }

  const key = (kind, id) => `${kind}:${id}`;
  function mark() { for (const el of list.querySelectorAll("[data-key]")) el.setAttribute("aria-current", el.dataset.key === picked); }

  function drawList() {
    if (view === "history") return drawHistory();
    const conflicts = repo.files.filter((f) => f.conflict), staged = repo.files.filter((f) => f.staged), changed = repo.files.filter((f) => f.changed);
    const group = (title, files, kind, label, run) => files.length ? [
      h("div", { class: "group" }, h("strong", {}, title), run && h("button", { type: "button", disabled: busy, onclick: run }, label)),
      ...files.map((f) => row(f, kind)),
    ] : [];
    const top = list.scrollTop;
    list.replaceChildren(
      ...group("Conflicts", conflicts, "conflict"),
      ...group("Staged", staged, "staged", "Unstage all", () => act("unstage")),
      ...group("Not staged", changed, "changed", "Stage all", () => act("stage")));
    if (!repo.files.length) list.append(h("p", { class: "empty" }, "No changes. Everything is committed."));
    if (repo.more) list.append(h("p", { class: "empty" }, "Only the first files are listed."));
    list.scrollTop = top;
    mark();
  }

  function row(f, kind) {
    const code = kind === "conflict" ? "U" : kind === "staged" ? f.staged : f.changed;
    const slash = f.path.replace(/\/$/, "").lastIndexOf("/") + 1;
    const items = [
      kind === "staged" ? { label: "Unstage", run: () => unstage(f) } : { label: kind === "conflict" ? "Mark as resolved" : "Stage", run: () => act("stage", { files: [f.path] }) },
      code !== "D" && !f.path.endsWith("/") && { label: "Open file", run: () => openPath(join(repo.root, f.path)) },
      kind === "changed" && { label: "Discard changes…", danger: true, run: () => discard(f) },
    ].filter(Boolean);
    return h("div", { class: "git-row", data: { key: key(kind, f.path) }, oncontextmenu: (e) => { e.preventDefault(); e.stopPropagation(); menu(e.clientX, e.clientY, items); } },
      h("button", { type: "button", class: "file", title: `${STATUS[code] ?? code}: ${f.from ? `${f.from} → ` : ""}${f.path}`, onclick: () => showFile(f, kind) },
        h("span", { class: `letter c-${code === "?" ? "A" : code}`, "aria-label": STATUS[code] ?? code }, code === "?" ? "N" : code), h("span", { class: "name" }, f.path.slice(slash)), h("span", { class: "dim" }, f.path.slice(0, slash))),
      kind === "changed" && iconButton("undo", `Discard changes to ${f.path}`, () => discard(f)),
      iconButton(kind === "staged" ? "min" : "plus", items[0].label + ` ${f.path}`, items[0].run));
  }

  async function drawHistory() {
    const id = ++seq;
    const load = async (skip) => {
      const commits = await api("GET", `/api/git/log${query(`&skip=${skip}`)}`);
      if (id !== seq || view !== "history") return;
      more.remove();
      list.append(...commits.map((c) => h("button", { type: "button", class: "commit", data: { key: key("commit", c.id) }, onclick: () => showCommit(c) },
        h("span", { class: "name" }, c.subject || "(no message)"), h("span", { class: "dim" }, `${c.author}, ${when(c.time)}`), c.refs && h("span", { class: "refs" }, c.refs))));
      if (commits.length === 100) list.append(more);
      if (!list.children.length) list.append(h("p", { class: "empty" }, "No commits yet."));
      more.onclick = () => load(skip + 100).catch(report);
      mark();
    };
    const more = h("button", { type: "button", class: "commit" }, "Show older commits");
    list.replaceChildren();
    await load(0).catch(report);
  }

  async function show(id, url, empty) {
    picked = id;
    mark();
    const n = ++detailSeq;
    try {
      const { text, cut } = await api("GET", url);
      if (n === detailSeq) detail.replaceChildren(text ? drawDiff(text, cut) : h("p", { class: "empty" }, empty));
    } catch (err) {
      if (n === detailSeq) showError(err);
    }
    detail.scrollTop = 0;
  }
  const showCommit = (c) => show(key("commit", c.id), `/api/git/diff${query(`&commit=${c.id}`)}`, "Nothing to show.");
  function showFile(f, kind) {
    if (f.path.endsWith("/")) { picked = key(kind, f.path); mark(); return hint("This is a new folder. Stage it to see its files."); }
    const files = [f.path, kind === "staged" && f.from].filter(Boolean).map((p) => `&file=${encodeURIComponent(p)}`).join("");
    return show(key(kind, f.path), `/api/git/diff${query(files + (kind === "staged" ? "&staged=1" : f.changed === "?" ? "&new=1" : ""))}`, "No text changes. The file is empty, or only its permissions changed.");
  }

  function showError(err) {
    detailSeq++;
    detail.replaceChildren(h("div", { class: "git-error" }, h("h2", {}, "Git reported a problem"), h("pre", {}, err.message),
      /could not read|permission denied|authentication failed|host key/i.test(err.message) && h("p", {}, "Git can’t ask for a password here. Run this once in a terminal instead.")));
  }

  // --- actions ---

  async function act(op, extra = {}) {
    if (busy) return false;
    busy = true;
    const note = ["fetch", "pull", "push"].includes(op) ? toast(`${{ fetch: "Fetching", pull: "Pulling", push: "Pushing" }[op]}…`, { sticky: true }) : null;
    const root = repo.root;
    let failed = null;
    draw();
    try { await api("POST", "/api/git", { path: root, op, ...extra }); } catch (err) { failed = err; }
    busy = false;
    note?.close();
    if (repo?.root !== root) return !failed;
    await refresh();
    if (!repo) return false;
    if (failed) { picked = null; mark(); showError(failed); }
    else if (view === "changes" && picked && !list.querySelector(`[data-key="${CSS.escape(picked)}"]`)) { picked = null; hint(); }
    return !failed;
  }

  const unstage = (f) => act("unstage", { files: [f.path, f.from].filter(Boolean) });

  async function discard(f) {
    const fresh = f.changed === "?", name = f.path.replace(/\/$/, "");
    const { button } = await ask({ title: fresh ? `Move “${name}” to the Trash?` : `Discard changes to “${name}”?`, danger: true,
      text: fresh ? "It isn’t in Git yet. You can restore it from the Trash." : "Your edits since the last stage or commit will be lost. This can’t be undone.", buttons: [["ok", fresh ? "Move to Trash" : "Discard"]] });
    if (!button) return;
    if (!fresh) return act("discard", { files: [f.path] });
    try { await api("POST", "/api/fs/trash", { path: join(repo.root, name) }); } catch (err) { report(err); }
    picked = null;
    hint();
    await refresh();
  }

  async function commit() {
    if (await act("commit", { message: message.value })) {
      message.value = "";
      drawCommit();
      toast("Committed");
    }
  }

  function branchMenu(button) {
    const r = button.getBoundingClientRect(), here = new Set(repo.branches);
    // "origin/fix" is offered as "fix": switching to it creates a local branch that tracks it.
    const remote = [...new Set(repo.remoteBranches.map((b) => b.slice(b.indexOf("/") + 1)))].filter((b) => !here.has(b));
    const go = (name) => act("switch", { name });
    menu(r.left, r.bottom + 4, [
      { label: "New branch…", run: newBranch }, null,
      ...repo.branches.map((b) => ({ label: b === repo.branch ? `✓ ${b}` : b, disabled: b === repo.branch, run: () => go(b) })),
      ...(remote.length ? [null, ...remote.slice(0, 100).map((b) => ({ label: `${b} (remote)`, run: () => go(b) }))] : []),
    ]);
  }
  async function newBranch() {
    const { button, value } = await ask({ title: "New branch", text: `It starts from ${repo.branch} and keeps your uncommitted changes.`, input: "", buttons: [["ok", "Create"]] });
    if (button && value.trim()) await act("branch", { name: value.trim() });
  }

  const wake = () => { if (repo && !busy && !document.hidden) refresh(); };
  addEventListener("signed-in", wake);
  document.addEventListener("visibilitychange", wake);
  win.onClose = () => { removeEventListener("signed-in", wake); document.removeEventListener("visibilitychange", wake); };
  win.beforeClose = async () => !message.value.trim() || (await ask({ title: "Close without committing?", text: "Your commit message will be lost. Your files are not affected.", danger: true, buttons: [["ok", "Close"]] })).button;
  return refresh();
}
