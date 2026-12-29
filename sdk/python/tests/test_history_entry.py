from dataclasses import replace
from typing import Any
from unittest.mock import patch
from urllib.parse import parse_qs, urlsplit

from support import Case

from bonito_drive import Invalid


class EntryHistory(Case):
    def test_move_reuse_delete_and_restore(self) -> None:
        self.drive.write("order.txt", "400")
        order = self.drive.stat("order.txt")
        moved = self.drive.move(order, "queued.txt").entry
        replacement = self.drive.write(order.path, "400").entry
        updated = self.drive.write(moved, "1400").entry
        deleted = self.drive.delete(updated).entry
        self.assertEqual([e.entry for e in self.drive.history(order)], [deleted, updated, moved, order])

        restored = self.drive.restore(deleted, to="printed.txt").entry
        events = list(self.drive.history(order))
        self.assertEqual([e.entry for e in events], [restored, deleted, updated, moved, order])
        self.assertEqual(events, list(self.drive.history(id=order.id)))
        self.assertEqual(events, list(self.drive.history(deleted, id=order.id)))
        self.assertEqual([e.entry for e in self.drive.history(path=order.path)], [replacement, moved, order])
        self.assertEqual([e.entry for e in self.drive.history(order.path, id=order.id)], [moved, order])

    def test_filters_on_every_page(self) -> None:
        session = "print #7 ü"
        writer = self.connect(session=session)
        first = writer.write("order.txt", "400").entry
        moved = self.drive.move(first, "queued.txt").entry  # Different session.
        writer.write(first.path, "400")
        latest = writer.write(moved, "1400").entry

        proxy = self.proxy()
        reader = self.connect(proxy.url)
        proxy.seen.clear()
        get = reader._get

        def one_at_a_time(what: str, query: dict[str, Any]) -> Any:
            return get(what, {**query, "limit": 1})

        with patch.object(reader, "_get", one_at_a_time):
            events = reader.history(path=first, user=first.actor.user, session=session)
            self.assertEqual(proxy.seen, [])
            self.assertEqual(next(events).entry, latest)
            self.assertEqual(len(proxy.seen), 1)
            self.assertEqual(next(events).entry, first)
            self.assertIsNone(next(events, None))

        filters = {"id": [first.id], "user": [first.actor.user], "session": [session], "limit": ["1"]}
        queries = [parse_qs(urlsplit(url).query, keep_blank_values=True) for _, url in proxy.seen]
        self.assertEqual(queries, [filters, {**filters, "before": [str(latest.rev)]}])
        self.assertEqual(list(reader.history(first, user="someone-else")), [])

    def test_invalid_entry_cannot_broaden_or_redirect_history(self) -> None:
        folder = self.drive.mkdir("orders").entry
        order = self.drive.write("orders/live.txt", "400").entry
        other = self.drive.write("orders/other.txt", "400").entry
        for invalid in (folder, replace(order, id="")):
            with self.assertRaises(Invalid):
                list(self.drive.history(invalid))
        with self.assertRaises(Invalid):
            list(self.drive.history(order, id=other.id))
