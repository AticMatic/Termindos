import { api, ask, h, prefs, toast } from "./ui.js";
import { save } from "./wm.js";

const EXITED = 4000, TAKEN = 4001;
const THEME = {
  background: "#17161f", foreground: "#e9e4da", cursor: "#f08a5d", cursorAccent: "#17161f", selectionBackground: "#5a4a5e",
  black: "#2a2835", red: "#f2777a", green: "#9ccc7c", yellow: "#f0c674", blue: "#7fb2e5", magenta: "#c9a0dc", cyan: "#7fcdc3", white: "#d9d3c7",
  brightBlack: "#7d7888", brightRed: "#ff9a9a", brightGreen: "#b9e29b", brightYellow: "#ffdd99", brightBlue: "#a5ccf2", brightMagenta: "#dcbcea", brightCyan: "#a3e4db", brightWhite: "#fffaf0",
};
const encoder = new TextEncoder();
let libs;

export async function openTerminal(win, args) {
  // A command to type once. Taken out of args first, so a reload never repeats it.
  let { run, enter } = args;
  delete args.run;
  delete args.enter;
  libs ??= Promise.all([import("/vendor/xterm.mjs"), import("/vendor/addon-fit.mjs"), import("/vendor/addon-webgl.mjs")]);
  const [{ Terminal }, { FitAddon }, { WebglAddon }] = await libs;

  const newShell = async () => {
    args.id = (await api("POST", "/api/term", { cwd: args.cwd ?? "" })).id;
    save();
  };
  if (!args.id || !(await api("GET", "/api/term")).some((t) => t.id === args.id)) await newShell();

  const host = h("div", { class: "term-host" });
  const banner = h("button", { class: "term-banner", type: "button", hidden: true, onclick: () => connect() });
  win.body.classList.add("term-body");
  win.body.append(host, banner);

  const term = new Terminal({
    fontFamily: 'ui-monospace, "SF Mono", Menlo, "Cascadia Mono", Consolas, "DejaVu Sans Mono", monospace',
    fontSize: prefs.fontSize, theme: THEME, cursorBlink: true, scrollback: 5000, macOptionIsMeta: true,
  });
  const fit = new FitAddon();
  term.loadAddon(fit);
  term.open(host);
  try { // GPU drawing where available, DOM drawing otherwise
    const gl = new WebglAddon();
    gl.onContextLoss(() => gl.dispose());
    term.loadAddon(gl);
  } catch { /* the built-in renderer is already active */ }

  let ws, live = false, closed = false, delay = 500, timer;

  const send = (data) => { if (live && ws.readyState === WebSocket.OPEN) ws.send(data); };
  const sendInput = (bytes) => { // stay below the server's message limit on big pastes
    for (let i = 0; i < bytes.length; i += 65536) send(bytes.subarray(i, i + 65536));
  };
  const sendSize = () => send(JSON.stringify({ rows: term.rows, cols: term.cols }));
  const resize = () => { if (host.clientWidth > 40 && host.clientHeight > 20) fit.fit(); };

  function connect() {
    clearTimeout(timer);
    if (closed) return;
    banner.hidden = true;
    live = false;
    const sock = ws = new WebSocket(`${location.origin.replace(/^http/, "ws")}/api/term/${args.id}/ws`);
    sock.binaryType = "arraybuffer";
    sock.onopen = () => term.reset();
    sock.onmessage = (e) => {
      if (typeof e.data !== "string") return term.write(new Uint8Array(e.data));
      term.write("", () => { // history is on screen; from now on input is real
        if (sock !== ws) return;
        live = true;
        delay = 500;
        resize();
        sendSize();
        if (run) {
          const text = encoder.encode(run + (enter ? "\r" : ""));
          run = null;
          setTimeout(() => sendInput(text), 500); // after the prompt, so it is not printed twice
        }
      });
    };
    sock.onclose = async (e) => {
      if (sock !== ws || closed) return;
      live = false;
      if (e.code === EXITED) return win.destroy();
      if (e.code === TAKEN) return show("This terminal is open in another window. Click to use it here.");
      show("Reconnecting…");
      try {
        const alive = (await api("GET", "/api/term")).some((t) => t.id === args.id);
        if (sock !== ws || closed) return;
        if (!alive) {
          await newShell();
          toast("The server restarted, so this is a new shell.");
        }
      } catch (err) {
        if (err.status === 401) return; // "signed-in" reconnects
      }
      timer = setTimeout(connect, delay);
      delay = Math.min(delay * 2, 15000);
    };
  }
  const show = (text) => { banner.textContent = text; banner.hidden = false; };

  term.onData((d) => sendInput(encoder.encode(d)));
  term.onBinary((d) => sendInput(Uint8Array.from(d, (c) => c.charCodeAt(0))));
  term.onResize(sendSize);
  term.onTitleChange((t) => {
    win.setTitle(t || "Terminal");
    win.el.classList.toggle("as-root", t.startsWith("root@")); // the shell's own title, so it also clears after "exit"
  });
  term.attachCustomKeyEventHandler((e) => {
    if (e.type !== "keydown" || !e.ctrlKey || e.altKey || e.metaKey) return true;
    if (e.code === "KeyC" && (e.shiftKey || term.hasSelection())) {
      if (term.hasSelection()) navigator.clipboard?.writeText(term.getSelection());
      term.clearSelection();
      e.preventDefault();
      return false;
    }
    return e.code !== "KeyV"; // let the browser paste instead of sending ^V
  });

  const reconnectNow = () => { if (ws.readyState > WebSocket.OPEN && banner.textContent.startsWith("Reconnecting")) { delay = 500; connect(); } };
  const applyPrefs = () => { term.options.fontSize = prefs.fontSize; resize(); };
  addEventListener("signed-in", reconnectNow);
  addEventListener("online", reconnectNow);
  addEventListener("prefs", applyPrefs);

  win.onResize = resize;
  win.onFocus = () => term.focus();
  win.beforeClose = async () => {
    let busy = false;
    try { busy = (await api("GET", "/api/term")).find((t) => t.id === args.id)?.busy; } catch { /* closing anyway */ }
    if (busy) {
      const { button } = await ask({
        title: "A program is still running", danger: true,
        text: "Closing stops it. Keep it running to reopen this terminal later from the Terminal icon’s menu.",
        buttons: [["keep", "Keep running"], ["stop", "Stop and close"]],
      });
      if (!button) return false;
      if (button === "keep") return true;
    }
    api("DELETE", `/api/term/${args.id}`).catch(() => {});
    return true;
  };
  win.onClose = () => {
    closed = true;
    clearTimeout(timer);
    removeEventListener("signed-in", reconnectNow);
    removeEventListener("online", reconnectNow);
    removeEventListener("prefs", applyPrefs);
    ws.close();
    term.dispose();
  };

  resize();
  connect();
  if (!win.min) term.focus();
}
