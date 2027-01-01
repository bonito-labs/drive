"""An upload must not join blocks from two different saves of a local file."""

from __future__ import annotations

import io
import os
from pathlib import Path
from unittest.mock import patch

from support import Case

from bonito_drive import Invalid, _drive
from bonito_drive._files import BLOCK, Source


class ChangedUpload(Case):
    def check_upload(self, before: bytes, after: bytes, *, at: int = 0, same_time: bool = False) -> None:
        path = Path(self.folder()) / "report"
        path.write_bytes(before)
        first = path.stat().st_mtime_ns
        read = Source.block
        saved = False

        def rewrite(source: Source, i: int) -> bytes:
            nonlocal saved
            data = read(source, i)
            if i == at and not saved:
                saved = True
                path.write_bytes(after)
                os.utime(path, ns=(first, first if same_time else first + 2_000_000_000))
            return data

        with patch.object(Source, "block", rewrite):
            with self.assertRaisesRegex(Invalid, "changed while it was being read"):
                self.drive.upload(path, "report")
        self.assertEqual(list(self.drive.list()), [])
        self.drive.upload(path, "report")
        self.assertEqual(self.drive.read_bytes("report"), after)

    def test_inline_file_grows(self) -> None:
        self.check_upload(b"first row", b"first row\nsecond row")

    def test_zero_size_with_readable_data(self) -> None:
        # Some virtual files report zero bytes even when they contain data.
        path = Path(self.folder()) / "report"
        path.touch()
        with path.open("rb") as file, patch.object(file, "read", return_value=b"x"), \
                patch.object(_drive, "open", return_value=file, create=True):
            with self.assertRaises(Invalid):
                self.drive.upload(path, "report")
        self.assertEqual(list(self.drive.list()), [])
        self.drive.upload(path, "report")
        self.assertEqual(self.drive.read_bytes("report"), b"")

    def test_first_block_already_on_drive(self) -> None:
        # A block already on the server does not need to be sent again.
        before = b"a" * BLOCK + b"old"
        after = b"b" * BLOCK + b"new"
        self.drive.write("previous", before)
        self.drive.delete("previous")
        self.check_upload(before, after)

    def test_first_block_already_on_drive_and_time_put_back(self) -> None:
        before = b"a" * BLOCK + b"old"
        after = b"b" * BLOCK + b"new"
        self.drive.write("previous", before)
        self.drive.delete("previous")
        self.check_upload(before, after, same_time=True)

    def test_repeated_block_and_time_put_back(self) -> None:
        # Only one of two equal blocks is sent.
        before = b"a" * (2 * BLOCK) + b"old"
        after = b"a" * BLOCK + b"b" * BLOCK + b"new"
        self.check_upload(before, after, at=1, same_time=True)

    def test_inline_file_and_time_put_back(self) -> None:
        # Force a single inline read to span two reads of the underlying file.
        before, after = b"a" * 20_000, b"b" * 20_000
        path = Path(self.folder()) / "report"
        path.write_bytes(before)
        first = path.stat().st_mtime_ns

        class Rewritten(io.FileIO):
            reads = 0

            def readinto(self, buffer: bytearray | memoryview) -> int | None:  # type: ignore[override]
                count = super().readinto(memoryview(buffer)[:16_384])
                self.reads += 1
                if self.reads == 1:
                    path.write_bytes(after)
                    os.utime(path, ns=(first, first))
                return count

        def opened(*_: object, **__: object) -> io.BufferedReader:
            return io.BufferedReader(Rewritten(path), 8192)

        with patch.object(_drive, "open", opened, create=True):
            with self.assertRaisesRegex(Invalid, "changed while it was being read"):
                self.drive.upload(path, "report")
        self.assertEqual(list(self.drive.list()), [])
        self.drive.upload(path, "report")
        self.assertEqual(self.drive.read_bytes("report"), after)
