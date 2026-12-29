"""A repeated block can reuse its hash, but every local occurrence must still match."""

from __future__ import annotations

import hashlib
import os
from pathlib import Path
from types import SimpleNamespace
from typing import Any
from unittest.mock import patch

from support import Case

from bonito_drive import Invalid, Unavailable, _files
from bonito_drive._files import BLOCK


class RepeatedUpload(Case):
    def test_reuse_with_a_gap_and_a_short_tail(self) -> None:
        local = Path(self.folder()) / "image"
        blank = bytes(BLOCK)
        other = blank[:-1] + b"x"
        parts = [other, other, blank, blank, blank, other, blank, blank, b"tail"]
        with local.open("wb") as out:
            out.writelines(parts)
        proxy = self.proxy()
        drive = self.connect(proxy.url)
        hashed: list[int] = []

        def count(data: bytes) -> Any:
            hashed.append(len(data))
            return hashlib.sha256(data)

        with patch.object(_files, "hashlib", SimpleNamespace(sha256=count)):
            entry = drive.upload(local, "image").entry

        # An earlier duplicate must not prevent reuse of a later run of blanks.
        # At most two hashes of the blank block, plus both passes over the others.
        self.assertLessEqual(sum(hashed), 8 * BLOCK + 2 * len(parts[-1]))
        self.assertEqual(sum(p.endswith("/blocks/missing") for _, p in proxy.seen), 1)
        self.assertEqual(sum(m == "PUT" for m, _ in proxy.seen), 3)
        with self.drive.open(entry) as stored:
            for part in parts:
                self.assertEqual(stored.read(len(part)), part)
            self.assertEqual(stored.read(), b"")

    def test_change_to_one_repeated_block_already_on_drive(self) -> None:
        local = Path(self.folder()) / "image"
        with local.open("wb") as out:
            out.truncate(4 * BLOCK)
        self.drive.write("seed", bytes(BLOCK))
        before = local.stat()
        proxy = self.proxy()
        drive = self.connect(proxy.url)

        def change_last_byte(method: str, path: str) -> None:
            if method == "POST" and path.endswith("/blocks/missing"):
                with local.open("r+b") as out:
                    out.seek(-1, os.SEEK_END)
                    out.write(b"x")
                os.utime(local, ns=(before.st_atime_ns, before.st_mtime_ns))

        proxy.fault = change_last_byte
        with self.assertRaisesRegex(Invalid, "changed while it was being read"):
            drive.upload(local, "image")
        self.assertFalse(any(m == "PUT" or p.endswith("/commits") for m, p in proxy.seen))
        self.assertEqual([e.path for e in self.drive.list()], ["seed"])

    def test_retry_after_the_only_put_loses_its_reply(self) -> None:
        local = Path(self.folder()) / "image"
        with local.open("wb") as out:
            out.truncate(3 * BLOCK)
        proxy = self.proxy()
        drive = self.connect(proxy.url, patience=0)
        proxy.fault = lambda method, path: "drop" if method == "PUT" else None
        with self.assertRaises(Unavailable):
            drive.upload(local, "image")
        self.assertEqual(sum(m == "PUT" for m, _ in proxy.seen), 1)
        self.assertEqual(list(self.drive.list()), [])
        proxy.fault = lambda *_: None
        proxy.seen.clear()
        entry = drive.upload(local, "image").entry
        self.assertEqual(entry.size, 3 * BLOCK)
        self.assertEqual(sum(p.endswith("/blocks/missing") for _, p in proxy.seen), 1)
        self.assertFalse(any(m == "PUT" for m, _ in proxy.seen))
