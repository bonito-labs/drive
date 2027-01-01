"""Content in 4 MiB blocks: sending what the server lacks and checking what it returns."""

from __future__ import annotations

import base64
import contextlib
import hashlib
import io
import os
import secrets
import sys
import threading
from collections.abc import Callable, Iterable, Iterator
from concurrent.futures import Future, ThreadPoolExecutor
from queue import Empty, SimpleQueue
from typing import TYPE_CHECKING, Any, BinaryIO
from urllib.parse import quote

from ._errors import Internal, Invalid
from ._http import Client, Group
from ._types import Entry, parse

if TYPE_CHECKING:
    from _typeshed import WriteableBuffer
elif sys.version_info >= (3, 12):
    from collections.abc import Buffer as WriteableBuffer
else:
    WriteableBuffer = Any  # No runtime buffer protocol type before Python 3.12.

BLOCK = 4 << 20
MAX_INLINE = 64 << 10
MAX_PAGE = 1000
PARALLEL = 4

_Fetch = Callable[[int, int, int], bytes | memoryview]


class Source:
    """Bytes to be written: in memory, or in an open local file."""

    def __init__(self, data: bytes | BinaryIO, size: int) -> None:
        self._data, self.size = data, size
        self.local = not isinstance(data, bytes)
        self._lock = threading.Lock()
        self._modified = 0 if isinstance(data, bytes) else os.fstat(data.fileno()).st_mtime_ns

    def block(self, i: int, length: int = BLOCK) -> bytes:
        start, want = i * BLOCK, min(length, self.size - i * BLOCK)
        if isinstance(self._data, bytes):
            return self._data[start : start + want]
        with self._lock:
            self._data.seek(start)
            data = self._data.read(want)
        if len(data) != want:
            raise Invalid("The file changed while it was being read. Try again.")
        return data

    def check(self) -> None:
        """Refuse a file whose size or modification time is not what it was."""
        if isinstance(self._data, bytes):
            return
        now = os.fstat(self._data.fileno())
        if (now.st_size, now.st_mtime_ns) != (self.size, self._modified):
            raise Invalid("The file changed while it was being read. Try again.")
        # Virtual files can report a size of zero but still produce data.
        if self.size == 0 and self._data.read(1):
            raise Invalid("The file reports zero bytes but contains data. Read it and use write.")

    def whole(self) -> bytes:
        return b"".join(self.block(i) for i in range(_count(self.size)))


def _count(size: int) -> int:
    return (size + BLOCK - 1) // BLOCK


def _each(work: Callable[[int], None], items: Iterable[int]) -> None:
    """Run work on a few items at once. The first failure stops those not started."""
    group = Group()
    pool = ThreadPoolExecutor(PARALLEL, initializer=group.join)
    completed: SimpleQueue[Future[None]] = SimpleQueue()
    failed: Future[None] | None = None
    try:
        pending = 0
        for i in items:
            pool.submit(work, i).add_done_callback(completed.put)
            pending += 1
        # An indefinite wait on Windows can defer Ctrl-C until a worker returns.
        # Wait for completions without rescanning every block on each timeout.
        timeout = 0.1 if os.name == "nt" else None
        while pending:
            try:
                future = completed.get(timeout=timeout)
            except Empty:
                continue
            pending -= 1
            if failed is None and future.exception() is not None:
                failed = future
                # Stay interruptible while the other running requests finish.
                pool.shutdown(wait=False, cancel_futures=True)
    except BaseException:
        group.end()
        raise
    finally:
        pool.shutdown(cancel_futures=True)
    if failed is not None:
        failed.result()


