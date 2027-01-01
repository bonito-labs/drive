import { useState } from "./html.js";
import { plural } from "./format.js";
import { moveEntries } from "./actions.js";
import { collect } from "./upload.js";
import { toast, toastError } from "./ui.js";

/* Dragging entries between folders, files in from the computer, and files out to it. */

const DRAG = "application/x-bonito-entries";

const dragged = new WeakMap();

// Only for a folder the page shows without knowing which entry it is.
async function folderAt(store, path) {
  const folder = await store.api.stat(path);
  if (folder?.kind === "file") throw new Error("A file replaced that folder. Choose another folder.");
  if (!folder?.id || folder.kind !== "folder" || folder.deleted) throw new Error("The destination folder changed. Look at the drive again.");
  return folder.id;
}

/** Puts dropped or picked files into a folder. */
export async function uploadTo(store, folder, source, folderID) {
  try {
    // Looked up now, not when the upload's turn comes: by then the path may name another folder.
    const [found, id] = await Promise.all([collect(source), folder ? folderID || folderAt(store, folder) : undefined]);
    if (found.files.length || found.folders.length) store.uploads.add(folder, found, id);
    if (found.left.length) toast(`Left out ${plural(found.left.length, "item")} that should stay on your computer, such as ${found.left[0].split("/").at(-1)}.`);
    if (found.unreadable?.length) toast(`Your browser could not read ${plural(found.unreadable.length, "item")}. Try dropping them again.`, { tone: "error" });
  } catch (error) {
    toastError(error);
  }
}

const hasFiles = (event) => event.dataTransfer?.types.includes("Files");
const hasEntries = (event) => event.dataTransfer?.types.includes(DRAG);

async function dropEntries(store, path, folderID) {
  const { entries, targets } = dragged.get(store);
  dragged.delete(store);
  let id = path ? targets.get(path) ?? folderID : "root";
  if (!id) id = await folderAt(store, path);
  await moveEntries(store, entries.filter((entry) => entry.path !== path), path, id);
}

/** Makes an element accept entries dragged onto a folder, and files from the computer. */
export function useDropFolder(store, path, folderID) {
  const [over, setOver] = useState(false);
  if (!store.info.write) return [false, {}];
  // Some WebKit ports strip custom types while crossing rows. Resolve an
  // internal move only against the drag started here, never from text in
  // the transfer. An outside file drop must keep its upload behavior.
  const internal = (event) => {
    const active = dragged.get(store);
    if (!active) return false;
    if (hasEntries(event)) return true;
    return active.source.isConnected && !hasFiles(event) && event.dataTransfer?.types.includes("text/plain");
  };
  const accepts = (event) => internal(event) || (!hasEntries(event) && hasFiles(event));
  return [over, {
    onDragOver: (event) => {
      if (!accepts(event)) return;
      event.preventDefault();
      event.stopPropagation();
      // A live update can replace the row under the pointer before the drop.
      if (internal(event) && folderID) {
        const { targets } = dragged.get(store);
        if (!targets.has(path)) targets.set(path, folderID);
      }
      event.dataTransfer.dropEffect = internal(event) ? "move" : "copy";
      setOver(true);
    },
    onDragLeave: () => setOver(false),
    onDrop: (event) => {
      setOver(false);
      if (!accepts(event)) return;
      event.preventDefault();
      event.stopPropagation();
      if (internal(event)) dropEntries(store, path, folderID).catch(toastError);
      else {
        const { items, files } = event.dataTransfer;
        uploadTo(store, path, items?.length ? items : files, folderID);
      }
    },
  }];
}

/** Starts a drag of these entries. One file can also be dropped outside the window, where the browser allows that. */
export function startDrag(store, event, entries) {
  const [one] = entries;
  event.dataTransfer.effectAllowed = "copyMove";
  if (store.info.write) {
    const source = event.currentTarget;
    dragged.set(store, { source, entries, targets: new Map() });
    source.dataset.dragging = "";
    source.addEventListener("dragend", () => {
      delete source.dataset.dragging;
      dragged.delete(store);
    }, { once: true });
    event.dataTransfer.setData(DRAG, "");
  }
  if (entries.length === 1 && one.kind === "file") {
    const url = new URL(store.api.fileURL(one.path, { rev: one.rev, id: one.id, download: true }), location.href).href;
    event.dataTransfer.setData("DownloadURL", `application/octet-stream:${one.name.replaceAll(":", "-")}:${url}`);
  }
}
