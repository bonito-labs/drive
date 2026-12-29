"""A staged edit must not succeed silently after its result has been returned."""

import sys
import unittest
from pathlib import Path
from unittest.mock import Mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "src"))

from bonito_drive import Drive, DriveInfo, Invalid, Limits
from bonito_drive._http import Client


class ClosedChange(unittest.TestCase):
    def test_edit_after_commit_is_refused(self) -> None:
        client = Mock(spec=Client)
        entry = dict(id="p", name="p", parent="", path="p", kind="file",
                     rev=1, size=3, mod_time="2026-01-01T00:00:00Z", actor={})
        client.json.return_value = {"seq": 1, "results": [{"outcome": "applied", "entry": entry}]}
        drive = Drive(client, DriveInfo("d", "d", 0, "e", True, Limits()))
        with drive.change(key="k") as change:
            change.write("p", "one")
            change.edit("p", "one", "two")
        receipt = change.result
        self.assertEqual(client.json.call_args.kwargs["body"]["ops"][0]["content"]["inline"], "dHdv")
        with self.assertRaisesRegex(Invalid, "committed"):
            change.edit("p", "two", "new")
        self.assertIs(change.commit(), receipt)
        client.json.assert_called_once()
