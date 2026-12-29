"""A restore must not take back what someone did after the look."""

from __future__ import annotations

import unittest

from support import Case

from bonito_drive import NotFound, Stale


class Meanwhile(Case):
    def files(self) -> dict[str, str]:
        return {e.path: self.drive.read_text(e) for e in self.drive.list(recursive=True) if e.kind == "file"}

    def test_the_folder_above_is_deleted(self) -> None:
        old = self.drive.write("a/b/p", "old").entry.rev
        self.drive.write("a/b/p", "new", base=old)
        change = self.drive.change()
        change.restore("a/b/p", rev=old)
        self.drive.delete("a")
        with self.assertRaises(Stale) as caught:
            change.commit()
        self.assertEqual(caught.exception.op, 0)
        self.assertEqual(self.files(), {})

    def test_a_guard_has_no_result(self) -> None:
        old = self.drive.write("a/p", "old").entry.rev
        self.drive.write("a/p", "new", base=old)
        self.assertEqual(self.drive.restore("a/p", rev=old).entry.path, "a/p")
        with self.drive.change() as change:
            change.restore("a/p", rev=old + 1)
            change.write("z", "z")
        self.assertIsNotNone(change.result)
        assert change.result is not None
        self.assertEqual([one.entry.path for one in change.result.results], ["a/p", "z"])

    def test_no_deleted_folder_is_made_again_for_an_id(self) -> None:
        entry = self.drive.write("a/p", "p").entry
        self.drive.delete("a/p")
        self.drive.delete("a")
        with self.assertRaises(NotFound) as caught:
            self.drive.restore("a/p", id=entry.id)
        self.assertIn("The folder a is deleted too", caught.exception.message)
        self.assertEqual(self.files(), {})
        self.drive.restore("a/p", id=entry.id, to="kept")
        self.assertEqual(self.files(), {"kept": "p"})

    def test_the_folder_and_then_the_file_in_one_change(self) -> None:
        entry = self.drive.write("a/p", "p").entry
        self.drive.delete("a/p")
        self.drive.delete("a")
        with self.drive.change() as change:
            change.restore("a")
            change.restore("a/p", id=entry.id)
        self.assertEqual(self.files(), {"a/p": "p"})

    def test_another_folder_of_that_name(self) -> None:
        entry = self.drive.write("a/p", "p").entry
        self.drive.delete("a/p")
        self.drive.delete("a")
        self.drive.write("a/q", "q")
        self.drive.restore("a/p", id=entry.id)
        self.assertEqual(self.files(), {"a/p": "p", "a/q": "q"})


del Case

if __name__ == "__main__":
    unittest.main()
