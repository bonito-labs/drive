"""A drive, a change being built, a watch and the account around them."""

from __future__ import annotations

import builtins
import contextlib
import dataclasses
import http.client
import itertools
import json
import os
import random
import secrets
import socket
import stat
import threading
import time
import unicodedata
from collections.abc import Iterator, Sequence
from datetime import datetime, timedelta
from types import TracebackType
from typing import Any
from urllib.parse import quote

from ._errors import (
    AppendUnconfirmed, BonitoError, DriveReset, Forbidden, Internal, Invalid, KeyReused, MissingBlocks,
    NotFound, RateLimited, Stale, TooLarge, Unavailable,
)
from ._files import MAX_INLINE, FileReader, Manifest, Source, save, store
from ._http import Client, UnexpectedReply, hang_up
from ._textedit import replace
from ._types import (
    Acceptance, Commit, Committed, DraftReview, DriveInfo, Entry, Event, Found, Gone, HeldDetail, Hold, HoldResult,
    Match, Me, NewToken, OnConflict, Origin, Token, UndoPreview, UndoResult, Written, parse, parse_origin,
)

# The server sends a heartbeat every 15 s, so this much silence means the stream is dead.
SILENCE = 45.0
MAX_EDIT = 32 << 20
APPEND_PATIENCE = 20.0
# The server's maxCommit. It answers a longer request without reading it, and
# that answer can be lost with the connection, so such a request is not sent.
MAX_COMMIT = 32 << 20
MAX_PAGE = 1000  # the most the server returns at once
_NONBLOCK = getattr(os, "O_NONBLOCK", 0)  # POSIX only


def _nonblocking(path: str, flags: int) -> int:
    return os.open(path, flags | _NONBLOCK)  # opening a pipe with no writer would wait for one


def _segment(value: str) -> str:
    # The server would clean away "." and "..".
    return value.replace(".", "%2E") if value in (".", "..") else quote(value, safe="")


def _source(data: str | bytes) -> Source:
    try:
        raw = data.encode() if isinstance(data, str) else bytes(data)
    except UnicodeError:
        raise Invalid("The text is not valid Unicode. Pass bytes to write it as it is.") from None
    return Source(raw, len(raw))


def _nfc(path: str) -> str:
    """Compare names as the server does, preserving wire spelling for retries."""
    return unicodedata.normalize("NFC", path)


def _text(data: bytes, path: str) -> str:
    try:
        return data.decode()
    except UnicodeError:
        raise Invalid(f"{path} is not UTF-8 text. Use read_bytes and write.") from None


def _append_batch(lines: str | bytes) -> bytes:
    invalid = "Give one or more lines of UTF-8 text."
    if not isinstance(lines, (str, bytes)) or not lines:
        raise Invalid(invalid)
    try:
        if isinstance(lines, str):
            lines = lines.encode()
        else:
            lines.decode()
    except UnicodeError:
        raise Invalid(invalid) from None
    if b"\0" in lines:
        raise Invalid(invalid)
    if not lines.endswith(b"\n"):
        lines += b"\n"
    if len(lines) > MAX_INLINE:
        raise TooLarge(f"Append at most {MAX_INLINE} bytes at a time, including the final newline.")
    return lines


def _draft_selection(review: DraftReview, paths: Sequence[str | Entry]) -> list[str]:
    """Map both sides of moves and exact reviewed entries to ids in review order."""
    names: set[str] = set()
    exact: set[Entry] = set()
    for item in paths:
        if isinstance(item, Entry):
            exact.add(item)
        elif isinstance(item, str) and item.strip():
            names.add(_nfc(item))
        else:
            raise Invalid("Choose a nonempty path or an Entry from the review.")

    only = []
    found: set[str] = set()
    for change in review.changed:
        picked = change.entry in exact
        exact.discard(change.entry)
        for side in (change.entry, change.was):
            path = side.path if side else ""
            while names and path:
                if path in names:
                    picked = True
                    found.add(path)
                path = path.rpartition("/")[0]
        if picked:
            only.append(change.entry.id)
    if exact:
        raise Stale("An entry does not match this review. Review the draft again.")
    if missing := names - found:
        raise NotFound(f"Nothing at {min(missing)!r} differs from the drive in this review.")
    if not only:  # the server interprets an empty list as the entire draft
        raise Invalid("Choose at least one reviewed change.")
    _check_draft_moves(review, set(only))
    return only


def _check_draft_moves(review: DraftReview, chosen: set[str]) -> None:
    # An edit can keep both its path and parent id after a higher folder
    # is replaced. Older servers may save it under the wrong path if only
    # some moves are accepted. Check the moves that make room for it too.
    folders = {c.entry.path: c for c in review.changed if c.entry.kind == "folder" and c.kind != "delete"}
    if not folders:
        return
    pending = [c for c in review.changed if c.kind == "put" and c.entry.id in chosen and c.was and not c.conflict
               and c.entry.parent == c.was.parent and c.entry.name == c.was.name]
    if not pending:
        return

    def place(entry: Entry) -> tuple[str, str]:
        # Match names.Fold on the server, including decomposed accents.
        folded = unicodedata.normalize("NFD", entry.name).casefold()
        return entry.parent, unicodedata.normalize("NFD", folded)

    before = {place(c.was): c for c in review.changed if c.was}
    seen: set[str] = set()
    while pending:
        change = pending.pop()
        entry = change.entry
        if entry.id in seen:
            continue
        seen.add(entry.id)
        if change.was and entry.id not in chosen:
            raise Invalid(f"An edit needs the change to {change.was.path!r}. Select that change too or omit the edit.")
        if change.conflict:
            raise Invalid(f"Resolve the conflict at {entry.path!r} before accepting the edit that needs this move.")
        if change.kind == "delete":
            # The server keeps a folder if something moved out of it stays behind.
            if entry.kind == "folder":
                pending.extend(c for c in review.changed if c.kind != "delete" and c.was
                               and c.was.path.startswith(entry.path + "/"))
            continue
        occupant = before.get(place(entry))
        if occupant and occupant.entry.id != entry.id:
            pending.append(occupant)
        path = entry.path.rpartition("/")[0]
        while path and path not in folders:
            path = path.rpartition("/")[0]
        if path:
            pending.append(folders[path])


def _undo_selection(
    seqs: Sequence[int], session: str, user: str, label: str, since: datetime | None, folder: str,
) -> dict[str, Any]:
    if not isinstance(seqs, Sequence) or isinstance(seqs, (str, bytes)):
        raise Invalid("Pass commit numbers as a sequence of positive whole numbers.")
    numbers = list(seqs)
    if any(type(seq) is not int or seq <= 0 for seq in numbers):
        raise Invalid("Commit numbers must be positive whole numbers.")
    if not numbers and not session and not user and not label:
        raise Invalid("Say which commits, session or person to undo.")
    selection: dict[str, Any] = {}
    if numbers:
        selection["seqs"] = numbers
    if since is not None:
        if since.utcoffset() is None:
            raise Invalid("since must include a timezone.")
        selection["since"] = since.isoformat()
    for key, value in (("session", session), ("user", user), ("label", label), ("folder", folder)):
        if value:
            selection[key] = value
    return selection


