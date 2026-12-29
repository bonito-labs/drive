"""What the server sends, as frozen dataclasses. Fields it adds later are ignored."""

from __future__ import annotations

import dataclasses
import functools
import re
import types
from datetime import datetime
from typing import Any, Literal, TypeVar, Union, get_args, get_origin, get_type_hints

OnConflict = Literal["refuse", "merge", "copy"]
"""What a write does when base is not the current revision: fail with Stale,
merge if that is clear, or merge and else keep this content in a file beside."""

InputState = Literal["current", "changed", "gone"]
"""How a recorded input compares with what it is now: same content, changed,
or deleted or no longer visible."""


@dataclasses.dataclass(frozen=True)
class Actor:
    """Who made a change."""

    user: str = ""
    name: str = ""
    label: str = ""
    kind: str = ""
    session: str = ""


@dataclasses.dataclass(frozen=True)
class Entry:
    """A file or folder at one revision. id survives renames; rev is what to pass as base."""

    id: str
    parent: str
    name: str
    path: str
    kind: str
    rev: int
    size: int
    mod_time: datetime
    actor: Actor
    cid: str = ""
    exec: bool = False
    deleted: bool = False
    copy_of: str = ""


@dataclasses.dataclass(frozen=True)
class Gone:
    """What was at a path when commit seq deleted it, by itself or with a folder."""

    entry: Entry
    seq: int
    by: Actor
    time: datetime | None = None
    folder: str = ""


@dataclasses.dataclass(frozen=True)
class Event:
    """One entry changed by a commit."""

    seq: int
    kind: str
    entry: Entry
    time: datetime
    prev_rev: int = 0
    from_path: str = ""
    message: str = ""
    undo: bool = False


@dataclasses.dataclass(frozen=True)
class Commit:
    """Everything one commit changed, as watch yields it."""

    seq: int
    events: tuple[Event, ...]


@dataclasses.dataclass(frozen=True)
class ReadRef:
    """A file revision recorded as read by a commit."""

    id: str
    rev: int


@dataclasses.dataclass(frozen=True)
class InputCommit:
    """Metadata of the commit that wrote a file version.

    When Origin.incomplete is True, no commit is inferred and Origin.commit is None.
    """

    seq: int
    actor: Actor = dataclasses.field(default_factory=Actor)
    time: datetime | None = None
    message: str = ""
    reads: tuple[ReadRef, ...] = ()
    undoes: tuple[int, ...] = ()


@dataclasses.dataclass(frozen=True)
class Input:
    """One recorded input revision, then and now.

    path is the current path when visible, or the path when read if gone.
    path is empty when the caller cannot see it. was is set when the server
    reports a different path at the read revision. now is None when deleted
    or not visible.
    """

    id: str
    rev: int
    state: InputState
    path: str = ""
    was: str = ""
    now: Entry | None = None


@dataclasses.dataclass(frozen=True)
class Origin:
    """What a version of a file was made from, and whether any input changed.

    When incomplete is True, the available history cannot identify a unique
    writer. The commit is None, inputs is empty, and changed is False.
    Check incomplete before interpreting changed.
    """

    entry: Entry
    commit: InputCommit | None = None
    inputs: tuple[Input, ...] = ()
    changed: bool = False
    incomplete: bool = False


@dataclasses.dataclass(frozen=True)
class Written:
    """How one change ended: applied, merged, copied or unchanged.

    When copied, entry is what was already there and copy holds your content.
    """

    outcome: str
    entry: Entry
    copy: Entry | None = None


@dataclasses.dataclass(frozen=True)
class Committed:
    """The answer to a commit: the drive's seq after it and one result per change."""

    seq: int
    results: tuple[Written, ...]


@dataclasses.dataclass(frozen=True)
class Limits:
    max_file_size: int = 0


@dataclasses.dataclass(frozen=True)
class DriveInfo:
    id: str
    name: str
    seq: int
    epoch: str
    write: bool
    limits: Limits
    prefix: str = ""
    draft: str = ""  # for a draft, the id of its parent drive


