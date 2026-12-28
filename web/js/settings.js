import { linkEditor } from "./links.js";
import { newVersion, updateNow, whatsNew } from "./update.js";
import { api, ask, duration, h, prefs, report, setPref } from "./ui.js";

export const WALLPAPERS = [["dusk", "Dusk"], ["glacier", "Glacier"], ["night", "Night"]];

export function openSettings(win, me, signOut) {
  const choice = (key, options) => h("div", { class: "choices", role: "radiogroup", "aria-label": key },
    options.map(([value, label, art]) => h("label", { class: art ? "swatch" : null },
      h("input", { type: "radio", name: `${win.uid}-${key}`, value, checked: prefs[key] === value, onchange: () => setPref(key, value) }),
      art && h("img", { src: art, alt: "" }), label)));
  const row = (label, control) => h("div", { class: "row" }, h("span", {}, label), control);
  const size = h("output", {}, `${prefs.fontSize} px`);
  const updateState = h("span", {}, "Checking for updates…"), updateButtons = h("span");
  const about = h("dl", {}, h("dt", {}, "Termindos"), h("dd", {}, me.version), h("dt", {}, "Signed in as"), h("dd", {}, `${me.user}@${me.host}`),
    h("dt", {}, "Admin rights"), h("dd", {}, { root: "Full, this desktop runs as root", sudo: "Yes, with sudo in a terminal" }[me.admin] ?? "No, this user is not in the sudo group"));

  win.body.classList.add("settings-body");
  win.body.append(
    h("h2", {}, "Appearance"),
    row("Layout", choice("layout", [["dock", "Dock"], ["taskbar", "Taskbar"]])),
    row("Theme", choice("theme", [["auto", "Automatic"], ["light", "Light"], ["dark", "Dark"]])),
    row("Wallpaper", choice("wallpaper", WALLPAPERS.map(([id, label]) => [id, label, `/wallpapers/${id}.svg`]))),
    row("Terminal text size", h("span", { class: "range" }, h("input", { type: "range", min: 10, max: 24, value: prefs.fontSize, "aria-label": "Terminal text size", oninput: (e) => { setPref("fontSize", Number(e.target.value)); size.textContent = `${prefs.fontSize} px`; } }), size)),
    h("h2", {}, "Control panels and links"),
    h("p", {}, "Panels found on this server and links you add get an icon on the desktop. If a panel doesn’t open, correct its address here. These settings are kept in this browser."),
    linkEditor(),
    h("h2", {}, "Security"),
    h("p", {}, "To change the password or two-factor secret, run ", h("code", {}, "termindos setup"), " in a terminal. It signs out every device."),
    row("Sign out on every device", h("button", { type: "button", onclick: async () => {
      const { button } = await ask({ title: "Sign out everywhere?", text: "Open terminals keep running on the server.", buttons: [["ok", "Sign out"]] });
      if (button) signOut(true);
    } }, "Sign out everywhere")),
    h("h2", {}, "About"), row(updateState, updateButtons), about);

  newVersion().then((v) => {
    updateState.textContent = v ? `Termindos ${v} is available` : me.version === "dev" ? "Built from source, so updates are not checked" : "Termindos is up to date";
    if (v) updateButtons.append(h("button", { type: "button", onclick: whatsNew }, "What’s new"), " ", h("button", { type: "button", class: "primary", onclick: () => updateNow(v) }, "Update"));
  }, (err) => { updateState.textContent = err.message; });

  api("GET", "/api/sys").then((s) => {
    for (const [k, v] of [["System", s.os], ["Kernel", s.kernel], ["Processors", String(s.cores)], ["Uptime", duration(s.uptime)]]) about.append(h("dt", {}, k), h("dd", {}, v));
  }, (err) => { if (err.status !== 501) report(err); });
}
