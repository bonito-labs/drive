"""A path that was used again, whose later file went with its folder."""

from __future__ import annotations

import re
import unittest
import unittest.mock
from typing import Any

from support import Case

import bonito_drive
from bonito_drive import NotFound


class Reused(Case):
    def reuse(self) -> tuple[int, int]:
        old = self.drive.write("a/p", "old").entry.rev
        self.drive.delete("a/p")
        return old, self.drive.write("a/p", "new").entry.rev

    def files(self) -> dict[str, str]:
        return {e.path: self.drive.read_text(e) for e in self.drive.list(recursive=True) if e.kind == "file"}

    def refused(self, drive: bonito_drive.Drive, **options: Any) -> str:
        before = self.drive.info().seq
        with self.assertRaises(NotFound) as caught:
            drive.restore("a/p", **options)
        self.assertEqual(self.drive.info().seq, before)
        return caught.exception.message

    def test_never_the_earlier_file_by_itself(self) -> None:
        old, _ = self.reuse()
        self.drive.delete("a")
        self.drive.write("a/q", "q")
        self.refused(self.drive, to="copy")
        said = self.refused(self.drive)
        listed = re.findall(r"(ent_\S+) \(3 bytes, deleted \S+ \S+ by [^;]+ in commit \d+( with a)?\)", said)
        self.assertEqual([folder for _, folder in listed], [" with a", ""], said)
        self.drive.restore("a/p", id=listed[0][0])
        self.drive.restore("a/p", id=listed[1][0], to="b")
        self.assertEqual(self.files(), {"a/p": "new", "a/q": "q", "b": "old"})
        self.refused(self.drive, id="ent_nope")
        self.assertGreater(old, 0)

    def test_the_version_says_which(self) -> None:
        old, new = self.reuse()
        self.drive.delete("a")
        self.assertIn("no version 99", self.refused(self.drive, rev=99))
        self.drive.restore("a/p", rev=old, to="was-old")
        self.drive.restore("a/p", rev=new, to="was-new")
        self.assertEqual(self.files(), {"was-old": "old", "was-new": "new"})

    def test_deleted_twice_by_itself(self) -> None:
        self.reuse()
        self.drive.delete("a/p")
        self.drive.delete("a")
        self.drive.restore("a/p")
        self.assertEqual(self.files(), {"a/p": "new"})

    def test_an_older_server(self) -> None:
        self.reuse()
        drive = self.connect()
        get = drive._get

        def older(what: str, query: dict[str, Any] | None = None) -> Any:
            return get(what, {k: v for k, v in (query or {}).items() if k != "gone"})

        with unittest.mock.patch.object(drive, "_get", older):
            self.drive.delete("a")
            self.assertIn("too old to tell", self.refused(drive))
            self.drive.restore("a")
            self.drive.delete("a/p")
            drive.restore("a/p")
        self.assertEqual(self.files(), {"a/p": "new"})


del Case

if __name__ == "__main__":
    unittest.main()