@dataclasses.dataclass(frozen=True)
class DraftChange:
    """One difference from the parent drive at the last draft update.

    entry is the draft version, or the old location for a delete. was is
    the parent version, if any. conflict is the other copy in the draft.
    reason explains a conflict or refusal. files counts files that go with
    a deleted folder.
    """

    kind: str
    entry: Entry
    was: Entry | None = None
    conflict: Entry | None = None
    reason: str = ""
    files: int = 0


@dataclasses.dataclass(frozen=True)
class DraftReview:
    """Changes in draft id at seq, compared with parent drive at base.

    behind counts parent commits yet to be brought in. round can change
    even when seq stays the same. Only someone who can accept the draft
    receives an opening, which identifies it until a drop or restore.
    """

    id: str
    name: str
    drive: str
    seq: int
    base: int
    changed: tuple[DraftChange, ...]
    folder: str = ""
    behind: int = 0
    round: int = 0
    opening: str = ""


@dataclasses.dataclass(frozen=True)
class Acceptance:
    """The parent commit (seq, zero if none) and number of changes accepted.

    left explains which selected changes stayed in the draft. It can be
    nonempty even when a commit was saved. Unselected changes stay too.
    """

    accepted: int
    left: tuple[DraftChange, ...]
    seq: int = 0


@dataclasses.dataclass(frozen=True)
class Match:
    """One matching line. line counts from 1."""

    path: str
    id: str
    rev: int
    line: int
    text: str
    cut: bool = False
    before: tuple[str, ...] = ()
    after: tuple[str, ...] = ()


@dataclasses.dataclass(frozen=True)
class HitLine:
    """A line with words of the query. place is where it is in a document, such as "page 3"."""

    line: int
    text: str
    place: str = ""


@dataclasses.dataclass(frozen=True)
class Hit:
    """One file that a search found. format is set when it is a document, such as "pdf"."""

    path: str
    id: str
    rev: int
    score: float
    lines: tuple[HitLine, ...] = ()
    format: str = ""


@dataclasses.dataclass(frozen=True)
class Found:
    """The answer of Drive.search.

    total counts all files that match, and more says there may be others.
    complete is False when the time ran out before every file was looked at.
    unread counts files whose text could not be had.
    """

    hits: tuple[Hit, ...]
    total: int
    complete: bool
    more: bool = False
    unread: int = 0


@dataclasses.dataclass(frozen=True)
class User:
    id: str
    name: str
    admin: bool = False


@dataclasses.dataclass(frozen=True)
class Grant:
    drive: str
    write: bool
    folder: str = ""


@dataclasses.dataclass(frozen=True)
class Token:
    """A token without its secret. No grants means all its user may do."""

    id: str
    label: str
    kind: str
    created: datetime
    grants: tuple[Grant, ...] = ()
    last_used: datetime | None = None
    expires: datetime | None = None
    made_by: str = ""


@dataclasses.dataclass(frozen=True)
class NewToken:
    """The only time a secret is shown."""

    info: Token
    secret: str = dataclasses.field(repr=False)


@dataclasses.dataclass(frozen=True)
class Me:
    user: User
    token: Token


@dataclasses.dataclass(frozen=True)
class Hold:
    """Changes that wait for a person. Nothing in them has been applied."""

    id: str
    actor: Actor
    files: int
    paths: tuple[str, ...]
    commits: int
    created: datetime
    message: str = ""


@dataclasses.dataclass(frozen=True)
class HeldCommit:
    """A stale commit is skipped. Otherwise preview outcomes correspond to ops."""

    actor: Actor
    ops: tuple[dict[str, Any], ...]
    message: str = ""
    stale: bool = False
    outcomes: tuple[str, ...] = ()


