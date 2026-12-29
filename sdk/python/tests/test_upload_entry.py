"""An upload to an Entry checks the same file as a write to that Entry."""

from __future__ import annotations

import os
from pathlib import Path
from unittest.mock import patch

from support import Case

from bonito_drive import Stale
from bonito_drive._files import MAX_INLINE, Source


class UploadEntry(Case):
    def local(self, data: bytes = b"updated") -> Path:
        path = Path(self.folder()) / "report"
        path.write_bytes(data)
        return path

    def test_same_revision_at_the_old_path(self) -> None:
        with self.drive.change() as create:
            create.write("live/a", "mine")
            create.write("next/a", "theirs")
        seen = self.drive.stat("live/a")
        with self.drive.change() as swap:
            swap.move("live", "old")
            swap.move("next", "live")
        other = self.drive.stat("live/a")
        self.assertEqual(seen.rev, other.rev)
        self.assertNotEqual(seen.id, other.id)
        seq = self.drive.info().seq
        local = self.local()
        with self.assertRaises(Stale):
            self.drive.upload(local, seen)
        self.assertEqual(self.drive.info().seq, seq)
        self.assertEqual(self.drive.read_text("old/a"), "mine")
        saved = self.drive.upload(local, seen, on_conflict="merge")
        self.assertEqual((saved.entry.id, saved.entry.path), (seen.id, "old/a"))
        self.assertEqual(self.drive.read_text("old/a"), "updated")
        self.assertEqual(self.drive.stat("live/a"), other)

    def test_move_while_reading_blocks(self) -> None:
        seen = self.drive.write("report", "first").entry
        local = self.local(b"x" * (MAX_INLINE + 1))
        read = Source.block
        moved = False

        def move(source: Source, i: int) -> bytes:
            nonlocal moved
            data = read(source, i)
            if not moved:
                moved = True
                self.drive.move(seen, "final")
                self.drive.write(seen.path, "other")
            return data

        with patch.object(Source, "block", move):
            saved = self.drive.upload(local, seen, on_conflict="copy")
        self.assertTrue(moved)
        self.assertEqual((saved.entry.id, saved.entry.path), (seen.id, "final"))
        self.assertEqual(self.drive.read_bytes("final"), local.read_bytes())
        self.assertEqual(self.drive.read_text(seen.path), "other")

    def test_revision_and_local_mode(self) -> None:
        seen = self.drive.write("report", "first", exec=True).entry
        now = self.drive.write(seen, "second").entry
        local = self.local()
        local.chmod(0o600)
        with self.assertRaises(Stale):
            self.drive.upload(local, seen)
        self.assertEqual(self.drive.stat("report"), now)
        saved = self.drive.upload(local, seen, base=now.rev)
        self.assertEqual((saved.entry.id, saved.entry.exec), (seen.id, False))
        if os.name == "posix":
            local.chmod(0o700)
            self.assertTrue(self.drive.upload(local, saved.entry).entry.exec)

    def test_replaced_file(self) -> None:
        seen = self.drive.write("report", "first").entry
        self.drive.delete(seen)
        other = self.drive.write("report", "replacement").entry
        with self.assertRaises(Stale):
            self.drive.upload(self.local(), seen)
        self.assertEqual(self.drive.stat("report"), other)
