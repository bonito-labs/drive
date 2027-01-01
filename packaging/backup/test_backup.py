from datetime import datetime, timedelta, timezone
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from backup import snapshot


class BackupTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.data = Path(tmp.name) / "server"
        self.root = Path(tmp.name) / "backups"
        self.root.mkdir(mode=0o700)
        self.data.mkdir(mode=0o700)
        self.start = datetime(2027, 1, 1, tzinfo=timezone.utc)

    def run_snapshot(self, hour, keep=2):
        return snapshot(self.data, self.root, keep, os.getenv("BONITO_BIN", "bonito"),
                        self.start + timedelta(hours=hour))

    @staticmethod
    def simulate(args, check):
        if args[2] == "backup":
            blocks = args[-1] / "blocks"
            blocks.mkdir(exist_ok=True)
            if not (blocks / "large").exists():
                (blocks / "large").write_bytes(b"payload")
        elif args[2] != "verify" or not check:
            raise AssertionError(args)

    def test_rotation_and_failure(self):
        unrelated = self.root / "bonito-20260101T000000000000Z"
        unrelated.mkdir()
        with patch("backup.subprocess.run", side_effect=self.simulate):
            first = self.run_snapshot(0)
            second = self.run_snapshot(1)
            self.assertTrue((first / "blocks/large").samefile(second / "blocks/large"))
        for fail in ("backup", "verify"):
            def reject(args, check):
                if args[2] == fail:
                    raise subprocess.CalledProcessError(1, args)
                self.simulate(args, check)

            with patch("backup.subprocess.run", side_effect=reject):
                with self.assertRaises(subprocess.CalledProcessError):
                    self.run_snapshot(2, keep=1)
            self.assertEqual(set(self.root.iterdir()), {first, second, unrelated})
        with patch("backup.subprocess.run", side_effect=self.simulate):
            fresh = self.run_snapshot(24)
            self.assertFalse((second / "blocks/large").samefile(fresh / "blocks/large"))
            self.assertEqual(set(self.root.iterdir()), {second, fresh, unrelated})
            with self.assertRaises(ValueError):
                self.run_snapshot(23)
            with self.assertRaises(ValueError):
                self.run_snapshot(25, keep=0)
            with self.assertRaises(ValueError):
                snapshot(self.root, self.root, 2, "bonito", self.start)

    @unittest.skipUnless(os.getenv("BONITO_BIN"), "set BONITO_BIN to test real backup and restore")
    def test_restore(self):
        def run(*args, **kwargs):
            return subprocess.run([os.environ["BONITO_BIN"], *args], check=True,
                                  stdout=subprocess.PIPE, **kwargs).stdout

        with patch.dict(os.environ, HOME=str(self.data.parent),
                        BONITO_HOME=str(self.data.parent / "test-home"),
                        BONITO_URL="", BONITO_TOKEN="", BONITO_DRIVE=""):
            run("up", "--data", self.data, "--listen", "127.0.0.1:0")
            try:
                run("put", "-", "payload.bin", input=os.urandom(131072))
                first = self.run_snapshot(0)
                second = self.run_snapshot(1)
                block = next(p for p in (first / "blocks").rglob("*") if p.is_file())
                self.assertTrue(block.samefile(second / block.relative_to(first)))
                restored = self.data.parent / "restored"
                run("admin", "restore", "--data", restored, "--end-all", second)
                run("admin", "verify", "--data", restored)
            finally:
                run("down", "--data", self.data)


if __name__ == "__main__":
    unittest.main()
