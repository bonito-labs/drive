"""Moves, deletes and writes act on the entry that was looked at."""

from __future__ import annotations

from collections.abc import Callable

from support import Case

from bonito_drive import Invalid, NotFound, Stale


class Identity(Case):
    def swapped(self, *prepare: Callable[[], None]) -> None:
        """Let another entry take the name live after prepare."""
        for act in prepare:
            act()
        with self.drive.change() as change:
            change.move("live", "old")
            change.move("next", "live")

    def fill(self) -> None:
        # Files of one commit have the same rev, so base alone cannot tell them apart.
        with self.drive.change() as change:
            for top in ("live", "next"):
                change.write(f"{top}/a", top)
                change.write(f"{top}/s/x", top)

    def content(self) -> dict[str, str]:
        return {e.path: self.drive.read_text(e) for e in self.drive.list(recursive=True) if e.kind == "file"}

    def test_the_name_is_taken_before_commit(self) -> None:
        self.fill()
        file, folder, move = self.drive.change(), self.drive.change(), self.drive.change()
        file.delete("live/a")
        folder.delete("live/s")
        move.move("live/a", "b")
        self.swapped()
        want = self.content()
        for change in (file, folder, move):
            with self.assertRaises(Stale):
                change.commit()
        self.assertEqual(self.content(), want)

    def test_an_entry_names_itself(self) -> None:
        self.fill()
        seen, folder, seq = self.drive.stat("live/a"), self.drive.stat("live/s"), self.drive.info().seq
        self.swapped()
        want = self.content()
        acts: list[Callable[[], object]] = [
            lambda: self.drive.delete(seen), lambda: self.drive.move(seen, "b"), lambda: self.drive.write(seen, "new"),
            lambda: self.drive.delete(folder, base=seq),
        ]
        for act in acts:
            with self.assertRaises(Stale):
                act()
        with self.assertRaises(Invalid):
            self.drive.delete(self.drive.stat("live/s"))
        self.assertEqual(self.content(), want)
        now = self.drive.write(self.drive.stat("live/a"), "newer").entry
        now = self.drive.move(now, "b").entry
        self.assertEqual(self.drive.delete(now).entry.id, now.id)
        self.drive.delete(self.drive.stat("live/s"), base=self.drive.info().seq)
        self.assertEqual(self.content(), {"old/a": "live", "old/s/x": "live"})

    def test_an_entry_merges_and_keeps_its_exec_bit(self) -> None:
        seen = self.drive.write("a.txt", "1\n2\n3\n4\n5\n", exec=True).entry
        self.drive.edit("a.txt", "1", "one")
        written = self.drive.write(seen, "1\n2\n3\n4\nfive\n", on_conflict="merge")
        self.assertEqual((written.outcome, written.entry.exec), ("merged", True))
        self.assertEqual(self.drive.read_text("a.txt"), "one\n2\n3\n4\nfive\n")
        copied = self.drive.write(seen, "mine", on_conflict="copy")
        assert copied.copy is not None
        self.assertEqual((copied.outcome, self.drive.read_text(copied.copy)), ("copied", "mine"))

    def test_an_edit_does_not_drop_an_earlier_step(self) -> None:
        first = self.drive.write("a", "one two").entry
        change = self.drive.change()
        change.edit("a", "one", "1")
        change.move("a", "b")
        with self.assertRaises(Invalid):
            change.edit("b", "two", "2")
        change.commit()
        self.assertEqual(self.drive.read_text("b"), "1 two")
        change = self.drive.change()
        change.restore("b", rev=first.rev)
        with self.assertRaises(Invalid):
            change.edit("b", "two", "2")

    def test_names_used_again_in_one_change(self) -> None:
        self.drive.write("a", "x theirs")
        self.drive.write("d/x", "old", exec=True)
        with self.drive.change() as change:
            change.write("a", "x mine", on_conflict="copy")
            change.move("a", "b")
            change.edit("b", "x", "edited")
            change.delete("d")
            change.write("d/y", "new")
            change.delete("d")
            change.mkdir("n")
            change.delete("n", base=self.drive.info().seq)
        self.assertEqual(sorted(self.content().values()), ["edited theirs", "x mine"])

    def test_a_delete_with_base_can_be_sent_again(self) -> None:
        rev = self.drive.write("a", "").entry.rev
        for _ in range(2):
            change = self.drive.change(key="again")
            change.delete("a", base=rev)
            self.assertEqual(change.commit().results[0].outcome, "applied")

    def test_a_move_with_base_can_be_sent_again(self) -> None:
        for reused in (False, True):
            with self.subTest(reused=reused):
                name = f"log{reused:d}"
                first = self.drive.write(name, "1").entry
                for again in (False, True):
                    change = self.drive.change(key=name)
                    change.move(name, name + ".1", base=first.rev)
                    done = change.commit().results[0]
                    self.assertEqual((done.outcome, done.entry.id), ("applied", first.id))
                    if reused and not again:
                        self.drive.write(name, "2")
                self.assertEqual(self.drive.read_text(name + ".1"), "1")
                if reused:
                    self.assertEqual(self.drive.read_text(name), "2")
        with self.assertRaises(NotFound):
            self.drive.move("log0", "elsewhere", base=1)
        with self.assertRaises(NotFound):
            self.drive.change().move("log0", "elsewhere")

    def test_a_move_of_an_entry_can_be_sent_again(self) -> None:
        seen = self.drive.write("log", "1").entry
        for _ in range(2):
            change = self.drive.change(key="again")
            change.move(seen, "log.1")
            self.assertEqual(change.commit().results[0].entry.id, seen.id)
            self.drive.write("log", "2", on_conflict="copy")

    def test_a_delete_after_a_restore_to_that_name(self) -> None:
        self.drive.write("b", "B")
        gone = self.drive.write("x", "X").entry
        self.drive.delete("x")
        change = self.drive.change()
        change.delete("b")
        change.restore("x", to="b")
        change.delete("b")
        self.assertEqual([r.outcome for r in change.commit().results], ["applied"] * 3)
        self.assertEqual(self.content(), {})
        self.assertIn(gone.id, [e.id for e in self.drive.list(recursive=True, deleted=True)])

    def test_an_edit_after_a_restore_to_another_name(self) -> None:
        self.drive.write("b", "B")
        self.drive.write("x", "X")
        self.drive.delete("x")
        change = self.drive.change()
        change.delete("b")
        change.restore("x", to="b")
        with self.assertRaises(Invalid):
            change.edit("b", "B", "edited")
        change.commit()
        self.assertEqual(self.content(), {"b": "X"})

    def test_a_restore_of_what_is_not_deleted_moves_nothing(self) -> None:
        self.drive.write("b", "B")
        self.drive.write("x", "X")
        with self.drive.change() as change:
            change.restore("x", to="b")
            change.delete("b")
        self.assertEqual(self.content(), {"x": "X"})

    def test_a_delete_keeps_what_took_the_path(self) -> None:
        old = self.drive.write("a", "old").entry
        plain, based = self.drive.change(), self.drive.change()
        plain.delete("a")
        based.delete("a", base=old.rev)
        self.drive.delete("a")
        self.drive.write("a", "new")
        done = plain.commit().results[0]
        self.assertEqual((done.outcome, done.entry.id), ("unchanged", old.id))
        with self.assertRaises(Stale):
            based.commit()
        self.assertEqual(self.content(), {"a": "new"})
