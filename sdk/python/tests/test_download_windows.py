"""A valid Windows destination can fit even when its temporary sibling cannot."""

from __future__ import annotations

import os
from pathlib import Path
import stat
import unittest
from unittest import mock

from support import Case

from bonito_drive import _files


def units(path: Path) -> int:
    return len(os.fspath(path).encode("utf-16-le", "surrogatepass")) // 2


@unittest.skipUnless(os.name == "nt", "Windows path length")
class WindowsDownload(Case):
    def destination(self, length: int) -> Path:
        parent = Path(self.folder())
        # Include a supplementary character. MAX_PATH counts UTF-16 code units.
        remaining = length - units(parent) - 3
        if remaining < 0:
            self.skipTest("the test root already exceeds this boundary")
        directory = parent / ("\U0001f4dd" + "x" * remaining)
        directory.mkdir()
        self.assertEqual(units(directory), length)
        target = directory / "a.txt"
        target.write_bytes(b"existing")
        return target

    def test_longer_sibling(self) -> None:
        first = self.drive.write("a.txt", b"first\r\n").entry
        # The sibling is 259, 260 or 275 units, the actual file at most 252.
        for length in (230, 231, 246):
            with self.subTest(length=length):
                target = self.destination(length)
                exported = self.drive.download(first, target)
                self.assertEqual(exported, first)
                self.assertEqual(target.read_bytes(), b"first\r\n")
                self.assertEqual(list(target.parent.iterdir()), [target])

    def test_extended_names(self) -> None:
        # Check network and device spellings without opening a share.
        name = ".bonito-0123456789abcdef.tmp"
        folder = "x" * 235
        with mock.patch("bonito_drive._files.secrets.token_hex", return_value="0123456789abcdef"):
            for root, expected in [
                ("C:\\", "\\\\?\\C:\\"),
                ("\\\\host\\share", "\\\\?\\UNC\\host\\share"),
                ("\\\\?\\C:", "\\\\?\\C:"),
                ("\\\\.\\C:", "\\\\.\\C:"),
            ]:
                with self.subTest(root=root):
                    target = os.path.join(root, folder, "a")
                    self.assertEqual(_files._download_temp(target), os.path.join(expected, folder, name))

    def test_longer_sibling_read_only_destination(self) -> None:
        first = self.drive.write("a.txt", b"first\r\n").entry
        target = self.destination(246)
        target.chmod(stat.S_IREAD)
        self.addCleanup(target.chmod, stat.S_IWRITE)
        with self.assertRaises(PermissionError) as caught:
            self.drive.download(first, target)
        self.assertEqual(caught.exception.filename2, str(target))
        self.assertEqual(target.read_bytes(), b"existing")
        self.assertEqual(list(target.parent.iterdir()), [target])

    def test_longer_sibling_round_trip(self) -> None:
        first = self.drive.write("a.txt", b"first\r\n").entry
        target = self.destination(246)
        exported = self.drive.download(first.path, target)
        edit = target.with_suffix(".tmp")
        edit.write_bytes(b"edited\r\n")
        edit.replace(target)
        saved = self.drive.upload(target, exported).entry
        self.assertEqual(saved.id, first.id)
        self.assertEqual(self.drive.read_bytes(saved.path), b"edited\r\n")
        self.assertEqual(self.drive.read_bytes(first), b"first\r\n")
        self.assertEqual(list(target.parent.iterdir()), [target])
