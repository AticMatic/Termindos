import { adminHelp, api, ask, h, menu, report } from "./ui.js";
import { launch } from "./wm.js";

const INSTALL = "https://raw.githubusercontent.com/AticMatic/Termindos/main/install.sh";
const RIGHTS = { root: "Admin rights: full, runs as root", sudo: "Admin rights: yes, with sudo" };

/** The menu behind the user's name: who you are, what you may do, and how to become someone else. */
export async function userMenu(anchor, lock) {
  const r = anchor.getBoundingClientRect();
  let me;
  try { me = await api("GET", "/api/me"); } catch (err) { return report(err); } // fresh: rights change with a restart
  const { user, admin } = me;
  const others = me.users.filter((u) => u !== user && u !== "root");

  // sudo asks for this user's password, su for the other user's. Root needs neither.
  const open = (name) => launch("terminal", { enter: true, run: admin === "sudo" ? `sudo -iu ${name}` : `su - ${name}` });

  async function openRoot() {
    if (!admin) {
      const { button } = await ask({ title: "Open a terminal as root", buttons: [["ok", "Open terminal"]],
        text: `${user} has no admin rights, so this asks for root’s own password. Many servers have none; then turn on admin rights for ${user} instead.` });
      if (!button) return;
    }
    open("root");
  }

  const help = () => ask({ title: `Admin rights for ${user}`, text: adminHelp(user) });
  const change = () => ask({ title: "Change whose desktop this is", text: [
    `Files, Git and every app now act as ${user}. To move the whole desktop to another user, log in to the server over SSH and run this with their name:`,
    h("code", { class: "commands" }, `curl -fsSLO ${INSTALL}\nsudo bash install.sh --user NAME`),
    `Users on this server: ${me.users.join(", ")}. Each user has their own Termindos password and two-factor code. The change closes open terminals.`] });

  const items = [
    { info: `Signed in as ${user}` },
    { info: RIGHTS[admin] ?? "Admin rights: none" },
    !admin && { label: "Turn on admin rights…", run: help },
    null,
    admin !== "root" && { label: admin ? "Open terminal as root" : "Open terminal as root…", run: openRoot },
    others.length && { label: "Open terminal as another user…", run: () => menu(r.left, y, others.map((u) => ({ label: u, run: () => open(u) }))) },
    (admin !== "root" || others.length) && { info: "Only that terminal switches. Files, Git and the Editor stay as they are." },
    null,
    { label: "Change whose desktop this is…", run: change },
    { label: "Lock", run: lock },
  ].filter((it) => it === null || it).filter((it, i, all) => it || all[i - 1]); // no double dividers
  const y = r.top > innerHeight / 2 ? r.top - 8 - 34 * items.length : r.bottom + 4;
  menu(r.left, y, items);
}