class Drive:
    """One drive as one token may use it. Safe to use from several threads.

    A path uses forward slashes and has no leading slash. An Entry selects
    its own revision, except that edit follows its latest text and history
    follows all its revisions. A path with an explicit base checks the revision
    at that path. Files changed together can share a revision. Pass an Entry
    to write, upload, edit, append, move or delete the exact file you saw.
    """

    def __init__(self, client: Client, info: DriveInfo) -> None:
        self._client = client
        self.id, self.name = info.id, info.name
        self._parent = info.draft
        self._epoch = info.epoch
        self._legacy_pages = False  # a hint only, each page is checked when read
        self._at = "/v1/drives/" + _segment(info.id)

    def __repr__(self) -> str:
        return f"<Drive {self.name!r} on {self._client.host}>"

    def __enter__(self) -> Drive:
        return self

    def __exit__(self, *_: object) -> None:
        self.close()

    def close(self) -> None:
        """Close idle connections. The drive can still be used afterwards."""
        self._client.close()

    def _get(self, what: str, query: dict[str, Any] | None = None) -> Any:
        return self._client.json("GET", self._at + what, query)

    def info(self) -> DriveInfo:
        return parse(DriveInfo, self._get(""))

    # Reading

    def stat(self, path: str) -> Entry:
        # An empty path must be sent, not dropped like other empty values.
        target = "/stat" if path else "/stat?path="
        return parse(Entry, self._get(target, {"path": path}))

    def _manifest(self, file: str | Entry, rev: int | None) -> Manifest:
        entry = file if isinstance(file, Entry) else self.stat(file)
        if entry.kind != "file":
            raise Invalid(f"{entry.path} is a folder. Use list.")
        return Manifest(self._client, self._at, entry.id, entry.rev if rev is None else rev)

    def read_bytes(self, file: str | Entry, *, start: int = 0, length: int | None = None, rev: int | None = None) -> bytes:
        """The content, or length bytes from start. rev reads an earlier revision."""
        return self._manifest(file, rev).read(start, length)

    def read_text(self, file: str | Entry, *, rev: int | None = None) -> str:
        data = self.read_bytes(file, rev=rev)
        return _text(data, file.path if isinstance(file, Entry) else file)

    def open(self, file: str | Entry, *, rev: int | None = None) -> FileReader:
        """A seekable binary reader that stays on one revision."""
        return FileReader(self._manifest(file, rev))

    def download(self, file: str | Entry, local_path: str | os.PathLike[str], *, rev: int | None = None) -> Entry:
        """Save to a local file, replacing it only once all of it has arrived and checked."""
        manifest = self._manifest(file, rev)
        save(manifest, local_path)
        return manifest.entry

    def _snapshot(self, page: dict[str, Any]) -> tuple[str, int] | None:
        """The epoch and latest seq when the server read this page."""
        if "snapshot" not in page:
            self._legacy_pages = True
            return None
        stamp = page["snapshot"]
        if isinstance(stamp, dict):
            epoch, seq = stamp.get("epoch"), stamp.get("seq")
            if isinstance(epoch, str) and epoch.strip() and type(seq) is int and 0 <= seq < 1 << 63:
                self._legacy_pages = False
                return epoch, seq
        raise Invalid("The server returned an invalid page snapshot.")

    def list(self, folder: str = "", *, recursive: bool = False, glob: str = "", as_of: int = 0, deleted: bool = False) -> Iterator[Entry]:
        """Entries ordered by path. as_of lists an earlier seq. deleted lists the trash.

        By default the listing stays at one seq across pages, so moves do
        not skip or repeat entries. Access is checked on every page. Trash
        stays live. Use an existing seq for as_of. Older servers can include
        later writes between pages if you ask for a future seq. With stamped
        pages, the SDK caps it at the first page's seq and raises DriveReset
        if it detects a change of history between pages.
        """
        query: dict[str, Any] = {"folder": folder, "recursive": recursive, "glob": glob, "as_of": as_of, "deleted": deleted}
        previous = None
        while True:
            page = self._get("/entries", query)
            snapshot = self._snapshot(page)
            if "cursor" in query:
                if previous is None or snapshot is None:
                    if previous != snapshot:
                        raise DriveReset("Page snapshots changed during the listing. List the drive again.")
                elif previous[0] != snapshot[0] or previous[1] > snapshot[1]:
                    raise DriveReset("The drive history changed. Open the drive again and list it.")
            elif page.get("cursor") and not deleted:
                if snapshot is not None:
                    query["as_of"] = min(query["as_of"] or snapshot[1], snapshot[1])
                elif not query["as_of"]:
                    # Older servers only return a path cursor. Re-read at a known seq.
                    query["as_of"] = self.info().seq
                    continue
            previous = snapshot
            for entry in page["entries"] or []:
                yield parse(Entry, entry)
            if not page.get("cursor"):
                return
            query["cursor"] = page["cursor"]

    def _trashed(self, path: str, rev: int | None, id: str) -> Entry:
        """What a restore of path brings back. The rule is that of the command line: never guess."""
        page = self._get("/entries", {"deleted": True, "gone": path})
        if "gone" in page:
            gone = [parse(Gone, one) for one in page["gone"]]
        else:  # an older server cannot say what went with a folder
            path = _nfc(path)
            trash = list(self.list(recursive=True, deleted=True))
            here = sorted((e for e in trash if e.path == path), key=lambda e: -e.rev)
            above = max((e for e in trash if path.startswith(e.path + "/")), key=lambda e: e.rev, default=None)
            if above and (not here or above.rev >= here[0].rev):
                raise NotFound(
                    f"{path} may have been in {above.path} when that was deleted, and this server is too old to tell. "
                    "Restore that folder, or update the server.")
            gone = [Gone(e, e.rev, e.actor) for e in here]
        if not gone:
            raise NotFound(f"There is no {path}, and none in the trash.")
        if id:
            gone = [one for one in gone if one.entry.id == id]
            if not gone:
                raise NotFound(f"Nothing with the id {id} was deleted at {path}.")
            return gone[0].entry
        if rev:
            changed = {c["entry"]["id"] for c in self._get("/changes", {"after": rev - 1, "limit": 1})["changes"] or []
                       if c["seq"] == rev and not c["entry"].get("deleted")}
            gone = [one for one in gone if one.entry.id in changed]
            if not gone:
                raise NotFound(f"{path} has no version {rev}.")
            if len(gone) == 1:
                return gone[0].entry
        elif not gone[0].folder and (len(gone) == 1 or gone[1].seq != gone[0].seq):
            return gone[0].entry
        listed = []
        for one in gone[:5]:
            size = f"{one.entry.size} bytes" if one.entry.kind == "file" else "a folder"
            when = f" {one.time.astimezone():%Y-%m-%d %H:%M}" if one.time else ""
            folder = f" with {one.folder}" if one.folder else ""
            listed.append(f"{one.entry.id} ({size}, deleted{when} by {one.by.label or one.by.name} in commit {one.seq}{folder})")
        if len(gone) > 5:
            listed.append(f"and {len(gone) - 5} older")
        raise NotFound(f"{path} was deleted with a folder or more than once. Restore the folder, or one of these by its id: " + "; ".join(listed))

    def grep(
        self, pattern: str, *, literal: bool = False, ignore_case: bool = False,
        folder: str = "", glob: str = "", context: int = 0,
    ) -> Matches:
        """Lines of text files that match an RE2 pattern."""
        body = {"pattern": pattern, "literal": literal, "ignore_case": ignore_case, "folder": folder, "glob": glob, "context": context}
        return Matches(self, body)

    def search(self, query: str, *, folder: str = "", glob: str = "", limit: int = 10) -> Found:
        """The files that say most about some words, the best first.

        Words in "double quotes" must follow one another, and files with a
        -word are left out. Word, Excel, PowerPoint and PDF files are read too.
        """
        body = {"query": query, "folder": folder, "glob": glob, "limit": limit}
        return parse(Found, self._client.json("POST", self._at + "/search", body=body, repeatable=True))

    def history(self, path: str | Entry = "", *, id: str = "", user: str = "", session: str = "") -> Iterator[Event]:
        """Changes you can see, newest first. By default, show the whole drive.

        A path covers that name and everything below it, including files
        that reuse the name. Pass a file Entry to follow all its revisions
        across moves, deletion and restore. This is equivalent to
        history(id=entry.id). An explicit id must match the Entry.

        Example::

            order = drive.stat("orders/live.txt")
            # Later, another order may have taken its place.
            for event in drive.history(order):
                print(event.entry.rev, event.kind, event.entry.path)
        """
        if isinstance(path, Entry):
            if path.kind != "file" or not path.id:
                raise Invalid("Pass a file Entry with its id.")
            if id and id != path.id:
                raise Invalid("The id must match the Entry.")
            id, path = path.id, ""
        query: dict[str, Any] = {"path": path, "id": id, "user": user, "session": session}
        while True:
            page = self._get("/history", query)
            before = page.get("next")
            if page["more"] and (type(before) is not int or not 0 < before < query.get("before", 1 << 63)):
                raise Invalid("The server returned an invalid history cursor.")
            for change in page["changes"] or []:
                yield parse(Event, change)
            if not page["more"]:
                return
            query["before"] = before

    def inputs(self, file: str | Entry, *, rev: int | None = None) -> Origin:
        """What a file version was made from, and whether any recorded input changed.

        An Entry selects its own revision. A path selects the revision returned
        by stat. Pass rev to select a specific revision or rev=0 to ask about
        the latest content write to that file ID.

        Check origin.incomplete first. If the visible history cannot identify
        the original writer, origin.commit is None and origin.inputs is empty.
        In that case, origin.changed cannot tell you whether the file is current.

        Example::

            order = drive.write("orders/live/order.txt", "quantity: 400\\n").entry
            with drive.change("review order") as change:
                change.record_reads(order)
                change.write("orders/review.md", "400 copies\\n")
            origin = drive.inputs("orders/review.md")
            if origin.incomplete:
                print("Original writer and inputs are unknown.")
            elif origin.changed:
                for item in origin.inputs:
                    print(item.state, item.path or "a file you cannot see", item.rev)
        """
        if rev is not None and (type(rev) is not int or rev < 0):
            raise Invalid("rev must be a whole number.")
        entry = file if isinstance(file, Entry) else self.stat(file)
        if entry.kind != "file":
            raise Invalid(f"{entry.path} is a folder. Ask about a file.")
        if not entry.id or (rev is None and entry.rev <= 0):
            raise Invalid("Pass a file Entry with its id and revision.")
        selected = entry.rev if rev is None else rev
        return parse_origin(self._get("/inputs", {"id": entry.id, "rev": selected}))

    def changes(self, after: int = 0) -> Iterator[Event]:
        """Changes after a seq, oldest first.

        Zero starts in the current history, even on a Drive opened before a
        restore. A nonzero seq must belong to the history this Drive opened.
        The SDK checks each page before yielding its events. Later pages
        can include newer commits. A changed epoch or a seq ahead of the
        drive raises DriveReset. Open the drive again and list it. Across
        runs, save info().epoch with a seq and check it before resuming.
        A seq alone cannot identify its history.
        """
        for events, _ in self._changes(after):
            yield from events

    def _changes(self, after: int, *, watch: Watcher | None = None) -> Iterator[tuple[builtins.list[Event], int]]:
        """Feed pages. A watch starts at its own epoch, even when after is zero."""
        epoch = self._epoch if after else None
        seen, stamped = after, False
        if watch is not None:
            epoch = watch._epoch
            seen, stamped = max(after, watch._seen_seq), watch._stamped
        elif not after and self._legacy_pages:
            start = self.info()
            epoch, seen = start.epoch, start.seq
        while True:
            if watch is not None and watch._closed.is_set():
                return
            page = self._get("/changes", {"after": after})
            snapshot = self._snapshot(page)
            if snapshot is None:
                if stamped:
                    raise DriveReset("Page snapshots stopped during the read. Open the drive again and list it.")
                if watch is None:  # legacy watches check on each connection
                    info = self.info()
                    if epoch is None:
                        # First contact with an older server. Read again with a known epoch.
                        epoch, seen = info.epoch, info.seq
                        continue
                    snapshot = info.epoch, info.seq
            else:
                stamped = True
            if snapshot is not None:
                if (epoch is not None and snapshot[0] != epoch) or snapshot[1] < max(seen, page["next"]):
                    raise DriveReset("The drive history changed or the seq is ahead. Open the drive again and list it.")
                epoch, seen = snapshot
                if watch is not None:
                    watch._seen_seq, watch._stamped = seen, stamped
            after = page["next"]
            yield [parse(Event, change) for change in page["changes"] or []], after
            if not page["more"]:
                return

    def watch(self, after: int | None = None) -> Watcher:
        """Commits after a seq as they happen, the default being from now on.

        Iterating blocks and reconnects when the connection is lost. The
        watch records the epoch at creation and checks it before connecting
        or reconnecting to the event stream. A head that moves backwards
        raises DriveReset even if the last delivered commit still exists.
        With stamped pages, it also checks each page before yielding.
        If a server downgrade removes the stamps during a watch, it raises
        DriveReset even if the data is unchanged. On an older server that
        never sent stamps, a restore can go unnoticed until reconnection.

        To resume later, save the epoch with the last Commit's seq. Compare
        it with info().epoch before passing that seq to a new watch.
        A nonzero resume seq also requires the epoch from opening this drive.
        """
        return Watcher(self, after)

    # Writing

    def change(self, message: str = "", *, key: str = "") -> Change:
        """Several changes in one atomic commit. See Change."""
        return Change(self, message, key)

    def write(
        self, path: str | Entry, data: str | bytes, *, base: int | None = None,
        on_conflict: OnConflict = "refuse", exec: bool | None = None, message: str = "",
    ) -> Written:
        """Create a file, or replace the revision `base` of it.

        A path without base creates a file. If the path is taken, it raises
        Exists or, with on_conflict="copy", writes beside what is there.
        An Entry defaults to its own revision as base. With "merge" or
        "copy", the write follows that file if it has moved. If another
        file replaces it during the retry, check for a conflict copy
        before retrying an Unavailable error.
        """
        change = self.change(message)
        change.write(path, data, base=base, on_conflict=on_conflict, exec=exec)
        return change.commit().results[0]

    def upload(
        self, local_path: str | os.PathLike[str], path: str | Entry, *, base: int | None = None,
        on_conflict: OnConflict = "refuse", message: str = "",
    ) -> Written:
        """Write a local file in blocks, using its executable bit.

        Pass an Entry to update the file you read. As with write, the default
        refuses a move. With "merge" or "copy", the upload follows the file
        if it moves and can bring it back if it was deleted. A new upload
        reuses any blocks already on the drive.

        The upload reads the file twice to catch changes. If another program
        is still writing it, wait for the save to finish or upload a stable
        copy. Both reads could see the same unfinished file.
        """
        file = open(local_path, "rb", opener=_nonblocking)
        try:
            status = os.fstat(file.fileno())
            if not stat.S_ISREG(status.st_mode):  # a pipe has no size, so it would be saved as empty
                raise Invalid(f"{os.fspath(local_path)} is not a regular file. Read it and use write.")
            if _NONBLOCK and hasattr(os, "set_blocking"):
                os.set_blocking(file.fileno(), True)
            change = self.change(message)
            change._put(path, Source(file, status.st_size), base, on_conflict, bool(status.st_mode & 0o100))
            return change.commit().results[0]
        finally:
            # Closing a read-only source cannot undo a confirmed commit.
            with contextlib.suppress(OSError):
                file.close()

    def edit(self, path: str | Entry, old: str, new: str, *, all: bool = False, message: str = "") -> Written:
        """Replace exact text, which must occur once unless all is set.

        An Entry selects the latest text by id, even after a move. If someone
        changes the file, retry with its latest text. With a path, raise Stale
        if it no longer names the same file on retry.
        """
        def lookup() -> Entry:
            if not isinstance(path, Entry):
                return self.stat(path)
            current = parse(Entry, self._get("/stat", {"id": path.id}))
            if current.id != path.id:
                raise Stale(f"The server did not confirm the file you saw at {path.path}.")
            return current

        deadline = time.monotonic() + 60
        entry = lookup()
        while True:
            change = self.change(message)
            change._edit_entry(entry.path if isinstance(path, Entry) else path, entry, old, new, all)
            try:
                return change.commit().results[0]
            except Stale:
                if time.monotonic() > deadline:
                    raise
                time.sleep(random.random() * 0.05)
                # A folder swap can leave the same text and revision at path.
                current = None
                with contextlib.suppress(NotFound):
                    current = lookup()
                if current is None or current.id != entry.id:
                    raise
                entry = current

    def append(self, path: str | Entry, lines: str | bytes, *, message: str = "") -> Written:
        """Add independent UTF-8 rows to an existing empty or newline-terminated file.

        Each batch stays together. A final newline is added if missing. Retry
        only while the same file at the same path still starts with the text
        already read. After AppendUnconfirmed, do not resend the rows.
        """
        batch = _append_batch(lines)
        file = path if isinstance(path, Entry) else self.stat(path)
        if file.kind != "file" or file.deleted or not file.id or not file.path or file.rev <= 0:
            raise Invalid("Pass an existing file with its id, path and revision.")
        previous, rev = b"", file.rev
        start, longest = time.monotonic(), 0.004
        while True:
            manifest = self._manifest(file, rev)
            entry = manifest.entry
            if (entry.deleted or entry.id != file.id or entry.path != file.path
                    or entry.kind != "file" or entry.rev <= 0 or (rev and entry.rev != rev)):
                raise Stale("The file moved or changed. Read it before appending.")
            if entry.size > MAX_EDIT:
                raise TooLarge("The file exceeds the 32 MiB text editing limit.")
            data = manifest.read(0, None)
            if not data.startswith(previous):
                raise Stale("The earlier text changed. Read the file before appending.")
            _text(data, entry.path)
            if b"\0" in data or (data and not data.endswith(b"\n")):
                raise Invalid("Append needs a text file that is empty or ends with a newline.")
            if len(data) + len(batch) > MAX_EDIT:
                raise TooLarge("The file would exceed the 32 MiB text editing limit.")
            saved = self._commit_append(entry, data, batch, message)
            if saved is not None:
                return saved

            # As in textedit.Wait, shorten the pause again for long-waiting writers.
            elapsed = time.monotonic() - start
            if elapsed > APPEND_PATIENCE / 10:
                longest = 0.004
            pause = 0.001 + random.random() * longest
            if elapsed + pause > APPEND_PATIENCE:
                raise Stale("Others kept changing the file. Nothing was appended. Try again in a moment.")
            time.sleep(pause)
            longest = min(longest * 2, 0.25)
            previous, rev = data, 0

    def _commit_append(self, entry: Entry, data: bytes, batch: bytes, message: str) -> Written | None:
        """Only a confirmed no-op permits a new base and key."""
        client = self._client
        content = store(client, self._at, _source(data + batch))
        op = {"kind": "put", "id": entry.id, "path": entry.path, "base": entry.rev,
              "exec": entry.exec, "content": content, "on_conflict": "refuse"}
        body = {"key": secrets.token_hex(16), "message": message, "ops": [op]}

        def unknown(code: str = "") -> AppendUnconfirmed:
            return AppendUnconfirmed(entry, len(batch), client._session, message, code=code)

        # Handle a lost reply here. A transparent HTTP retry could hide it
        # behind a subsequent stale refusal and cause a second append.
        for retry in (False, True):
            try:
                reply = client.json("POST", self._at + "/commits", body=body,
                                    repeatable=False, writes=True, limit=MAX_COMMIT)
                break
            except Unavailable:
                if retry:
                    raise unknown() from None
            except BonitoError as error:
                if retry or isinstance(error, UnexpectedReply):
                    raise unknown() from None
                if isinstance(error, Internal):
                    raise unknown(error.code) from None
                if isinstance(error, Stale):
                    return None
                raise

        try:
            done = parse(Committed, reply)
            result, = done.results
            saved = result.entry
            if (saved.id != entry.id or saved.path != entry.path or saved.deleted or saved.kind != "file"
                    or saved.size != content["size"] or saved.exec != entry.exec or result.copy is not None
                    or type(saved.rev) is not int or type(done.seq) is not int or not entry.rev < saved.rev <= done.seq):
                raise unknown()
        except (AttributeError, KeyError, TypeError, ValueError, OverflowError):
            raise unknown() from None
        if result.outcome == "applied" and saved.rev == done.seq:
            return result
        if result.outcome == "unchanged":
            # The store recognizes identical content before comparing bases.
            # Someone else added the same rows. Ours still need a turn.
            return None
        raise unknown()

    def mkdir(self, path: str, *, message: str = "") -> Written:
        change = self.change(message)
        change.mkdir(path)
        return change.commit().results[0]

    def move(self, path: str | Entry, to: str, *, base: int | None = None, message: str = "") -> Written:
        change = self.change(message)
        change.move(path, to, base=base)
        return change.commit().results[0]

    def delete(self, path: str | Entry, *, base: int | None = None, message: str = "") -> Written:
        """Delete a file, or a folder with everything in it. It stays in the history.

        With an Entry or a path without base, the change remembers the entry.
        If someone deletes it before commit, the outcome is "unchanged" and
        a replacement stays. A folder Entry needs base, the drive seq you saw.
        """
        change = self.change(message)
        change.delete(path, base=base)
        return change.commit().results[0]

    def restore(self, file: str | Entry, *, rev: int | None = None, to: str = "", id: str = "", message: str = "") -> Written:
        """Bring back a deleted entry, or make revision rev the content again.

        A path means what was deleted there last. If that went with a folder,
        NotFound lists what there is. Pass the id of the one you want.
        """
        change = self.change(message)
        change.restore(file, rev=rev, to=to, id=id)
        return change.commit().results[0]

    def holds(self) -> builtins.list[Hold]:
        """Deletes that wait for a person."""
        return [parse(Hold, h) for h in self._get("/holds")["holds"]]

    def held(self, hold_id: str) -> HeldDetail:
        """All of what one hold would do, to show to the person who decides."""
        return parse(HeldDetail, self._get(f"/holds/{_segment(hold_id)}"))

    def settle(self, hold_id: str, *, approve: bool, mark: str = "") -> HoldResult:
        """Apply or drop held deletes. Only a person's own device may.

        To approve, give the mark of the HeldDetail that the person was shown.
        """
        body = {"approve": approve, "mark": mark}
        reply = self._client.json("POST", f"{self._at}/holds/{_segment(hold_id)}", body=body, writes=True)
        return parse(HoldResult, reply)

    def review_draft(self) -> DraftReview:
        """Inspect an existing draft without requesting an update.

        Open the draft by id or as "drive/draft" with connect or Account.open.
        For a file still in the draft, read_bytes(change.entry) reads the
        reviewed revision. Read change.was on the parent drive for the
        previous version. If behind is positive, run bonito draft update
        and review again before accepting.
        """
        if not self._parent:
            raise Invalid("Open a draft by id or as drive/draft to review it.")
        data = self._get("/review")
        review = parse(DraftReview, data)
        if review.id != self.id or review.drive != self._parent:
            raise Stale("The server returned a review for another draft or drive.")
        # The shared decoder reads folder from "with" on a trash entry.
        return dataclasses.replace(review, folder=data.get("folder", ""))

    def accept_draft(
        self, review: DraftReview, paths: Sequence[str | Entry], *, message: str = "",
    ) -> Acceptance:
        """Accept selected changes from review_draft using a signed-in device.

        Pass a nonempty sequence. A path selects changes at or below it on
        either side of a move, including a replacement at the old path. Pass
        a change's entry to pick just that change. New parent folders can
        come along. A folder deletion includes its contents. If a folder
        move changes an edited file's path, include the move and the changes
        that free its destination. Otherwise the edit could land at the old path.

        A changed review or pending parent commits raise Stale. After this
        check, the server guards the selected changes. Unrelated work can
        still land. Check both seq and left for partial success. After a lost
        reply, check the parent history. The SDK never resends the write.

        Example with BONITO_DRIVE set to an existing draft such as team/work::

            from bonito_drive import connect

            with connect() as draft:
                review = draft.review_draft()
                for change in review.changed:
                    entry = change.entry
                    print(change.kind, entry.path, entry.id, entry.rev, change.reason)
                    if change.was:
                        print("Previously", change.was.path, change.was.rev)
                    if change.files:
                        print("Deletes", change.files, "files with this folder")
                if input("Accept changes under proofs? [y/N] ").strip().lower() == "y":
                    result = draft.accept_draft(review, ["proofs"])
                    if result.seq:
                        print("Saved", result.accepted, "in commit", result.seq)
                    for item in result.left:
                        print(item.entry.path, item.reason)
        """
        if not isinstance(review, DraftReview):
            raise Invalid("Pass the DraftReview returned by review_draft.")
        if not self._parent or review.id != self.id or review.drive != self._parent:
            raise Invalid("This review belongs to a different draft or drive.")
        if not isinstance(paths, Sequence) or isinstance(paths, (str, bytes)) or not paths:
            raise Invalid("Pass a nonempty sequence of reviewed paths or entries.")
        paths = tuple(paths)
        current = self.review_draft()
        if not review.opening or not current.opening:
            raise Forbidden("Review and accept with a signed-in device that can write to the drive.")
        if review.behind or review != current:
            raise Stale("The draft or its drive changed. Update the draft if needed, then review it again.")
        only = _draft_selection(review, paths)
        body = {"key": secrets.token_hex(16), "seq": review.seq, "base": review.base,
                "opening": review.opening, "only": only, "message": message}
        uncertain = "The draft may have been accepted. Check the parent drive history and review again before retrying."
        try:
            reply = self._client.json("POST", self._at + "/accept", body=body, repeatable=False, writes=True)
        except (UnexpectedReply, Unavailable, Internal) as error:
            raise Unavailable(uncertain, completed=error.completed, commits=error.commits) from error
        try:
            done = parse(Acceptance, reply)
            # The server also picks new folders above non-deleted selections.
            picked = set(only)
            parents = {c.entry.path: c.entry.id for c in review.changed
                       if c.was is None and c.entry.kind == "folder"}
            for change in review.changed:
                if change.entry.id in picked and change.kind != "delete":
                    folder = change.entry.path.rpartition("/")[0]
                    while folder:
                        if folder in parents:
                            picked.add(parents[folder])
                        folder = folder.rpartition("/")[0]
            left = {c.entry.id for c in done.left}
            if (type(done.seq) is not int or type(done.accepted) is not int or done.accepted < 0
                    or (done.seq <= review.base if done.accepted else done.seq != 0)
                    or not isinstance(reply["left"], list)
                    or len(left) != len(done.left) or not left <= picked
                    or done.accepted != len(picked - left)
                    or any(not c.entry.id or not isinstance(c.reason, str) or not c.reason.strip() for c in done.left)):
                raise Unavailable(uncertain)
            return done
        except (AttributeError, KeyError, TypeError, ValueError, OverflowError):
            raise Unavailable(uncertain) from None

    def preview_undo(
        self,
        seqs: Sequence[int] = (),
        *,
        session: str = "",
        user: str = "",
        label: str = "",
        since: datetime | None = None,
        folder: str = "",
    ) -> UndoPreview:
        """Preview what an undo would change without modifying the drive.

        Select commits by number, session, user ID or token label. Restrict
        the selection further with a timezone-aware since or a folder path.
        Inspect done, left and scope before passing the result to undo().
        """
        body = _undo_selection(seqs, session, user, label, since, folder)
        body.update(dry_run=True, review="")
        reply = self._client.json("POST", self._at + "/undo", body=body, repeatable=True)
        return dataclasses.replace(
            parse(UndoPreview, reply), drive_id=self.id, folder=folder,
            session=session, user=user, label=label, since=since,
        )

    def undo(self, preview: UndoPreview, *, message: str = "") -> UndoResult:
        """Apply an undo that was reviewed with preview_undo.

        Sends the exact commit numbers, scope filters, and review token from
        preview, and never retries or performs an unreviewed undo. Raises Stale
        if the drive changed in a way that alters the reviewed plan. If a
        multi-batch undo fails after committing earlier batches, the raised
        BonitoError sets completed and commits to the saved work so you can
        preview again before continuing.
        """
        if not isinstance(preview, UndoPreview):
            raise Invalid("Pass the UndoPreview returned by preview_undo.")
        if preview.drive_id != self.id:
            raise Invalid("This preview belongs to a different drive. Call preview_undo on this drive.")
        if not isinstance(preview.review, str) or not preview.review.strip() or not preview.seqs:
            raise Invalid("This undo preview has no review token or commit numbers. Call preview_undo again.")
        body = _undo_selection(
            preview.seqs, preview.session, preview.user, preview.label, preview.since, preview.folder,
        )
        body.update(dry_run=False, review=preview.review)
        if message:
            body["message"] = message
        reply = self._client.json("POST", self._at + "/undo", body=body, repeatable=False, writes=True)
        return parse(UndoResult, reply)


