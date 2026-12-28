import { api, h, prefs, setPref, toast } from "./ui.js";

/** Where new repositories go: the folder used last, or ~/Projects. */
export const cloneFolder = (home) => prefs.gitFolder || `${home}/Projects`;

/** Accepts "~/work" as people type it. Returns null if it is not a full path. */
export function fullPath(text, home) {
  const path = text.trim().replace(/^~(?=\/|$)/, home);
  return path.startsWith("/") ? path : null;
}

/** Clones on the server, shows the progress, and resolves to the new folder. */
export async function cloneRepo(url, folder) {
  const { id } = await api("POST", "/api/git/clone", { url, folder });
  setPref("gitFolder", folder);
  const note = toast("Cloning…", { sticky: true });
  try {
    for (;;) {
      await new Promise((r) => setTimeout(r, 700));
      let job;
      try { job = await api("GET", `/api/git/clone?id=${id}`); } catch (err) {
        if (err.status === 0 || err.status === 401) continue; // the clone goes on without us
        throw err;
      }
      if (job.error) throw new Error(job.error);
      if (job.done) { toast("Cloned"); return job.path; }
      if (job.progress) note.update(job.progress);
    }
  } finally { note.close(); }
}

export const field = (label, control) => h("label", { class: "field" }, h("span", {}, label), control);
