"""One exception class for each refusal a caller may want to act on."""

from __future__ import annotations

from typing import ClassVar

from ._types import Entry


class BonitoError(Exception):
    """A refusal. message says what happened and what to do next.

    current is what is there now (Stale, Exists), hold is the id of a delete
    that waits for a person (Held), op is the index of the change that failed.
    completed and commits report saved work when a multi-batch operation such
    as undo stops after committing one or more batches.
    """

    default: ClassVar[str] = "internal"

    def __init__(
        self, message: str, *, code: str = "", current: Entry | None = None,
        hold: str = "", op: int = 0, blocks: tuple[str, ...] = (),
        completed: int = 0, commits: tuple[int, ...] = (),
    ) -> None:
        super().__init__(message)
        self.code = code or self.default
        self.message = message
        self.current = current
        self.hold = hold
        self.op = op
        self.blocks = blocks
        self.completed = completed
        self.commits = commits

    def __str__(self) -> str:
        return f"{self.code}: {self.message}"


class Invalid(BonitoError):
    default = "invalid"


class EditNotFound(Invalid):
    """The text to replace is not in the file."""


class EditAmbiguous(Invalid):
    """The text occurs more than once. Include more context to select one match.

    With all=True, only non-overlapping matches are replaced, from left to right.
    """


class BadName(BonitoError):
    default = "bad_name"


class Unauthorized(BonitoError):
    default = "unauthorized"


class Forbidden(BonitoError):
    default = "forbidden"


class NotFound(BonitoError):
    default = "not_found"


class Stale(BonitoError):
    default = "stale"


class Exists(BonitoError):
    default = "exists"


class MissingBlocks(BonitoError):
    default = "missing_block"


class KeyReused(BonitoError):
    default = "key_reused"


class Held(BonitoError):
    """Nothing was applied: a person has to approve this delete first."""

    default = "held"


class TooLarge(BonitoError):
    default = "too_large"


class Full(BonitoError):
    default = "full"


class RateLimited(BonitoError):
    default = "rate_limited"


class Unavailable(BonitoError):
    """Try again later. After a commit, the change may or may not be saved."""

    default = "unavailable"


class AppendUnconfirmed(Unavailable):
    """The rows may still arrive. Check the history before taking any action."""

    def __init__(self, base: Entry, added_bytes: int, session: str, message: str, *, code: str = "") -> None:
        self.base, self.added_bytes = base, added_bytes
        self.session, self.commit_message = session, message
        super().__init__(
            f"The drive did not confirm the append to {base.path!r}. Do not resend. Your rows may still arrive. "
            f"Check history(id={base.id!r}) for prev_rev {base.rev}, the writer, session {session!r} "
            f"and message {message!r}. Verify the exact {added_bytes} added bytes at offset {base.size}.",
            code=code,
        )


class Internal(BonitoError):
    default = "internal"


class DriveReset(BonitoError):
    """The history changed or a seq is ahead. Open the drive again and list it."""

    default = "reset"


BY_CODE: dict[str, type[BonitoError]] = {
    cls.default: cls
    for cls in (
        Invalid, BadName, Unauthorized, Forbidden, NotFound, Stale, Exists, MissingBlocks,
        KeyReused, Held, TooLarge, Full, RateLimited, Unavailable, Internal,
    )
}
