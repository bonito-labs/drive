"""A watch must not join two drive histories across event notifications."""

import contextlib
from collections.abc import Iterator
from dataclasses import replace
from unittest.mock import patch

from support import Case

from bonito_drive import DriveReset, Unavailable


class WatchPages(Case):
    def setUp(self) -> None:
        super().setUp()
        self.first = self.drive.write("a", "").entry.rev
        self.second = self.drive.write("b", "").entry.rev
        self.watch = self.drive.watch(0)
        self.addCleanup(self.stop_watch)
        self.get = self.drive._get
        info = self.drive.info()
        self.stamp: dict[str, str | int] = {"epoch": info.epoch, "seq": info.seq}

    def stop_watch(self) -> None:
        self.watch.close()
        self.assertEqual(list(self.watch), [])

    @contextlib.contextmanager
    def pages(self, *stamps: dict[str, str | int] | None) -> Iterator[None]:
        replies = iter(stamps)
        self.requests: list[str] = []

        def get(path: str, query: dict[str, object] | None = None) -> dict[str, object]:
            self.requests.append(path)
            if path != "/changes":
                other: dict[str, object] = self.get(path, query)
                return other
            page: dict[str, object] = self.get(path, {**(query or {}), "limit": 1})
            stamp = next(replies)
            if stamp is None:
                page.pop("snapshot", None)
            else:
                page["snapshot"] = stamp
            return page

        with patch.object(self.drive, "_get", side_effect=get):
            yield

    def test_restore_before_the_first_page(self) -> None:
        with self.pages({**self.stamp, "epoch": "restored"}):
            with self.assertRaises(DriveReset):
                next(self.watch)

    def test_restore_between_pages(self) -> None:
        with self.pages(self.stamp, {**self.stamp, "epoch": "restored"}):
            self.assertEqual(next(self.watch).seq, self.first)
            with self.assertRaises(DriveReset):
                next(self.watch)
        self.assertEqual(self.watch.seq, self.first)

    def test_stamps_stop_on_the_next_notification(self) -> None:
        with self.pages(self.stamp, self.stamp, None):
            self.assertEqual(next(self.watch).seq, self.first)
            self.assertEqual(next(self.watch).seq, self.second)
            self.drive.write("c", "")
            with self.assertRaises(DriveReset):
                next(self.watch)

    def test_reconnect_checks_the_head_seen_on_a_partial_page(self) -> None:
        # The first page reveals a second commit. Lose the next request and
        # reconnect to a copy that only has the first, in the same epoch.
        earlier = replace(self.drive.info(), seq=self.first)

        def page(path: str, query: dict[str, object] | None = None) -> dict[str, object]:
            assert query is not None
            if query["after"] == self.first:
                raise Unavailable("lost second page")
            reply: dict[str, object] = self.get(path, {**query, "limit": 1})
            return reply

        with patch.object(self.drive, "info", return_value=earlier), self.drive.watch(0) as watch:
            with patch.object(self.drive, "_get", page), patch.object(
                watch, "_events", side_effect=[(self.first,), AssertionError("opened after rollback")]
            ):
                self.assertEqual(next(watch).seq, self.first)
                with self.assertRaises(DriveReset):
                    next(watch)
                self.assertEqual(watch.seq, self.first)

    def test_head_moves_back_before_the_first_connection(self) -> None:
        earlier = replace(self.drive.info(), seq=self.first)
        with patch.object(self.drive, "info", return_value=earlier), patch.object(
            self.watch, "_events", side_effect=AssertionError("opened after rollback")
        ):
            with self.assertRaises(DriveReset):
                next(self.watch)
        self.assertEqual(self.watch.seq, 0)

    def test_page_behind_the_notification_is_rejected(self) -> None:
        with patch.object(self.watch, "_events", return_value=(self.second + 1,)):
            with self.assertRaises(DriveReset):
                next(self.watch)
        self.assertEqual(self.watch.seq, 0)

    def test_an_older_server_does_not_need_extra_requests(self) -> None:
        with self.pages(None, None):
            self.assertEqual(next(self.watch).seq, self.first)
            self.assertEqual(next(self.watch).seq, self.second)
        self.assertEqual(self.requests, ["", "/changes", "/changes"])
