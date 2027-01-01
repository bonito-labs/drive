"""A failed close must not hide the reason a transfer stopped."""

from __future__ import annotations

import errno
from pathlib import Path
from typing import Any
from unittest.mock import patch

from support import Case

from bonito_drive import Internal, Invalid, _drive, _files


def broken_close(*args: Any, **kwargs: Any) -> Any:
    file = open(*args, **kwargs)
    close = file.close

    def fail() -> None:
        close()
        raise OSError(errno.EIO, "close failed")

    file.close = fail
    return file


class TransferErrors(Case):
    def test_download_failure_survives_close_error(self) -> None:
        self.drive.write("report", b"new")
        dest = Path(self.folder()) / "report"
        dest.write_bytes(b"old")
        failure = Internal("damaged block")
        with patch.object(_files, "open", broken_close, create=True), \
                patch.object(_files.Manifest, "fetch", side_effect=failure):
            with self.assertRaises(Internal) as caught:
                self.drive.download("report", dest)
        self.assertIs(caught.exception, failure)
        self.assertEqual(dest.read_bytes(), b"old")
        self.assertEqual(list(dest.parent.iterdir()), [dest])

    def test_download_close_error_prevents_replacement(self) -> None:
        self.drive.write("report", b"new")
        dest = Path(self.folder()) / "report"
        dest.write_bytes(b"old")
        with patch.object(_files, "open", broken_close, create=True):
            with self.assertRaisesRegex(OSError, "close failed"):
                self.drive.download("report", dest)
        self.assertEqual(dest.read_bytes(), b"old")
        self.assertEqual(list(dest.parent.iterdir()), [dest])

    def test_confirmed_upload_survives_source_close_error(self) -> None:
        source = Path(self.folder()) / "report"
        source.write_bytes(b"new")
        with patch.object(_drive, "open", broken_close, create=True):
            saved = self.drive.upload(source, "report")
        self.assertEqual(saved.entry, self.drive.stat("report"))
        self.assertEqual(self.drive.read_bytes(saved.entry), b"new")

    def test_upload_failure_survives_close_error(self) -> None:
        source = Path(self.folder()) / "report"
        source.write_bytes(b"new")
        failure = Invalid("file changed")
        with patch.object(_drive, "open", broken_close, create=True), \
                patch.object(_files.Source, "check", side_effect=failure):
            with self.assertRaises(Invalid) as caught:
                self.drive.upload(source, "report")
        self.assertIs(caught.exception, failure)
        self.assertEqual(list(self.drive.list()), [])