class Matches:
    """The matches of Drive.grep, fetched page by page as they are read.

    skipped counts the files seen so far that could not be searched, because
    they are not UTF-8 text or are too large.
    """

    def __init__(self, drive: Drive, body: dict[str, Any]) -> None:
        self.skipped = 0
        self._matches = self._run(drive, body)

    def __iter__(self) -> Matches:
        return self

    def __next__(self) -> Match:
        return next(self._matches)

    def _run(self, drive: Drive, body: dict[str, Any]) -> Iterator[Match]:
        while True:
            page = drive._client.json("POST", drive._at + "/grep", body=body, repeatable=True)
            self.skipped += page.get("skipped", 0)
            for match in page["matches"] or []:
                yield parse(Match, match)
            if not page.get("cursor"):
                return
            body = {**body, "cursor": page["cursor"]}
            # The first page is small, to have something soon. Later ones are
            # large, as each costs a search, unless the lines around the
            # matches could make them huge.
            if not body["context"]:
                body["limit"] = MAX_PAGE


class Change:
    """Changes that are committed together, all or none.

    As a context manager it commits when the block ends and does nothing if the
    block raises; result then has the answer. After Unavailable or Held,
    calling commit() again sends the same commit, which is never applied twice.
    Not for use by several threads at once.
    """

    def __init__(self, drive: Drive, message: str, key: str) -> None:
        self._drive, self.message = drive, message
        self.key = key or secrets.token_hex(16)
        self.result: Committed | None = None
        self._ops: list[tuple[dict[str, Any], Source | None]] = []
        self._reads: dict[tuple[str, int], None] = {}  # keep insertion order for retries
        self._staged: dict[str, int] = {}  # path to the op that puts it
        self._staged_ids: dict[str, int] = {}  # last put naming each id, even after a move
        self._moved: dict[str, Entry] = {}  # new path to the entry moved there
        self._named: dict[str, Entry | None] = {}  # path to the entry the last op naming it put there, if known
        self._rewritten: set[str] = set()  # ids whose stored content is no longer what commit leaves
        self._guards: list[dict[str, Any]] = []  # folders that have to be there; sent before the ops

    def __enter__(self) -> Change:
        return self

    def __exit__(self, kind: type[BaseException] | None, value: BaseException | None, trace: TracebackType | None) -> None:
        if kind is None and self._ops:
            self.commit()

    def _current(self, path: str) -> Entry:
        return self._moved.get(_nfc(path)) or self._drive.stat(path)

    def _id(self, path: str, entry: Entry) -> str:
        """The id of entry, or none if this change may have put another one at path."""
        path = _nfc(path)
        folder = path
        while folder:
            if folder in self._named and not (folder == path and self._named[path]):
                return ""
            folder = folder.rpartition("/")[0]
        return entry.id

    def _ensure_open(self) -> None:
        if self.result is not None:
            raise Invalid("This change is committed. Start another one.")

    def record_reads(self, *entries: Entry) -> None:
        """Record the file revisions this whole change was made from.

        Pass the Entry for each version you read on this drive. Only the id
        and revision are sent, once per pair. The server omits versions you
        cannot see. To retry with a new Change, use the same versions in
        the same order.
        """
        self._ensure_open()
        for entry in entries:
            if (not isinstance(entry, Entry) or entry.kind != "file" or entry.deleted
                    or not entry.id or entry.rev <= 0):
                raise Invalid("Pass a file Entry with its id and revision.")
        for entry in entries:
            self._reads[entry.id, entry.rev] = None

    def _add(self, path: str, op: dict[str, Any], source: Source | None = None) -> None:
        self._ensure_open()
        path = _nfc(path)
        if source is None:
            self._staged.pop(path, None)
        else:
            self._staged[path] = len(self._ops)
            if op.get("id"):
                self._staged_ids[op["id"]] = len(self._ops)
        self._ops.append((op, source))
        self._named[path] = None

    def _put(self, path: str | Entry, source: Source, base: int | None, on_conflict: OnConflict, exec: bool | None) -> None:
        entry_id = None
        if isinstance(path, Entry):
            entry_id = path.id
            base = path.rev if base is None else base
            exec = path.exec if exec is None else exec
            path = path.path
        if exec is None:  # keep the bit of the file being replaced
            exec = False
            if base:
                with contextlib.suppress(NotFound):
                    exec = self._current(path).exec
        op = {"kind": "put", "path": path, "base": base or 0, "exec": exec, "on_conflict": on_conflict}
        if entry_id is not None:
            op["id"] = entry_id
        self._add(path, op, source)

    def write(
        self, path: str | Entry, data: str | bytes, *, base: int | None = None,
        on_conflict: OnConflict = "refuse", exec: bool | None = None,
    ) -> None:
        """As Drive.write. With other operations the original path must still match."""
        self._put(path, _source(data), base, on_conflict, exec)

    def edit(self, path: str | Entry, old: str, new: str, *, all: bool = False) -> None:
        """Replace exact text, which must occur once unless all is set.

        An Entry selects the latest text by id and follows earlier moves in
        this change. If the file changes afterwards, commit() can raise Stale
        for the whole change. It never reapplies the edit to newer text.
        """
        self._ensure_open()
        entry_id = ""
        if isinstance(path, Entry):
            if not path.id or path.kind != "file" or path.deleted or path.rev <= 0:
                raise Invalid("Pass a file Entry with its id and revision.")
            entry_id = path.id
            at = self._staged_ids.get(entry_id)
            if at is None:
                current = parse(Entry, self._drive._get("/stat", {"id": entry_id}))
                if current.id != entry_id or not current.path:
                    raise Stale(f"The server did not confirm the file you saw at {path.path}.")
                target = self._edit_path(current.path, 0, entry_id)
                self._edit_entry(target, current, old, new, all)
                return
        else:
            at = self._staged.get(_nfc(path))
            if at is None:
                self._edit_entry(path, self._current(path), old, new, all)
                return

        # Only an Entry can follow a staged put after its name is reused.
        op, source = self._ops[at]
        assert source is not None
        original = _nfc(op["path"])
        if entry_id and op.get("on_conflict", "refuse") != "refuse":
            raise Invalid("This write may merge or make a copy. Commit it, then edit in another change.")
        target = self._edit_path(original, at + 1, entry_id)
        if not entry_id and target != original:
            raise Invalid(f"This change moves {original}. Commit it, then edit in another one.")
        self._ops[at] = (op, _source(replace(_text(source.whole(), op["path"]), old, new, all)))

    def _edit_path(self, path: str, first: int, entry_id: str) -> str:
        """Follow file and parent moves. Never guess the bytes of a different put."""
        for i in range(first, len(self._ops)):
            op = self._ops[i][0]
            if op["kind"] == "restore":
                if entry_id and op["id"] == entry_id:
                    raise Invalid(f"This change restores {path}. Commit it, then edit in another one.")
                continue
            start = _nfc(op["path"])
            if path != start and not path.startswith(start + "/"):
                continue
            if op["kind"] == "move":
                path = _nfc(op["to"]) + path[len(start):]
            elif entry_id and op["kind"] in ("put", "delete"):
                raise Invalid(f"This change already writes or deletes {path}. Commit it, then edit in another one.")
        return path

    def _edit_entry(self, path: str, entry: Entry, old: str, new: str, all: bool) -> None:
        if entry.deleted:  # the server does not give the content of what is in the trash
            raise Invalid(f"This change brings {path} back. Commit it, then edit in another one.")
        if entry.id in self._rewritten:
            raise Invalid(f"This change already replaces the content of {path}. Commit it, then edit in another one.")
        if entry.size > MAX_EDIT:
            raise TooLarge(f"{path} is too large to edit as text.")
        source = _source(replace(_text(self._drive.read_bytes(entry), path), old, new, all))
        self._add(path, {"kind": "put", "id": entry.id, "path": path, "base": entry.rev, "exec": entry.exec}, source)

    def mkdir(self, path: str) -> None:
        self._add(path, {"kind": "mkdir", "path": path, "base": 0})

    def move(self, path: str | Entry, to: str, *, base: int | None = None) -> None:
        """Move one entry. After a lost reply, call commit() on this Change again.

        To rebuild a retry, use the same drive, token, change key, message
        and operations. Use the original destination and either the same
        Entry and arguments or the same path and explicit base. A path
        without base is looked up again and can refer to another file.
        With base, a missing path fails at commit if there is no earlier answer.
        """
        entry: Entry | None
        if isinstance(path, Entry):
            entry, id, path = path, path.id, path.path
            sent = id
        else:
            try:
                entry = self._current(path)
            except NotFound:
                if base is None:
                    raise
                entry = None  # moved by the first try, whose answer the server still has
            id = self._id(path, entry) if entry else ""
            sent = id if base is None else ""  # what has the name now may not be what had it then
        if base is None:
            assert entry is not None
            base = entry.rev
        at = self._staged.get(_nfc(path))
        if entry and at is not None and self._ops[at][0]["base"]:
            self._rewritten.add(entry.id)
        self._add(path, {"kind": "move", "id": sent, "path": path, "to": to, "base": base})
        to = _nfc(to)
        self._named[to] = entry if id else None
        if entry:
            self._moved[to] = entry

    def delete(self, path: str | Entry, *, base: int | None = None) -> None:
        """As Drive.delete. For a folder, base is the drive seq you have seen, not a rev."""
        id = ""
        if isinstance(path, Entry):
            entry, id, path = path, path.id, path.path
            if base is None and entry.kind != "file":
                raise Invalid(f"{path} is a folder. Give base, the drive seq you have seen.")
            base = entry.rev if base is None else base
        elif base is None:
            seen = self._drive.info().seq  # before the look, so later changes count as unseen
            entry = self._current(path)
            id, base = self._id(path, entry), entry.rev if entry.kind == "file" else seen
        self._add(path, {"kind": "delete", "id": id, "path": path, "base": base})

    def restore(self, file: str | Entry, *, rev: int | None = None, to: str = "", id: str = "") -> None:
        """As Drive.restore."""
        if isinstance(file, Entry):
            entry = file
        else:
            now = None
            with contextlib.suppress(NotFound):
                now = self._drive.stat(file)
            entry = now if now and id in ("", now.id) else self._drive._trashed(file, rev, id)
        op = {"kind": "restore", "id": entry.id, "base": entry.rev, "restore_rev": rev or 0, "to": to}
        if not (to and entry.deleted):
            self._keep_folder(entry, op, bool(id))
        self._add(entry.path, op)
        if to and entry.deleted:  # the server ignores to for one that is not deleted
            to = _nfc(to)
            self._named[to] = self._moved[to] = entry
        if rev:
            self._rewritten.add(entry.id)

    def _keep_folder(self, entry: Entry, op: dict[str, Any], named: bool) -> None:
        """A restore in place must not make a deleted folder again, as on the command line."""
        folder = entry.path.rpartition("/")[0]
        above = _nfc(folder)
        while above:
            if above in self._named:  # an earlier op of this change may bring it back
                return
            above = above.rpartition("/")[0]
        if not folder:
            return
        now = None
        with contextlib.suppress(NotFound):
            now = parse(Entry, self._drive._get("/stat", {"id": entry.parent}))
        if not entry.deleted:
            if now is None:
                raise Stale(f"The folder of {entry.path} was deleted. Look at it and try again.")
            self._guards.append({"kind": "expect", "id": now.id, "path": now.path, "base": 0})
            return
        if now is None:
            try:
                now = self._drive.stat(folder)
            except NotFound:
                if not named:  # the server makes the folder again
                    return
                raise NotFound(f"The folder {folder} is deleted too. Restore that first, or choose another place.") from None
        op["to"], op["folder"] = f"{now.path}/{entry.name}", now.id

    def _submit(self, ops: list[dict[str, Any]]) -> Committed:
        def post(request: list[dict[str, Any]]) -> Committed:
            body = {"key": self.key, "message": self.message, "ops": request}
            if self._reads:
                body["reads"] = [{"id": file_id, "rev": rev} for file_id, rev in self._reads]
            reply = self._drive._client.json(
                "POST", self._drive._at + "/commits", body=body, repeatable=True, writes=True, limit=MAX_COMMIT)
            reply["results"] = reply["results"][len(self._guards):]
            return parse(Committed, reply)

        # Earlier clients sent both path and id. Replay that exact request
        # first, even if the entry has since moved.
        try:
            return post(ops)
        except (Stale, KeyReused) as error:
            # Another op may still need the original path to name this file.
            if len(ops) != 1 or error.op != 0:
                raise
            op = ops[0]
            if op["kind"] != "put" or not op.get("id") or not op.get("path"):
                raise
            if op.get("on_conflict") not in ("merge", "copy"):
                raise
            if isinstance(error, Stale):
                now = error.current
                if (now is None or now.id != op["id"] or now.kind != "file" or now.deleted
                        or not isinstance(now.path, str) or not now.path or now.path == op["path"]):
                    raise

        # A retry of a write that followed a rename gets KeyReused above.
        # Keep the key so the server can return that answer or reject a
        # different request. Never change the staged operation.
        by_id = op.copy()
        del by_id["path"]
        done = post([by_id])
        # A delete and replacement during the retry can leave a conflict
        # copy beside a different file. Don't report that as a normal save.
        if len(done.results) != 1 or done.results[0].entry.id != op["id"]:
            raise Unavailable(
                "The server did not confirm the renamed file. The change may be saved. "
                "Check the drive for a conflict copy before trying again.")
        return done

    def commit(self) -> Committed:
        """Send it. A change can be committed once; asking again gives the same answer."""
        if self.result is not None:
            return self.result
        if not self._ops:
            raise Invalid("There is nothing to commit.")
        client, at = self._drive._client, self._drive._at
        for attempt in (0, 1):
            ops = [op if source is None else {**op, "content": store(client, at, source)} for op, source in self._ops]
            try:
                done = self._submit(self._guards + ops)
                break
            except MissingBlocks:  # the server cleared an unused block in between
                if attempt:
                    raise
            except BonitoError as error:  # op counts the caller's changes
                error.op = max(error.op - len(self._guards), 0)
                raise
        self.result = done
        return done


