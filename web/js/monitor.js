import { api, ask, bytes, duration, h, menu, report } from "./ui.js";

const EVERY = 2000, KEEP = 60;

function tile(label, format) {
  const value = h("strong", {}, "–"), note = h("span", { class: "note" }), tip = h("span", { class: "tip", hidden: true });
  const canvas = h("canvas", { role: "img", "aria-label": `${label}, last two minutes` });
  const el = h("div", { class: "tile" }, h("div", { class: "tile-head" }, h("span", {}, label), value), canvas, h("div", { class: "tile-foot" }, note, tip));
  const data = [];
  let max = 1, hover = null;

  function draw() {
    const w = canvas.clientWidth, ht = canvas.clientHeight, dpr = devicePixelRatio;
    if (!w) return;
    canvas.width = w * dpr;
    canvas.height = ht * dpr;
    const c = canvas.getContext("2d"), css = getComputedStyle(canvas), x = (i) => w - ((data.length - 1 - i) * w) / (KEEP - 1), y = (v) => ht - 2 - (v / max) * (ht - 6);
    c.scale(dpr, dpr);
    c.fillStyle = css.getPropertyValue("--line");
    c.fillRect(0, ht - 1, w, 1);
    if (data.length > 1) {
      c.beginPath();
      data.forEach((v, i) => (i ? c.lineTo(x(i), y(v)) : c.moveTo(x(i), y(v))));
      c.strokeStyle = c.fillStyle = css.getPropertyValue("--accent");
      c.lineWidth = 2;
      c.lineJoin = "round";
      c.stroke();
      c.lineTo(w, ht);
      c.lineTo(x(0), ht);
      c.globalAlpha = 0.14;
      c.fill();
      c.globalAlpha = 1;
    }
    const i = hover === null ? -1 : Math.round(data.length - 1 - ((w - hover) * (KEEP - 1)) / w);
    tip.hidden = !(i >= 0 && i < data.length);
    note.hidden = !tip.hidden;
    if (!tip.hidden) {
      c.fillRect(x(i) - 0.5, 0, 1, ht);
      c.beginPath();
      c.arc(x(i), y(data[i]), 4, 0, 7);
      c.fill();
      tip.textContent = `${format(data[i])}, ${((data.length - 1 - i) * EVERY) / 1000} s ago`;
    }
  }
  canvas.addEventListener("pointermove", (e) => { hover = e.offsetX; draw(); });
  canvas.addEventListener("pointerleave", () => { hover = null; draw(); });
  return {
    el, draw,
    push(v, text, fixedMax) {
      data.push(v);
      if (data.length > KEEP) data.shift();
      max = fixedMax ?? Math.max(1024, ...data);
      value.textContent = format(v);
      note.textContent = text;
      draw();
    },
  };
}

