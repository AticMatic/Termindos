// Control panels found on the server, plus links the user added.
import { api, h, prefs, setPref } from "./ui.js";

let panels = [];
export async function findPanels() {
  try { panels = (await api("GET", "/api/places")).panels; } catch { return; } // the desktop works without them
  dispatchEvent(new Event("panels"));
  dispatchEvent(new Event("prefs"));
}

/** Every link as { id, name, url, hidden, found }; saved changes win over what was detected. */
export function links() {
  const saved = prefs.links;
  const found = panels.map((p) => ({ id: p.id, name: p.name, url: `${p.scheme}://${location.hostname}:${p.port}/`, hidden: false, ...saved[p.id], found: true }));
  const ids = new Set(found.map((p) => p.id));
  return [...found, ...Object.entries(saved).filter(([id, l]) => !ids.has(id) && l.own).map(([id, l]) => ({ id, ...l }))];
}

export function webURL(text) {
  try {
    const u = new URL(/^[a-z][a-z0-9+.-]*:\/\//i.test(text) ? text : `https://${text}`);
    return u.protocol === "https:" || u.protocol === "http:" ? u.href : null;
  } catch { return null; }
}

export const openLink = (l) => { const url = webURL(l.url); if (url) open(url, "_blank", "noopener,noreferrer"); };

const change = (id, part) => setPref("links", { ...prefs.links, [id]: { ...prefs.links[id], ...part } });

/** The editor shown in Settings. */
export function linkEditor() {
  const box = h("div", { class: "link-editor" });
  const row = (l) => {
    const name = h("input", { type: "text", value: l.name, "aria-label": "Name", placeholder: "Name", onchange: () => { if (name.value.trim()) change(l.id, { name: name.value.trim() }); else name.value = l.name; } });
    const url = h("input", { type: "text", class: "url", value: l.url, "aria-label": `Address of ${l.name || "link"}`, placeholder: "https://example.com:8443", spellcheck: "false", onchange: () => {
      const ok = webURL(url.value.trim());
      url.setCustomValidity(ok ? "" : "Enter a web address that starts with http:// or https://");
      if (ok) { url.value = ok; change(l.id, { url: ok }); } else url.reportValidity();
    } });
    return h("div", { class: "link-row" }, name, url, h("button", { type: "button", onclick: () => {
      if (l.found) change(l.id, { hidden: !l.hidden });
      else { const rest = { ...prefs.links }; delete rest[l.id]; setPref("links", rest); }
      draw();
    } }, !l.found ? "Remove" : l.hidden ? "Show" : "Hide"));
  };
  const draw = () => {
    const all = links();
    box.replaceChildren(...all.map(row), h("button", { type: "button", onclick: () => {
      change(`own-${Date.now()}`, { own: true, name: "New link", url: "" });
      draw();
      box.querySelector(".link-row:last-of-type input").select();
    } }, "Add link"));
  };
  draw();
  addEventListener("panels", draw, { once: true }); // Settings can be restored before they are known
  return box;
}
