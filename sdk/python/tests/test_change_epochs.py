"""A full replay starts in the current history. A resume belongs to the opened drive."""

from __future__ import annotations

import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from support import Server, binary

import bonito_drive
from bonito_drive import DriveReset


class ChangeEpochs(unittest.TestCase):
    def setUp(self) -> None:
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        self.server = Server()
        self.addCleanup(self.server.remove)
        self.account = bonito_drive.connect_account(self.server.url, self.server.token)
        self.addCleanup(self.account.close)
        self.account.create_drive("d")
        self.drive = self.account.open("d")

    def admin(self, command: str) -> None:
        env = {**os.environ, "HOME": self.server.home, "BONITO_HOME": self.server.home}
        subprocess.run([binary(), "admin", command, self.root / "backup"], env=env, capture_output=True, check=True)

    def restore(self) -> None:
        self.account.close()
        self.server.stop()
        home = Path(self.server.home)
        previous = home.rename(self.root / "previous")
        home.mkdir(mode=0o700)
        self.admin("restore")
        shutil.copyfile(previous / "config.json", home / "config.json")
        self.server.start()

    def pages(self) -> list[str]:
        names = [f"p{i:04}" for i in range(1001)]
        with self.drive.change() as change:
            for name in names[:-1]:
                change.write(name, "")
        self.drive.write(names[-1], "")
        return names

    def test_a_full_replay_after_restore_keeps_its_epoch_across_pages(self) -> None:
        names = self.pages()
        before = self.drive.info()
        self.admin("backup")
        self.drive.write("lost", "")
        self.restore()
        current = self.drive.info()
        self.assertNotEqual(current.epoch, before.epoch)
        self.assertGreater(current.seq, before.seq)
        self.assertEqual([e.entry.path for e in self.drive.changes(0)], names)
        self.assertEqual([e.path for e in self.drive.list()], names)

        reopened = self.account.open("d")
        reopened.write("next", "")
        for seq in (before.seq, current.seq):
            with self.assertRaises(DriveReset):
                next(self.drive.changes(seq))
        self.assertEqual([e.entry.path for e in reopened.changes(current.seq)], ["next"])
        with self.assertRaises(DriveReset):
            next(reopened.changes(reopened.info().seq + 1))

    def test_a_restore_during_the_first_fetch_yields_nothing(self) -> None:
        self.drive.write("kept", "")
        self.admin("backup")
        self.drive.write("lost", "")
        get = self.drive._get
        anchored = restored = False

        def crossed(path: str, query: dict[str, object] | None = None) -> dict[str, object]:
            nonlocal anchored, restored
            page: dict[str, object] = get(path, query)
            if path == "":
                anchored = True
            elif path == "/changes":
                # Model an older server. Restore after it reads the first
                # anchored page, before the client can check its epoch.
                page.pop("snapshot", None)
                if anchored and not restored:
                    self.restore()
                    restored = True
            return page

        with patch.object(self.drive, "_get", side_effect=crossed):
            with self.assertRaises(DriveReset):
                next(self.drive.changes(0))
        self.assertTrue(restored)
        self.assertEqual([e.entry.path for e in self.drive.changes()], ["kept"])

    def test_a_restore_between_pages_stops_the_replay(self) -> None:
        names = self.pages()
        self.admin("backup")
        events = self.drive.changes()
        self.assertEqual([next(events).entry.path for _ in range(1000)], names[:-1])
        self.restore()
        with self.assertRaises(DriveReset):
            next(events)
