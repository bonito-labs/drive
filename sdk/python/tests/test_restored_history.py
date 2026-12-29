import os
import pathlib
import shutil
import subprocess
import unittest

from support import Server, binary

import bonito_drive
from bonito_drive import DriveReset


class RestoredHistory(unittest.TestCase):
    def test_changes_after_a_restored_backup(self) -> None:
        server = Server()
        self.addCleanup(server.remove)
        account = bonito_drive.connect_account(server.url, server.token)
        self.addCleanup(account.close)
        account.create_drive("d")
        drive = account.open("d")
        drive.write("kept", "")
        server.stop()
        backup = server.home + "-backup"
        self.addCleanup(shutil.rmtree, backup, True)
        shutil.copytree(server.home, backup)
        server.start()
        for i in range(3):
            drive.write(f"lost{i}", "")
        seen = [e.seq for e in drive.changes()][-1]
        self.assertEqual(list(drive.changes(seen)), [])
        server.stop()
        shutil.rmtree(server.home)
        shutil.copytree(backup, server.home)
        server.start()
        drive.write("new", "")
        with self.assertRaises(DriveReset):
            list(drive.changes(seen))
        self.assertEqual([e.entry.path for e in drive.changes()], ["kept", "new"])

    def test_changes_after_admin_restore(self) -> None:
        server = Server()
        self.addCleanup(server.remove)
        account = bonito_drive.connect_account(server.url, server.token)
        self.addCleanup(account.close)
        account.create_drive("d")
        drive = account.open("d")
        drive.write("kept", "")
        kept = drive.info().seq
        backup = server.home + "-backup"
        self.addCleanup(shutil.rmtree, backup, True)
        self.admin(server, "backup", backup)
        drive.write("lost", "")
        seen = [e.seq for e in drive.changes()][-1]
        server.stop()
        config = pathlib.Path(server.home, "config.json")
        signed_in = config.read_bytes()
        shutil.rmtree(server.home)
        os.mkdir(server.home)
        self.admin(server, "restore", backup)
        config.write_bytes(signed_in)
        server.start()
        self.assertGreater(drive.info().seq, seen)
        for after in (kept, seen):
            with self.assertRaises(DriveReset):
                list(drive.changes(after))
        drive.write("new", "")
        with self.assertRaises(DriveReset):
            list(drive.changes(seen))
        self.assertEqual([e.entry.path for e in drive.changes()], ["kept", "new"])
        again = account.open("d")
        now = again.info().seq
        again.write("newer", "")
        self.assertEqual([e.entry.path for e in again.changes(now)], ["newer"])

    def admin(self, server: Server, *args: str) -> None:
        env = {**os.environ, "HOME": server.home, "BONITO_HOME": server.home}
        subprocess.run([binary(), "admin", *args], env=env, check=True, capture_output=True)