export function openMonitor(win) {
  const pct = (v) => `${v.toFixed(v < 10 ? 1 : 0)}%`, rate = (v) => `${bytes(Math.round(v))}/s`;
  const cpu = tile("CPU", pct), mem = tile("Memory", pct), rx = tile("Download", rate), tx = tile("Upload", rate);
  const disk = h("div", { class: "disk" });
  const filter = h("input", { type: "search", placeholder: "Filter processes", "aria-label": "Filter processes", oninput: () => drawRows() });
  const endBtn = h("button", { type: "button", disabled: true, onclick: () => end(false) }, "End process");
  const COLS = [["name", "Name"], ["pid", "PID"], ["user", "User"], ["cpu", "CPU"], ["rss", "Memory"]];
  let sort = "cpu", desc = true, rows = [], prev = null, prevAt = 0, picked = null, stopped = false, timer;
  const heads = COLS.map(([k, label]) => h("th", { scope: "col", class: k }, h("button", { type: "button", onclick: () => { desc = sort === k ? !desc : k === "cpu" || k === "rss"; sort = k; drawRows(); } }, label)));
  const tbody = h("tbody");
  win.body.classList.add("monitor-body");
  win.body.append(h("div", { class: "tiles" }, cpu.el, mem.el, rx.el, tx.el), disk,
    h("div", { class: "toolbar" }, filter, endBtn),
    h("div", { class: "table-wrap", tabindex: "0", role: "region", "aria-label": "Processes" }, h("table", {}, h("thead", {}, h("tr", {}, heads)), tbody)));

  function drawRows() {
    heads.forEach((th, i) => th.setAttribute("aria-sort", COLS[i][0] === sort ? (desc ? "descending" : "ascending") : "none"));
    const q = filter.value.toLowerCase();
    const list = rows.filter((p) => !q || `${p.name} ${p.cmd} ${p.pid} ${p.user}`.toLowerCase().includes(q))
      .sort((a, b) => (typeof a[sort] === "string" ? a[sort].localeCompare(b[sort]) : a[sort] - b[sort]) * (desc ? -1 : 1) || a.pid - b.pid);
    tbody.replaceChildren(...list.map((p) => h("tr", { data: { pid: p.pid }, "aria-selected": String(picked?.pid === p.pid), title: p.cmd || p.name },
      h("td", { class: "name" }, p.name), h("td", {}, String(p.pid)), h("td", {}, p.user), h("td", {}, pct(p.cpu)), h("td", {}, bytes(p.rss)))));
    endBtn.disabled = !picked;
  }

  const pick = (e) => {
    const tr = e.target.closest("tr");
    picked = rows.find((p) => p.pid === Number(tr?.dataset.pid)) ?? null;
    drawRows();
  };
  tbody.addEventListener("click", pick);
  tbody.addEventListener("contextmenu", (e) => {
    e.preventDefault();
    e.stopPropagation();
    pick(e);
    if (picked) menu(e.clientX, e.clientY, [{ label: "End process", run: () => end(false) }, { label: "Force quit…", danger: true, run: () => end(true) }]);
  });

  async function end(force) {
    const p = picked;
    const { button } = await ask({ title: `${force ? "Force quit" : "End"} “${p.name}” (${p.pid})?`, danger: true, text: force ? "It can’t save anything first." : "It is asked to stop. Unsaved work may be lost.", buttons: [["ok", force ? "Force quit" : "End process"]] });
    if (!button) return;
    api("POST", "/api/sys/kill", { pid: p.pid, start: p.start, force }).then(tick, report);
  }

  async function tick() {
    clearTimeout(timer);
    if (stopped) return;
    if (!win.min && !document.hidden) {
      try { show(await api("GET", "/api/sys")); } catch (err) {
        if (err.status === 501) return disk.replaceChildren(err.message);
      }
    }
    if (!stopped) timer = setTimeout(tick, EVERY);
  }

  function show(s) {
    if (stopped) return;
    const now = performance.now(), gap = (now - prevAt) / 1000;
    // After a pause or a reboot the old counters say nothing about now.
    const last = prev && gap < 30 && s.cpuTotal > prev.cpuTotal ? prev : null;
    const total = last ? s.cpuTotal - last.cpuTotal : 0;
    const ticks = new Map(last?.procs.map((p) => [`${p.pid}:${p.start}`, p.ticks]));
    rows = s.procs.map((p) => ({ ...p, cpu: total ? (100 * s.cores * Math.max(0, p.ticks - (ticks.get(`${p.pid}:${p.start}`) ?? p.ticks))) / total : 0 }));
    picked = picked && (rows.find((p) => p.pid === picked.pid && p.start === picked.start) ?? null);
    if (last) {
      cpu.push(Math.max(0, 100 * (1 - (s.cpuIdle - last.cpuIdle) / total)), `${s.cores} core${s.cores > 1 ? "s" : ""}, load ${s.load}`, 100);
      rx.push(Math.max(0, s.netRx - last.netRx) / gap, `${bytes(s.netRx)} since boot`);
      tx.push(Math.max(0, s.netTx - last.netTx) / gap, `${bytes(s.netTx)} since boot`);
    }
    const used = s.memTotal - s.memAvail, swap = s.swapTotal - s.swapFree;
    mem.push((100 * used) / s.memTotal, `${bytes(used)} of ${bytes(s.memTotal)}${swap ? `, swap ${bytes(swap)}` : ""}`, 100);
    const full = 1 - s.diskFree / s.diskTotal;
    disk.replaceChildren(h("span", {}, "Disk"), h("meter", { min: 0, max: 1, high: 0.9, optimum: 0, value: full, "aria-label": "Disk used" }), h("span", {}, `${bytes(s.diskFree)} free of ${bytes(s.diskTotal)}`), h("span", { class: "grow" }), h("span", {}, `Up ${duration(s.uptime)}`));
    prev = s;
    prevAt = now;
    drawRows();
  }

  const wake = () => { if (!document.hidden) tick(); };
  document.addEventListener("visibilitychange", wake);
  addEventListener("signed-in", wake);
  win.onResize = () => [cpu, mem, rx, tx].forEach((t) => t.draw());
  win.onClose = () => {
    stopped = true;
    clearTimeout(timer);
    document.removeEventListener("visibilitychange", wake);
    removeEventListener("signed-in", wake);
  };
  return tick();
}
