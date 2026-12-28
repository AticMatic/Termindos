import { api, ask, h, iconButton, menu, report, toast, when } from "./ui.js";
import { launch } from "./wm.js";
import { field } from "./clone.js";
import { links } from "./links.js";

const DAYS = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
const WORDS = { "@hourly": "0 * * * *", "@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@weekly": "0 0 * * 0", "@monthly": "0 0 1 * *", "@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *" };
const KINDS = { minutes: "Every few minutes", hour: "Every hour", day: "Every day", week: "Every week", month: "Every month", reboot: "When the server starts", custom: "Custom (cron format)" };
const two = (n) => String(n).padStart(2, "0");

/** Splits a schedule into the parts of the form; anything unusual is "custom". */
export function readSchedule(text) {
  if (text === "@reboot") return { kind: "reboot" };
  const s = WORDS[text] ?? text;
  let m;
  if (s === "* * * * *") return { kind: "minutes", every: 1 };
  if ((m = s.match(/^\*\/(\d+) \* \* \* \*$/))) return { kind: "minutes", every: Number(m[1]) };
  if ((m = s.match(/^(\d+) \* \* \* \*$/))) return { kind: "hour", minute: Number(m[1]) };
  if ((m = s.match(/^(\d+) (\d+) (\*|\d+) \* (\*|[0-7])$/)) && (m[3] === "*" || m[4] === "*")) {
    const time = `${two(m[2])}:${two(m[1])}`;
    if (m[3] !== "*") return { kind: "month", date: Number(m[3]), time };
    return m[4] === "*" ? { kind: "day", time } : { kind: "week", day: Number(m[4]) % 7, time };
  }
  return { kind: "custom", text };
}

export function scheduleText(s) {
  const [hour, minute] = (s.time ?? "0:0").split(":").map(Number);
  return { minutes: s.every === 1 ? "* * * * *" : `*/${s.every} * * * *`, hour: `${s.minute} * * * *`, day: `${minute} ${hour} * * *`, week: `${minute} ${hour} * * ${s.day}`,
    month: `${minute} ${hour} ${s.date} * *`, reboot: "@reboot", custom: s.text }[s.kind];
}

export function inWords(text) {
  const s = readSchedule(text);
  return { minutes: s.every === 1 ? "Every minute" : `Every ${s.every} minutes`, hour: `Every hour at :${two(s.minute)}`, day: `Every day at ${s.time}`, week: `Every ${DAYS[s.day]} at ${s.time}`,
    month: `On day ${s.date} of every month at ${s.time}`, reboot: "When the server starts", custom: `Schedule ${text}` }[s.kind];
}

const quote = (s) => `'${s.replaceAll("'", "'\\''")}'`;

