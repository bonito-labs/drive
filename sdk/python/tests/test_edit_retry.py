"""An edit can retry a newer revision, but never another file at the same path."""

from collections.abc import Callable

from support import Case, Proxy

from bonito_drive import Drive, EditNotFound, NotFound, Stale


class EditRetry(Case):
    def before_commit(self, act: Callable[[], object], token: str = "") -> tuple[Drive, Proxy]:
        proxy = self.proxy()
        editor = self.connect(proxy.url, token)
        proxy.seen.clear()

        def race(method: str, path: str) -> None:
            if path.endswith("/commits"):
                proxy.fault = lambda *_: None
                act()

        proxy.fault = race
        return editor, proxy

    def refuses(self, act: Callable[[], object], token: str = "") -> None:
        editor, proxy = self.before_commit(act, token)
        with self.assertRaises(Stale):
            editor.edit("in/live/a", "old", "new")
        # Only look up the name after the rejected commit. Never fetch
        # the replacement's manifest or blocks, or try a second commit.
        commit = next(i for i, (_, p) in enumerate(proxy.seen) if p.endswith("/commits"))
        self.assertEqual(proxy.seen[commit + 1:], [proxy.seen[0]])
        self.assertIn("/stat?", proxy.seen[0][1])

    def test_swap_with_same_revision_and_text_in_a_limited_folder(self) -> None:
        with self.drive.change() as change:
            change.write("in/live/a", "old")
            change.write("in/next/a", "old")
        first = self.drive.stat("in/live/a")
        writer = self.account.create_token("writer", self.name, folder="in", write=True)

        def swap() -> None:
            with self.drive.change() as moves:
                moves.move("in/live", "in/away")
                moves.move("in/next", "in/live")

        self.refuses(swap, writer.secret)
        now = self.drive.stat("in/live/a")
        self.assertNotEqual(now.id, first.id)
        self.assertEqual(now.rev, first.rev)
        self.assertEqual(self.drive.read_text(now), "old")
        self.assertEqual(self.drive.read_text("in/away/a"), "old")

    def test_name_reused_after_rename(self) -> None:
        first = self.drive.write("in/live/a", "old").entry

        def reuse() -> None:
            self.drive.move(first, "away")
            self.drive.write("in/live/a", "old")

        self.refuses(reuse)
        self.assertEqual(self.drive.read_text("in/live/a"), "old")
        self.assertEqual(self.drive.read_text("away"), "old")

    def test_deleted_during_edit(self) -> None:
        first = self.drive.write("in/live/a", "old").entry
        self.refuses(lambda: self.drive.delete(first))

    def test_retry_uses_latest_text_and_exec(self) -> None:
        first = self.drive.write("a", "old").entry
        editor, proxy = self.before_commit(lambda: self.drive.write(first, "old and old", exec=True))
        done = editor.edit("a", "old", "new", all=True)
        self.assertEqual(done.entry.id, first.id)
        self.assertTrue(done.entry.exec)
        self.assertEqual(self.drive.read_text("a"), "new and new")
        self.assertEqual(sum("/stat?" in p for _, p in proxy.seen), 2)

    def test_entry_follows_the_order_after_name_reuse(self) -> None:
        order = "order: 1187\nquantity: 400\nfinish: none\n"
        seen = self.drive.write("order.txt", order).entry
        moved = self.drive.move(seen, "print-order.txt").entry
        self.drive.write(moved, order.replace("400", "1400"))
        other = self.drive.write(seen.path, order).entry

        saved = self.drive.edit(seen, "\nfinish: none\n", "\nfinish: foil\n", message="add foil")
        self.assertEqual((saved.entry.id, saved.entry.path), (seen.id, moved.path))
        self.assertEqual(self.drive.read_text(moved.path), "order: 1187\nquantity: 1400\nfinish: foil\n")
        self.assertEqual(next(self.drive.history(id=seen.id)).message, "add foil")

        # The quantity to correct was never in the revision we saw.
        self.drive.edit(seen, "\nquantity: 1400\n", "\nquantity: 400\n")
        self.assertEqual(self.drive.read_text(moved.path), order.replace("none", "foil"))
        self.assertEqual([e.seq for e in self.drive.history(id=seen.id)], [6, 5, 3, 2, 1])
        self.assertEqual(self.drive.stat(seen.path), other)

    def test_entry_deleted_and_replaced(self) -> None:
        seen = self.drive.write("order", "old").entry

        def reuse() -> None:
            self.drive.delete(seen)
            self.drive.write(seen.path, "old")

        editor, proxy = self.before_commit(reuse)
        with self.assertRaises(Stale):
            editor.edit(seen, "old", "new")
        self.assertEqual(sum(p.endswith("/commits") for _, p in proxy.seen), 1)
        with self.assertRaises(NotFound):
            self.drive.edit(seen, "old", "new")
        self.assertEqual(self.drive.info().seq, 3)
        self.assertNotEqual(self.drive.stat(seen.path).id, seen.id)
        self.assertEqual(self.drive.read_text(seen.path), "old")

    def test_entry_retry_keeps_another_field_after_a_move(self) -> None:
        text = "quantity: 1400\nfinish: foil\n"
        seen = self.drive.write("order", text).entry

        def change_finish() -> None:
            moved = self.drive.move(seen, "print").entry
            self.drive.write(moved, text.replace("foil", "gold foil"), exec=True)
            self.drive.write(seen.path, text)

        editor, proxy = self.before_commit(change_finish)
        saved = editor.edit(seen, "quantity: 1400\n", "quantity: 400\n")
        self.assertEqual(sum(p.endswith("/commits") for _, p in proxy.seen), 2)
        self.assertEqual((saved.entry.id, saved.entry.path, saved.entry.exec), (seen.id, "print", True))
        self.assertEqual(self.drive.read_text("print"), "quantity: 400\nfinish: gold foil\n")
        self.assertEqual(self.drive.read_text(seen.path), text)

    def test_entry_retry_refuses_a_competing_quantity(self) -> None:
        seen = self.drive.write("order", "quantity: 1400\nfinish: foil\n").entry
        competing = "quantity: 14000\nfinish: foil\n"
        editor, proxy = self.before_commit(lambda: self.drive.write(seen, competing))
        with self.assertRaises(EditNotFound):
            editor.edit(seen, "quantity: 1400\n", "quantity: 400\n")
        self.assertEqual(sum(p.endswith("/commits") for _, p in proxy.seen), 1)
        self.assertEqual(self.drive.info().seq, 2)
        self.assertEqual(self.drive.read_text(seen.path), competing)