def store(client: Client, drive: str, source: Source) -> dict[str, Any]:
    """Send the blocks the server lacks and return the content of a put.

    After a failure, calling it again sends only what is still missing.
    """
    if source.size <= MAX_INLINE:
        data = source.block(0) if source.size else b""
        if source.local and data and source.block(0) != data:
            raise Invalid("The file changed while it was being read. Try again.")
        source.check()
        return {"size": source.size, "inline": base64.b64encode(data).decode()}
    first: dict[str, int] = {}
    blocks: list[str] = []
    # Keep one repeated block for exact comparisons on both passes. Prefer
    # a new run (e.g. blank space in a backup) over an earlier duplicate.
    repeated: tuple[bytes, str] | None = None

    def block_hash(data: bytes) -> str:
        if repeated is not None and data == repeated[0]:
            return repeated[1]
        return hashlib.sha256(data).hexdigest()

    for i in range(_count(source.size)):
        data = source.block(i)
        digest = block_hash(data)
        first_index = first.setdefault(digest, i)
        if first_index != i and (repeated is None or digest == blocks[-1]):
            repeated = data, digest
        del data  # Only the repeated block should stay in memory.
        blocks.append(digest)
    source.check()
    hashes = list(first)
    missing: list[str] = []
    for at in range(0, len(hashes), MAX_PAGE):
        reply = client.json("POST", drive + "/blocks/missing", body={"hashes": hashes[at : at + MAX_PAGE]}, repeatable=True)
        missing += reply["missing"] or []

    send = {first[digest] for digest in missing}

    def put(i: int) -> None:
        digest = blocks[i]
        data = source.block(i)
        if block_hash(data) != digest:
            raise Invalid("The file changed while it was being read. Try again.")
        if i in send:
            client.send("PUT", client.target(f"{drive}/blocks/{digest}"), data, "application/octet-stream", repeatable=True)

    # A save can keep the file's size and modification time. Check even the
    # blocks the drive already has and each occurrence of a repeated block.
    _each(put, range(len(blocks)) if source.local else sorted(send))
    source.check()
    return {"size": source.size, "blocks": blocks}


class Manifest:
    """One revision of a file and its blocks."""

    def __init__(self, client: Client, drive: str, entry_id: str, rev: int) -> None:
        reply = client.json("GET", drive + "/manifest", {"id": entry_id, "rev": rev})
        self.entry = parse(Entry, reply["entry"])
        if type(self.entry.size) is not int or self.entry.size < 0:
            raise Internal(f"The server listed an invalid size for {self.entry.path}.")
        self.blocks: list[str] = reply["blocks"] or []
        if len(self.blocks) != _count(self.entry.size):
            raise Internal(f"The server listed the wrong number of blocks for {self.entry.path}.")
        self._client, self._drive = client, drive

    def length(self, i: int) -> int:
        return min(BLOCK, self.entry.size - i * BLOCK)

    def fetch(self, i: int, start: int, length: int) -> bytes:
        """Part of block i. All of it is checked against its hash."""
        target = self._client.target(f"{self._drive}/blocks/{quote(self.blocks[i], safe='')}")
        target += f"?offset={start}&length={length}"
        data, content_type = self._client.send("GET", target)
        whole = length == self.length(i)
        if (
            content_type != "application/octet-stream" or len(data) != length
            or (whole and hashlib.sha256(data).hexdigest() != self.blocks[i])
        ):
            raise Internal(f"Part of {self.entry.path} came back damaged or cut short. Try again.")
        return data

    def _reader(self, start: int, end: int, buffer: memoryview | None = None) -> _Fetch:
        """Fetch in order, sharing verified bytes only within this read."""
        first, last = start // BLOCK, (end - 1) // BLOCK
        if first >= last:
            return self.fetch

        # Only the last occurrence can need just a prefix. Track the final
        # use before it so readinto can release whole blocks as it goes.
        before = {self.blocks[i]: i for i in range(first, last)}
        tail, prefix = self.blocks[last], end - last * BLOCK
        if tail in before and self.length(last) != BLOCK:
            raise Internal(f"The server listed conflicting sizes for a block of {self.entry.path}.")
        if tail not in before and len(before) == last - first:
            return self.fetch

        # For readinto, a full block already written can be found by offset.
        # Other reads keep references to the immutable parts they will join.
        pending: dict[str, bytes | int] = {}

        def fetch(i: int, offset: int, length: int) -> bytes | memoryview:
            digest = self.blocks[i]
            data = pending.pop(digest, None)
            again = i < before.get(digest, i)
            # Disjoint first and last slices should not fetch the gap.
            keep_prefix = i < last and digest == tail and offset <= prefix
            if isinstance(data, int):
                assert buffer is not None
                data = bytes(buffer[data : data + BLOCK])
                # Another writer can change a caller's buffer between reads.
                if hashlib.sha256(data).hexdigest() != digest:
                    data = None
            if data is None or offset + length > len(data):  # a retry may need more than a saved prefix
                if not (again or keep_prefix):
                    return self.fetch(i, offset, length)
                data = self.fetch(i, 0, BLOCK)
            if again or keep_prefix:
                if buffer is not None and not again and prefix < BLOCK:
                    pending[digest] = data[:prefix]
                elif buffer is not None and i * BLOCK >= start:
                    pending[digest] = i * BLOCK - start
                else:
                    pending[digest] = data
            if length == len(data):
                return data
            return memoryview(data)[offset : offset + length]

        return fetch

    def read(self, start: int, length: int | None) -> bytes:
        if start < 0 or (length is not None and length < 0):
            raise Invalid("An offset or length cannot be negative.")
        end = self.entry.size if length is None else min(self.entry.size, start + length)
        fetch = self._reader(start, end)
        parts = []
        while start < end:
            i, at = divmod(start, BLOCK)
            parts.append(fetch(i, at, min(self.length(i) - at, end - start)))
            start += len(parts[-1])
        return b"".join(parts)


