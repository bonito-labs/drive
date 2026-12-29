"""A closing watch must leave its caller at the last consumed commit."""

import threading
from collections.abc import Iterator
from concurrent.futures import ThreadPoolExecutor
from unittest.mock import patch

from support import Case

from bonito_drive import Drive, DriveInfo


class WatchClose(Case):
    def close_during_page(self, drive: Drive, after: int, visible: int) -> None:
        ready, resume = threading.Event(), threading.Event()
        get = drive._get
        watch = drive.watch(after)
        sizes: list[int] = []

        def pause(path: str, query: dict[str, object] | None = None) -> dict[str, object]:
            page: dict[str, object] = get(path, query)
            if path == "/changes":
                changes = page["changes"]
                assert changes is None or isinstance(changes, list)
                sizes.append(len(changes or []))
                ready.set()
                self.assertTrue(resume.wait(10))
            return page

        with patch.object(drive, "_get", side_effect=pause), ThreadPoolExecutor(1) as pool:
            pending = pool.submit(next, watch, None)
            arrived = ready.wait(10)
            watch.close()
            try:
                self.assertTrue(arrived)
                seq = drive.info().seq
                self.assertGreater(seq, after)
            finally:
                resume.set()
            late = pending.result(timeout=10)
            self.assertEqual(pool.submit(drive.info).result(timeout=10).seq, seq)
        self.assertEqual(list(watch), [])
        self.assertEqual(sizes, [visible])
        self.assertIsNone(late)
        self.assertEqual(watch.seq, after)

    def test_close_discards_a_fetched_commit(self) -> None:
        self.drive.write("a", "first")
        self.close_during_page(self.drive, 0, 1)

    def test_close_does_not_advance_past_an_empty_page(self) -> None:
        self.drive.mkdir("shared")
        token = self.account.create_token("reader", self.name, folder="shared")
        reader = self.connect(token=token.secret)
        after = reader.info().seq
        self.drive.write("outside", "hidden")
        self.close_during_page(reader, after, 0)

    def test_close_before_the_page_request(self) -> None:
        seq = self.drive.write("a", "").entry.rev
        watch = self.drive.watch(0)

        def notice() -> Iterator[int]:
            watch.close()
            yield seq

        with patch.object(watch, "_events", notice), patch.object(self.drive, "_get", wraps=self.drive._get) as get:
            commits = list(watch)
        self.assertEqual([c.args[0] for c in get.call_args_list], [""])
        self.assertEqual(commits, [])
        self.assertEqual(watch.seq, 0)

    def test_close_during_the_connection_check(self) -> None:
        watch = self.drive.watch()
        info = self.drive.info

        def closing() -> DriveInfo:
            result = info()
            watch.close()
            return result

        with patch.object(self.drive, "info", closing), patch.object(watch, "_events", return_value=()) as stream:
            self.assertEqual(list(watch), [])
        stream.assert_not_called()
