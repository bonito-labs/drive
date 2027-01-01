r"""Bonito Drive from Python: a self-hosted shared filesystem for AI agents.

Set BONITO_URL, BONITO_TOKEN and BONITO_DRIVE (or pass them to connect), then::

    from uuid import uuid4

    from bonito_drive import connect

    with connect() as drive:
        entry = drive.write(f"notes/{uuid4().hex}.md", "hello\n").entry
        archive = f"archive/{entry.id}.md"
        with drive.change("tidy up") as change:
            change.write("notes/todo.md", "- ship\n", on_conflict="copy")
            change.move(entry, archive)
            change.edit(archive, "hello", "hello, world")
        assert change.result is not None
        todo = change.result.results[0]
        print(drive.read_text(todo.copy or todo.entry))

Nothing is replaced by a write to a drive path unless you pass the revision
you read (``base=``). A download replaces the local file after checking its
contents. Catch BonitoError for a service failure or OSError for a local file error.
"""

from __future__ import annotations

import os

from ._drive import Account, Change, Drive, Matches, Watcher
from ._errors import (
    AppendUnconfirmed, BadName, BonitoError, DriveReset, EditAmbiguous, EditNotFound, Exists, Forbidden, Full, Held,
    Internal, Invalid, KeyReused, MissingBlocks, NotFound, RateLimited, Stale, TooLarge,
    Unauthorized, Unavailable,
)
from ._files import FileReader
from ._http import Client
from ._types import (
    Acceptance, Actor, Commit, Committed, DraftChange, DraftReview, DriveInfo, Entry, Event, Found, Grant,
    HeldCommit, HeldDetail, Hit, HitLine, Hold,
    HoldResult, Input, InputCommit, InputState, Limits, Match, Me, NewToken, OnConflict, Origin, ReadRef, Token,
    UndoPreview, UndoResult, UndoStep, User, Written,
)

__all__ = [
    "connect", "connect_account", "Account", "Drive", "Change", "Matches", "Watcher", "FileReader",
    "Acceptance", "Actor", "Commit", "Committed", "DraftChange", "DraftReview", "DriveInfo", "Entry", "Event",
    "Found", "Grant", "HeldCommit", "HeldDetail", "Hit", "HitLine",
    "Hold", "HoldResult", "Input", "InputCommit", "InputState", "Limits", "Match", "Me", "NewToken", "OnConflict",
    "Origin", "ReadRef", "Token", "UndoPreview", "UndoResult", "UndoStep", "User", "Written",
    "BonitoError", "AppendUnconfirmed", "BadName", "DriveReset", "EditAmbiguous", "EditNotFound", "Exists", "Forbidden",
    "Full", "Held", "Internal", "Invalid", "KeyReused", "MissingBlocks", "NotFound", "RateLimited",
    "Stale", "TooLarge", "Unauthorized", "Unavailable",
]


def connect_account(
    url: str | None = None, token: str | None = None, *, session: str = "",
    fingerprint: str = "", patience: float = 10.0, timeout: float = 60.0,
) -> Account:
    """The account a token stands for. Nothing is sent yet.

    url and token default to BONITO_URL and BONITO_TOKEN. fingerprint pins the
    server's own certificate. patience is how long to retry an unreachable
    server, in seconds; timeout bounds each wait on the network.
    """
    saved = os.environ.get("BONITO_URL", "")
    url = url or saved
    # The token in the environment belongs to the server in the environment only.
    if token is None and url.rstrip("/") == saved.rstrip("/"):
        token = os.environ.get("BONITO_TOKEN", "")
    if not url or not token:
        raise Invalid("Give a server address and a token: set BONITO_URL and BONITO_TOKEN, or pass url= and token=.")
    return Account(Client(url, token, session, fingerprint, patience, timeout))


def connect(
    url: str | None = None, token: str | None = None, drive: str | None = None, *, session: str = "",
    fingerprint: str = "", patience: float = 10.0, timeout: float = 60.0,
) -> Drive:
    """Open one drive, by name or id. The default is BONITO_DRIVE, or the only drive there is.

    session names the agent session and is recorded with every change. The other
    arguments are those of connect_account.
    """
    account = connect_account(url, token, session=session, fingerprint=fingerprint, patience=patience, timeout=timeout)
    name = drive or os.environ.get("BONITO_DRIVE", "")
    try:
        if not name:
            drives = account.drives()
            if len(drives) != 1:
                names = ", ".join(d.name for d in drives) or "none"
                raise Invalid(f"Say which drive: pass drive= or set BONITO_DRIVE. You have: {names}.")
            name = drives[0].id
        return account.open(name)
    except BaseException:
        account.close()
        raise