class _Ranges(io.RawIOBase):
    def __init__(self, manifest: Manifest) -> None:
        self.manifest, self._at = manifest, 0
        # The block being read front to back, its hash so far and how far that is.
        self._run: tuple[int, Any, int] = (-1, None, 0)
        # A block to check whole before any more of it is returned, and its bytes.
        self.doubt, self._checked = -1, b""

    def readable(self) -> bool:
        return True

    def seekable(self) -> bool:
        return True

    def seek(self, offset: int, whence: int = io.SEEK_SET) -> int:
        offset += {io.SEEK_SET: 0, io.SEEK_CUR: self._at, io.SEEK_END: self.manifest.entry.size}[whence]
        if offset < 0:
            raise OSError("negative seek position")
        self._at = offset
        return offset

    def _next(self, want: int, fetch: _Fetch) -> bytes | memoryview:
        if self._at >= self.manifest.entry.size:
            return b""
        i, start = divmod(self._at, BLOCK)
        length = self.manifest.length(i)
        if i == self.doubt:
            self._checked = self._checked or bytes(fetch(i, 0, length))
            checked = self._checked[start : start + want]
            self._at += len(checked)
            return checked
        data = fetch(i, start, min(want, length - start))
        if start == 0:
            self._run = (i, hashlib.sha256(), 0)
        block, digest, done = self._run
        if block == i and done == start and len(data) < length:
            digest = digest.copy()  # a failed read goes back to the hash it began with
            digest.update(data)
            if start + len(data) == length and digest.hexdigest() != self.manifest.blocks[i]:
                raise Internal(f"Part of {self.manifest.entry.path} came back damaged. Try again.")
            self._run = (i, digest, start + len(data))
        self._at += len(data)
        return data

    def recheck(self, i: int) -> None:
        self.doubt, self._checked = i, b""

    @contextlib.contextmanager
    def _unmoved_on_failure(self) -> Iterator[None]:
        before = self._at, self._run
        try:
            yield
        except BaseException:
            self._at, self._run = before
            raise

    def readinto(self, buffer: WriteableBuffer) -> int:
        view = memoryview(buffer).cast("B")
        done = 0
        fetch = self.manifest._reader(self._at, min(self._at + len(view), self.manifest.entry.size), view)
        with self._unmoved_on_failure():
            while done < len(view):
                data = self._next(len(view) - done, fetch)
                if not data:
                    break
                view[done : done + len(data)] = data
                done += len(data)
                del data
        return done

    def readall(self) -> bytes:
        with self._unmoved_on_failure():
            fetch = self.manifest._reader(self._at, self.manifest.entry.size)
            return b"".join(iter(lambda: self._next(BLOCK, fetch), b""))


