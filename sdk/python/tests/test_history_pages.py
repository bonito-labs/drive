"""History must make progress toward older commits, even on empty pages."""

from unittest.mock import patch

from support import Case

from bonito_drive import Invalid


class HistoryPages(Case):
    def test_invalid_first_cursor_does_not_restart_history(self) -> None:
        for cursor in (0, -1, True, "2", 2.0, 1 << 63, None):
            with self.subTest(cursor=cursor):
                page = {"changes": [], "more": True, "next": cursor}
                with patch.object(self.drive, "_get", side_effect=[page, AssertionError("retried invalid cursor")]):
                    with self.assertRaises(Invalid):
                        next(self.drive.history())

    def test_repeated_or_increasing_cursor_stops_the_scan(self) -> None:
        for cursor in (5, 6):
            with self.subTest(cursor=cursor):
                pages = [
                    {"changes": [], "more": True, "next": 5},
                    {"changes": [], "more": True, "next": cursor},
                    AssertionError("continued without progress"),
                ]
                with patch.object(self.drive, "_get", side_effect=pages):
                    with self.assertRaises(Invalid):
                        next(self.drive.history())

    def test_empty_pages_can_advance_to_a_matching_commit(self) -> None:
        entry = self.drive.write("order.txt", "400").entry
        middle = self.drive.write("other.txt", "1").entry
        latest = self.drive.write("latest.txt", "2").entry
        pages = [
            {"changes": [], "more": True, "next": latest.rev},
            {"changes": [], "more": True, "next": middle.rev},
            self.drive._get("/history", {"id": entry.id, "before": middle.rev}),
        ]
        with patch.object(self.drive, "_get", side_effect=pages) as get:
            self.assertEqual([event.entry for event in self.drive.history(entry)], [entry])
            self.assertEqual(get.call_count, 3)
