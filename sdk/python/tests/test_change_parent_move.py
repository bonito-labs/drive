"""Editing a reused path must not change the bytes sent to the old folder."""

import base64
import sys
import unittest
from datetime import datetime, timezone
from pathlib import Path
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "src"))

from bonito_drive import Actor, Drive, DriveInfo, Entry, Invalid, Limits, Unavailable
from bonito_drive._http import Client


def seen(path: str, kind: str = "folder") -> Entry:
    parent, _, name = path.rpartition("/")
    return Entry(name, parent, name, path, kind, 1, 12, datetime(2026, 1, 1, tzinfo=timezone.utc), Actor())


class ParentMove(unittest.TestCase):
    def setUp(self) -> None:
        self.client = Mock(spec=Client)
        self.client.json.side_effect = Unavailable("Stop at the commit request.")
        self.drive = Drive(self.client, DriveInfo("d", "d", 1, "e", True, Limits()))
        self.change = self.drive.change(key="rotation")

    def sent(self) -> list[bytes]:
        with self.assertRaises(Unavailable):
            self.change.commit()
        self.client.json.assert_called_once()
        call = self.client.json.call_args
        self.assertEqual(call.args, ("POST", "/v1/drives/d/commits"))
        return [base64.b64decode(op["content"]["inline"]) for op in call.kwargs["body"]["ops"]
                if op["kind"] == "put"]

    def reject_old_path(self, path: str) -> None:
        refused = False
        try:
            self.change.edit(path, "draft", "final")
        except Invalid:
            refused = True
        self.assertEqual(self.sent(), [b"draft 2"])
        self.assertTrue(refused)

    def test_folder_name_is_reused_after_a_staged_edit(self) -> None:
        path = "live/sub/report"
        with patch.object(self.drive, "stat", side_effect=[seen(path, "file"), seen("live"), seen("next")]), \
                patch.object(self.drive, "read_bytes", return_value=b"draft 1"):
            self.change.edit(path, "1", "2")
            self.change.move("live", "archive")
            self.change.move("next", "live")
        self.reject_old_path(path)

    def test_old_path_after_parent_move(self) -> None:
        self.change.write("live/report", "draft 2")
        self.change.move(seen("live"), "archive")
        self.reject_old_path("live/report")

    def test_same_parent_with_equivalent_unicode_spelling(self) -> None:
        self.change.write("cafe\u0301/report", "draft 2")
        self.change.move(seen("caf\u00e9"), "archive")
        self.reject_old_path("cafe\u0301/report")

    def test_lookalike_folder_is_unaffected(self) -> None:
        self.change.write("live2/report", "draft 2")
        self.change.move(seen("live"), "archive")
        self.change.edit("live2/report", "draft", "final")
        self.assertEqual(self.sent(), [b"final 2"])

    def test_new_write_under_reused_name_can_be_edited(self) -> None:
        self.change.write("live/report", "draft 2")
        self.change.move(seen("live"), "archive")
        self.change.move(seen("next"), "live")
        self.change.write("live/report", "draft 3")
        self.change.edit("live/report", "draft", "final")
        self.assertEqual(self.sent(), [b"draft 2", b"final 3"])

    def test_returned_folder_keeps_the_staged_file(self) -> None:
        self.change.write("live/report", "draft 2")
        self.change.move(seen("live"), "archive")
        self.change.move("archive", "live")
        self.change.edit("live/report", "draft", "final")
        self.assertEqual(self.sent(), [b"final 2"])