class Watcher:
    """The iterator behind Drive.watch. close(), from any thread, ends it.

    If a page is already being fetched, a network read can still wait up
    to the configured timeout before iteration ends.
    """

    def __init__(self, drive: Drive, after: int | None) -> None:
        info = drive.info()
        self._drive, self._epoch = drive, info.epoch
        # A notification or a page can reveal a later head than the last
        # delivered commit. Keep that evidence even if the next fetch fails.
        self._seen_seq = info.seq
        self._stamped = False
        self.seq = info.seq if after is None else after
        self._invalid_resume = bool(after and (after > info.seq or info.epoch != drive._epoch))
        self._closed = threading.Event()
        self._socket: socket.socket | None = None
        self._commits = self._run()

    def __iter__(self) -> Watcher:
        return self

    def __next__(self) -> Commit:
        return next(self._commits)

    def __enter__(self) -> Watcher:
        return self

    def __exit__(self, *_: object) -> None:
        self.close()

    def close(self) -> None:
        self._closed.set()
        sock = self._socket
        if sock is not None:
            hang_up(sock)

    def _run(self) -> Iterator[Commit]:
        pause = 0.05
        if self._invalid_resume and not self._closed.is_set():
            raise DriveReset("The resume seq is ahead or the drive history changed. Open the drive again and list it.")
        while not self._closed.is_set():
            try:
                info = self._drive.info()
                if self._closed.is_set():
                    return
                if info.epoch != self._epoch or info.seq < max(self.seq, self._seen_seq):
                    raise DriveReset("The server was restored from a backup. List the drive again, then watch from its seq.")
                self._seen_seq = info.seq
                for notified in self._events():
                    self._seen_seq = max(self._seen_seq, notified)
                    pause = 0.05
                    for events, after in self._drive._changes(self.seq, watch=self):
                        if self._closed.is_set():
                            return
                        for seq, group in itertools.groupby(events, lambda e: e.seq):
                            self.seq = seq
                            yield Commit(seq, tuple(group))
                            if self._closed.is_set():
                                return
                        self.seq = after  # past commits this token cannot see
            except (Unavailable, RateLimited):
                pass
            except BonitoError:
                if self._closed.is_set():
                    return
                raise
            self._closed.wait(pause)
            pause = min(2 * pause, 2.0)

    def _events(self) -> Iterator[int]:
        """The seqs one event stream reports, until it ends for whatever reason."""
        client = self._drive._client
        connection = client.connection(SILENCE)
        try:
            connection.connect()
            self._socket = connection.sock
            if self._closed.is_set():
                return
            connection.request("GET", client.target(self._drive._at + "/events", {"after": self.seq}), headers=client.headers())
            response = connection.getresponse()
            if response.status != 200:
                raise client.refusal(response.status, response.headers, response.read(1 << 20))
            while line := response.readline(4096):
                if line.startswith(b"data:"):
                    with contextlib.suppress(ValueError, KeyError, TypeError):
                        yield int(json.loads(line[5:])["seq"])
        except (OSError, http.client.HTTPException, ValueError):
            return  # a stream that breaks is opened again
        finally:
            self._socket = None
            connection.close()