export function openTasks(win, args, me) {
  win.body.classList.add("hub-body");
  let data = null, seq = 0;
  const search = h("input", { type: "search", placeholder: "Search tasks", "aria-label": "Search tasks", value: args.find ?? "", oninput: () => { args.find = search.value; draw(); } });
  const clock = h("span", { class: "dim" });
  const list = h("div", { class: "hub-items scroll" }, h("p", { class: "empty" }, "Reading the scheduled tasks…"));
  const button = (label, onclick, cls) => h("button", { type: "button", class: cls, onclick }, label);
  win.body.append(h("div", { class: "toolbar" }, search, clock, h("span", { class: "grow" }), button("New task", () => edit(null), "primary"), iconButton("refresh", "Refresh", () => refresh())), list);

  const save = async (j, change) => {
    await api("POST", "/api/cron", { source: j.source, old: j.line, schedule: j.schedule, user: j.user, command: j.command, paused: !j.enabled, ...change });
    await refresh();
  };

  // In a terminal, so its output shows. cron turns \% into %, and starts in the user's home folder.
  function runNow(j) {
    const cmd = `cd ~; ${j.command.replaceAll("\\%", "%")}`;
    const run = j.user === me.user ? cmd : `${me.admin === "root" ? "" : "sudo "}su -s /bin/sh ${j.user} -c ${quote(cmd)}`;
    launch("terminal", { run, enter: true });
  }

  async function remove(j) {
    const { button: ok } = await ask({ title: "Delete this task?", danger: true, buttons: [["ok", "Delete"]], text: [`${inWords(j.schedule)}:`, h("code", { class: "commands" }, j.command), "Pause it instead if you may need it again."] });
    if (ok) try { await save(j, { remove: true }); toast("Deleted"); } catch (err) { report(err); }
  }

  function row(j) {
    const more = (e) => {
      const r = e.currentTarget.getBoundingClientRect();
      menu(r.right - 200, r.bottom + 4, [{ label: j.enabled ? "Pause" : "Resume", run: () => save(j, { paused: j.enabled }).catch(report) }, { label: "Edit…", run: () => edit(j) }, null, { label: "Delete…", danger: true, run: () => remove(j) }]);
    };
    return h("div", { class: "hub-row" }, h("span", { class: `state c-${j.enabled ? "A" : ""}` }, j.enabled ? "On" : "Paused"),
      h("div", {}, h("strong", {}, inWords(j.schedule)), h("code", { class: "cut", title: j.command }, j.command),
        h("span", { class: "dim" }, [`user ${j.user}`, j.next && `next ${when(j.next)}`, j.last && `last started ${when(j.last)}`, !j.source.startsWith("user:") && j.source].filter(Boolean).join(" · "))),
      h("div", { class: "row-actions" }, (j.user === me.user || me.admin) && button("Run now", () => runNow(j)), j.editable && iconButton("more", `More for ${j.command}`, more)));
  }

  function draw() {
    if (!data) return;
    const q = search.value.trim().toLowerCase(), top = list.scrollTop;
    const jobs = data.jobs.filter((j) => `${j.command} ${j.user} ${j.source} ${inWords(j.schedule)}`.toLowerCase().includes(q));
    const timers = data.timers.filter((t) => `${t.name} ${t.about}`.toLowerCase().includes(q));
    clock.textContent = `Server time ${data.clock} ${data.zone}`;
    const rows = [!data.installed && h("p", { class: "note" }, "cron isn’t installed on this server. ", button("Install it", () => launch("terminal", { run: `${me.admin === "root" ? "" : "sudo "}apt install cron`, enter: true }))),
      ...jobs.map(row), !jobs.length && h("p", { class: "empty" }, q ? "Nothing matches your search." : "Nothing is scheduled yet."),
      jobs.some((j) => !j.editable) && h("p", { class: "dim note" }, `Tasks kept in /etc can only be changed by root. This desktop runs as ${me.user}.`),
      jobs.some((j) => j.editable && j.source.startsWith("/etc/cron.d/")) && links().some((l) => l.found) && h("p", { class: "dim note" }, "Your control panel writes some of these. If you change a task there later, it can overwrite what you change here."),
      timers.length > 0 && h("h3", {}, "The system’s own timers"),
      ...timers.map((t) => h("div", { class: "hub-row" }, h("span", { class: "state c-A" }, "On"), h("div", {}, h("strong", {}, t.about || t.name), h("span", { class: "dim" }, [t.unit, t.next && `next ${t.next}`, t.last && `last ${t.last}`].filter(Boolean).join(" · "))),
        h("div", { class: "row-actions" }, button("Logs", () => launch("logs", { title: t.name, kind: "systemd", id: t.unit })))))].filter(Boolean);
    list.replaceChildren(...rows);
    list.scrollTop = top;
  }

  function edit(j) {
    const s = j ? readSchedule(j.schedule) : { kind: "day" };
    const number = (value, min, max) => h("input", { type: "number", value, min, max, required: true });
    const kind = h("select", { onchange: () => drawWhen() }, Object.entries(KINDS).map(([id, label]) => h("option", { value: id, selected: id === s.kind }, label)));
    const every = h("select", {}, [...new Set([1, 2, 5, 10, 15, 20, 30, s.every ?? 5])].sort((a, b) => a - b).map((n) => h("option", { value: n, selected: n === (s.every ?? 5) }, n === 1 ? "Every minute" : `Every ${n} minutes`)));
    const minute = number(s.minute ?? 0, 0, 59), date = number(s.date ?? 1, 1, 31), time = h("input", { type: "time", value: s.time ?? "03:00", required: true });
    const day = h("select", {}, DAYS.map((d, i) => h("option", { value: i, selected: i === (s.day ?? 1) }, d)));
    const text = h("input", { type: "text", value: s.text ?? j?.schedule ?? "*/5 * * * *", required: true, spellcheck: "false", placeholder: "minute hour day month weekday" });
    const parts = h("div", { class: "hub-branches" });
    const drawWhen = () => parts.replaceChildren(...{ minutes: [["How often", every]], hour: [["Minute", minute]], day: [["Time", time]], week: [["Day", day], ["Time", time]], month: [["Day", date], ["Time", time]], reboot: [], custom: [["Schedule", text]] }[kind.value].map((f) => field(...f)));
    drawWhen();
    const user = h("select", {}, (j ? [j.user] : data.users).map((u) => h("option", { selected: u === (args.user ?? me.user) }, u)));
    const command = h("textarea", { rows: 3, required: true, spellcheck: "false", placeholder: "/usr/bin/php /home/site/htdocs/example.com/artisan schedule:run" }, j?.command ?? args.command ?? "");
    const problem = h("p", { class: "problem", role: "alert" }), ok = h("button", { class: "primary" }, j ? "Save" : "Create");
    const dlg = h("dialog", { class: "ask wide", "aria-label": j ? "Edit task" : "New task", onclose: () => dlg.remove() }, h("form", { onsubmit: async (e) => {
      e.preventDefault();
      ok.disabled = true;
      problem.textContent = "";
      const schedule = scheduleText({ kind: kind.value, every: Number(every.value), minute: minute.value, date: date.value, time: time.value, day: day.value, text: text.value.trim().replace(/\s+/g, " ") });
      try {
        if (j) await save(j, { schedule, command: command.value });
        else await save({ source: `user:${user.value}`, line: "", user: user.value, enabled: true }, { schedule, command: command.value });
        toast("Saved");
        dlg.close();
      } catch (err) { problem.textContent = err.message; ok.disabled = false; }
    } }, h("h2", {}, j ? "Edit task" : "New task"), h("div", { class: "hub-branches" }, field("When", kind), parts, field("Command", command), (j || data.users.length > 1) && field("Runs as", user)),
      h("p", {}, `Times are the server’s: it’s ${data.clock} ${data.zone} there now. Write full paths, because scheduled commands start in the user’s home folder with few settings.`), problem,
      h("div", { class: "buttons" }, h("button", { type: "button", onclick: () => dlg.close() }, "Cancel"), ok)));
    document.body.append(dlg);
    dlg.showModal();
    if (!j) command.focus();
  }

  async function refresh() {
    const id = ++seq;
    try {
      const next = await api("GET", "/api/cron");
      if (id !== seq) return;
      data = next;
      draw();
    } catch (err) {
      if (id === seq && err.status !== 401) list.replaceChildren(h("p", { class: "empty" }, err.message));
    }
  }
  addEventListener("signed-in", refresh);
  win.onClose = () => removeEventListener("signed-in", refresh);
  return refresh();
}