@dataclasses.dataclass(frozen=True)
class HeldDetail:
    """A hold with its commits.

    A reviewer gets a mark for this preview. When available, would counts
    the commits that would apply or be skipped. goes lists files that would
    be deleted, up to the server limit. deleted_folders names entire trees
    that would be removed, including empty folders. If deleted_folders_truncated
    is true, more trees would be removed than are listed. Older servers can
    omit the folder list even when folders would be removed.
    """

    hold: Hold
    commits: tuple[HeldCommit, ...]
    mark: str = ""
    goes: tuple[str, ...] = ()
    would: HoldResult | None = None
    deleted_folders: tuple[str, ...] = ()
    deleted_folders_truncated: bool = False


@dataclasses.dataclass(frozen=True)
class HoldResult:
    """Commit counts and the numbers of files deleted or kept after changes."""

    applied: int
    stale: int
    files: int
    kept: int = 0


@dataclasses.dataclass(frozen=True)
class UndoStep:
    """What an undo would do, did, or left alone for one entry.

    action is one of "restored", "reverted", "merged", "deleted", "moved", or
    "left". lines names kept lines of a partly undone file, such as "4" or
    "12-13, 40". shared_create is true when undoing removes a file another save
    also requested.
    """

    id: str = ""
    path: str = ""
    action: str = ""
    text: str = ""
    lines: str = ""
    shared_create: bool = False


@dataclasses.dataclass(frozen=True)
class UndoPreview:
    """What an undo would change, with the review token to confirm it.

    Pass this value to Drive.undo() to apply exactly what was reviewed. Nothing
    has been written yet.
    """

    seqs: tuple[int, ...] = ()
    done: tuple[UndoStep, ...] = ()
    left: tuple[UndoStep, ...] = ()
    review: str = ""
    scope: str = ""
    folder: str = ""
    session: str = ""
    user: str = ""
    label: str = ""
    since: datetime | None = None
    drive_id: str = ""


@dataclasses.dataclass(frozen=True)
class UndoResult:
    """What a confirmed undo changed.

    seqs are the commits taken back, oldest first. commits are the new commits
    this undo saved. done and left describe each entry.
    """

    seqs: tuple[int, ...] = ()
    commits: tuple[int, ...] = ()
    done: tuple[UndoStep, ...] = ()
    left: tuple[UndoStep, ...] = ()
    scope: str = ""


T = TypeVar("T")

_WIRE = {"from_path": "from", "folder": "with"}


def parse_time(value: str) -> datetime:
    # Go writes up to nine decimals and Z, which Python 3.10 cannot read.
    value = re.sub(r"\.(\d+)", lambda m: "." + m[1][:6].ljust(6, "0"), value)
    return datetime.fromisoformat(value.replace("Z", "+00:00"))


@functools.lru_cache(maxsize=None)
def _hints(cls: type) -> dict[str, Any]:
    return get_type_hints(cls)


def _convert(hint: Any, value: Any) -> Any:
    if value is None:
        return () if get_origin(hint) is tuple else None
    if get_origin(hint) in (Union, types.UnionType):
        hint = next(a for a in get_args(hint) if a is not type(None))
    if get_origin(hint) is tuple:
        return tuple(_convert(get_args(hint)[0], v) for v in value)
    if hint is datetime:
        return parse_time(value)
    if dataclasses.is_dataclass(hint):
        return parse(hint, value)  # type: ignore[arg-type]
    return value


def parse(cls: type[T], data: Any) -> T:
    """Build cls from decoded JSON, leaving out what it does not know."""
    hints = _hints(cls)  # type: ignore[arg-type]
    fields = {}
    for name, hint in hints.items():
        wire = _WIRE.get(name, name)
        if wire in data:
            fields[name] = _convert(hint, data[wire])
    return cls(**fields)


def parse_origin(data: dict[str, Any]) -> Origin:
    """A zero-valued commit means the server could not identify the writer."""
    commit = data.get("commit")
    if not isinstance(commit, dict) or type(commit.get("seq")) is not int or commit["seq"] <= 0:
        commit = None
    elif commit.get("time") in ("", "0001-01-01T00:00:00Z"):
        commit = {**commit, "time": None}
    return parse(Origin, {**data, "commit": commit})