class Account:
    """What a token may do around drives."""

    def __init__(self, client: Client) -> None:
        self._client = client

    def __repr__(self) -> str:
        return f"<Account on {self._client.host}>"

    def close(self) -> None:
        self._client.close()

    def me(self) -> Me:
        return parse(Me, self._client.json("GET", "/v1/me"))

    def drives(self) -> list[DriveInfo]:
        return [parse(DriveInfo, d) for d in self._client.json("GET", "/v1/drives")["drives"]]

    def open(self, drive: str) -> Drive:
        """One drive, by name or id."""
        info = parse(DriveInfo, self._client.json("GET", "/v1/drives/" + _segment(drive)))
        return Drive(self._client, info)

    def create_drive(self, name: str) -> DriveInfo:
        return parse(DriveInfo, self._client.json("POST", "/v1/drives", body={"name": name}, writes=True))

    def tokens(self) -> list[Token]:
        return [parse(Token, t) for t in self._client.json("GET", "/v1/tokens")["tokens"]]

    def create_token(
        self, label: str, drive: str, *, folder: str = "", write: bool = False,
        kind: str = "agent", ttl: timedelta | None = None,
    ) -> NewToken:
        """A token for one drive, or one folder of it, read only unless write is set.

        kind is "agent", "sandbox" (needs ttl) or "device".
        """
        grant = {"drive": self.open(drive).id, "folder": folder, "write": write}
        body: dict[str, Any] = {"label": label, "kind": kind, "grants": [grant]}
        if ttl is not None:
            body["ttl"] = ttl // timedelta(microseconds=1) * 1000  # Go counts nanoseconds
        return parse(NewToken, self._client.json("POST", "/v1/tokens", body=body, writes=True))

    def revoke_token(self, token_id: str) -> None:
        self._client.json("DELETE", "/v1/tokens/" + _segment(token_id), writes=True)