class FileReader(io.BufferedReader):
    """A seekable binary file over one revision, fetching only the ranges read."""

    def __init__(self, manifest: Manifest) -> None:
        self._ranges = _Ranges(manifest)
        super().__init__(self._ranges, 64 << 10)
        self.entry = manifest.entry

    def read(self, size: int | None = -1) -> bytes:
        with self._unmoved_on_failure():
            # BufferedReader.read can split off a short last buffer. Give
            # readinto a single destination, including that last slice.
            if isinstance(size, int) and BLOCK < size <= sys.maxsize:
                want = min(size, self.entry.size - self.tell())
                if want > BLOCK:
                    out = io.BytesIO(bytes(want))
                    with out.getbuffer() as view:
                        done = super().readinto(view)
                    return out.getvalue()[:done]
            return super().read(size)

    def readinto(self, buffer: WriteableBuffer) -> int:
        with self._unmoved_on_failure():
            return super().readinto(buffer)

    def readline(self, size: int | None = -1) -> bytes:
        with self._unmoved_on_failure():
            return super().readline(size)

    def readlines(self, hint: int = -1) -> list[bytes]:
        with self._unmoved_on_failure():
            return super().readlines(hint)

    @contextlib.contextmanager
    def _unmoved_on_failure(self) -> Iterator[None]:
        at = self.tell()
        try:
            yield
        except BaseException:
            if self.tell() != at:
                super().seek(0, io.SEEK_END)  # a seek from the end also empties the buffer
                super().seek(at)
                if at % BLOCK:
                    self._ranges.recheck(at // BLOCK)
            raise


def _download_temp(target: str) -> str:
    temp = os.path.join(os.path.dirname(target) or ".", f".bonito-{secrets.token_hex(8)}.tmp")
    if os.name != "nt":
        return temp

    # The generated sibling can exceed MAX_PATH even when the destination
    # fits. Only extend the sibling, leaving the caller's path unchanged.
    absolute = os.path.abspath(temp)
    if absolute.startswith(("\\\\?\\", "\\\\.\\")) or len(absolute.encode("utf-16-le", "surrogatepass")) < 2 * 260:
        return temp
    if absolute.startswith("\\\\"):
        return "\\\\?\\UNC\\" + absolute[2:]
    return "\\\\?\\" + absolute


@contextlib.contextmanager
def transfer_file(file: BinaryIO) -> Iterator[BinaryIO]:
    """Surface a close error unless the transfer itself already failed."""
    try:
        yield file
    except BaseException as failure:
        try:
            file.close()
        except OSError as cleanup:
            raise failure from cleanup
        raise
    else:
        file.close()


def save(manifest: Manifest, path: str | os.PathLike[str]) -> None:
    """Write a revision beside path, then rename it into place."""
    blocks: dict[str, tuple[int, list[int]]] = {}
    for i, digest in enumerate(manifest.blocks):
        length = manifest.length(i)
        known = blocks.get(digest)
        if known is None:
            blocks[digest] = (length, [i])
        elif known[0] != length:
            raise Internal(f"The server listed conflicting sizes for a block of {manifest.entry.path}.")
        else:
            known[1].append(i)

    target = os.fspath(path)
    temp = _download_temp(target)
    mode = 0o777 if manifest.entry.exec else 0o666  # the umask narrows it
    lock = threading.Lock()
    handle = None
    try:
        handle = os.open(temp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, "O_BINARY", 0), mode)
        with transfer_file(open(handle, "wb")) as out:

            def fetch(i: int) -> None:
                length, positions = blocks[manifest.blocks[i]]
                data = manifest.fetch(i, 0, length)
                for pos in positions:
                    with lock:
                        out.seek(pos * BLOCK)
                        out.write(data)

            _each(fetch, (positions[0] for _, positions in blocks.values()))
        try:
            os.replace(temp, target)
        except PermissionError as error:
            if os.name == "nt":
                error.strerror = (
                    f"{error.strerror}. Close the destination file if it is open, "
                    "check whether it is read-only, or retry with a different name"
                )
            raise
    except BaseException as failure:
        if handle is not None:  # exclusive creation succeeded, so the file is ours
            try:
                os.remove(temp)
            except FileNotFoundError:
                pass
            except OSError as cleanup:
                # A reader can prevent deletion on Windows. Keep the transfer
                # error (including Ctrl-C) and name the leftover in its cause.
                raise failure from cleanup
        raise
