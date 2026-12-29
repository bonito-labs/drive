/**
 * What tells files of the same name apart: their folders without what they share at the start and at the end.
 * @param {{name: string, path: string}[]} files
 * @returns {Map<string, string>} by path, only for names that occur more than once
 */
export function placesApart(files) {
  const named = new Map();
  for (const { name, path } of files) named.set(name, (named.get(name) ?? new Set()).add(path));
  const out = new Map();
  for (const paths of named.values()) {
    if (paths.size < 2) continue;
    const folders = [...paths].map((path) => path.split("/").slice(0, -1));
    const shortest = Math.min(...folders.map((folder) => folder.length));
    const same = (at) => folders.every((folder) => folder.at(at) === folders[0].at(at));
    let start = 0, end = 0;
    while (start < shortest && same(start)) start++;
    while (end < shortest - start && same(-1 - end)) end++;
    const label = (folder) => folder.slice(start, folder.length - end).join("/") || folder.at(-1) || "";
    let labels = folders.map(label);
    // The fallback for an empty middle can match another folder, as in docs/ and docs/docs/.
    if (new Set(labels).size < labels.length) {
      if (start) start--;
      else end--;
      labels = folders.map(label);
    }
    [...paths].forEach((path, i) => out.set(path, labels[i]));
  }
  return out;
}

// Clip the longer shared edge. The isolated name keeps its own reading order.
function keepEnd(label, others) {
  let start = others, end = others;
  for (let i = 0; i < label.length && start.length && end.length; i++) {
    start = start.filter((other) => label[i] === other[i]);
    end = end.filter((other) => label.at(-1 - i) === other.at(-1 - i));
  }
  return start.length > 0 && !end.length;
}

/** Use the smallest useful parent label in short lists, including a drive-root entry. */
export function placeHints(entries, drive) {
  const apart = placesApart(entries);
  return (entry) => {
    if (!apart.has(entry.path)) return {};
    const others = entries.filter((other) => other !== entry && other.name === entry.name)
      .map((other) => apart.get(other.path) || drive);
    const text = apart.get(entry.path) || (others.includes(drive) ? drive + "/" : drive);
    return { text, dir: keepEnd(text, others) ? "rtl" : undefined };
  };
}
