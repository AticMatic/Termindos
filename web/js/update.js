import { api, ask, h, prefs, report, setPref, toast } from "./ui.js";
import { launch } from "./wm.js";

const NOTES = "https://github.com/AticMatic/Termindos/releases/latest";

/** Resolves to the version an update would install, or "". */
export const newVersion = async () => (await api("GET", "/api/update")).version;

export const whatsNew = () => open(NOTES, "_blank", "noopener");

export async function updateNow(version) {
  try {
    const { user, admin } = await api("GET", "/api/me"); // fresh: rights change with a restart
    if (!admin) {
      return void await ask({ title: `${user} has no admin rights`, text: ["Updating needs them. Log in to the server over SSH as root and run:", h("code", { class: "commands" }, "termindos update")] });
    }
    const { button } = await ask({ title: `Update to Termindos ${version}?`, danger: true, buttons: [["ok", "Update"]],
      text: "This closes every open terminal and stops what runs in them. Save your open files first. Afterwards you sign in again. If the new version doesn’t start, the old one comes back." });
    // The full path, because sudo does not search /usr/local/bin on every system.
    if (button) launch("terminal", { run: `${admin === "root" ? "" : "sudo "}/usr/local/bin/termindos update`, enter: true });
  } catch (err) { report(err); }
}

let note = null;

/** Tells about a new version, until the user chooses Later for it. Settings keeps showing it. */
export async function noticeUpdate() {
  const version = await newVersion().catch(() => ""); // offline servers should not nag
  if (!version || version === prefs.skipUpdate) return;
  note?.close();
  note = toast(`Termindos ${version} is available.`, { sticky: true, buttons: [
    ["Update", () => { note.close(); updateNow(version); }], ["What’s new", whatsNew],
    ["Later", () => { note.close(); setPref("skipUpdate", version); }]] });
}
