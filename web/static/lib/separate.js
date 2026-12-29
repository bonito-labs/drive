// Only a link from a notice identifies a pair. Paths, text and revisions may all change.
const LIMIT = 12;
export function separateIDs(path) {
  const match = /^separate\/([\w-]{1,128})\/([\w-]{1,128})$/.exec(path);
  return match && match[1] !== match[2] ? match.slice(1) : null;
}

export function reminders(user, drive) {
  const key = `bonito.separate/${encodeURIComponent(user)}/${encodeURIComponent(drive)}`;
  const read = () => {
    const saved = JSON.parse(localStorage.getItem(key));
    return Array.isArray(saved) ? [...new Set(saved.filter((path) => typeof path === "string" && separateIDs(path)))].slice(0, LIMIT) : [];
  };
  let paths = [];
  let stored = true;
  try { paths = read(); } catch { /* Storage may be blocked or corrupt. */ }
  return {
    paths,
    update(path, keep) {
      // Another tab may have changed the list since this page read it.
      if (stored) try { paths = read(); } catch { /* Keep the list in memory. */ }
      paths = paths.filter((other) => other !== path);
      if (keep && separateIDs(path)) paths = [path, ...paths].slice(0, LIMIT);
      try { localStorage.setItem(key, JSON.stringify(paths)); } catch { stored = false; }
      return paths;
    },
  };
}

export async function readSeparate(api, path, signal) {
  return Promise.all(separateIDs(path).map(async (id) => {
    try {
      const entry = await api.statID(id, signal);
      if (entry.id !== id || entry.kind !== "file") throw new Error("This link needs two files.");
      return entry.deleted ? null : entry;
    } catch (error) {
      if (error.code === "not_found") return null;
      throw error;
    }
  }));
}

/** What the Mac app hears. It keeps a reminder of a revision that was not on this page.
 * `seq` is the drive's revision from before a gone file was looked for, so one that returns later is above it. */
export function reviewed(drive, path, files, seq) {
  const [moved_id, id] = separateIDs(path);
  const [moved_rev, rev] = files.map((file) => file ? file.rev : seq);
  if (![moved_rev, rev].every((n) => Number.isSafeInteger(n) && n >= 0)) {
    throw new Error("Could not check both revisions. Try again.");
  }
  return { drive, moved_id, id, moved_rev, rev };
}

export function sameFiles(before, after) {
  return before.every((entry, i) => entry?.id === after[i]?.id && entry?.rev === after[i]?.rev && entry?.path === after[i]?.path);
}
