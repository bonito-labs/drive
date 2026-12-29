"""The first page anchors the read. A later page must still belong to it."""

from __future__ import annotations

from collections.abc import Iterator
from unittest.mock import patch

from support import Case

from bonito_drive import DriveReset, Invalid


class PageSnapshots(Case):
    def setUp(self) -> None:
        super().setUp()
        self.drive.write("a", "")
        self.drive.write("b", "")
        self.get = self.drive._get
        info = self.drive.info()
        self.stamp: dict[str, str | int] = {"epoch": info.epoch, "seq": info.seq}

    def test_each_page_is_one_request(self) -> None:
        seen: list[tuple[str, dict[str, object]]] = []

        def stamped(path: str, query: dict[str, object] | None = None) -> dict[str, object]:
            seen.append((path, dict(query or {})))
            page: dict[str, object] = self.get(path, {**(query or {}), "limit": 1})
            page["snapshot"] = self.stamp
            return page

        with patch.object(self.drive, "_get", side_effect=stamped):
            self.assertEqual([e.path for e in self.drive.list()], ["a", "b"])
            self.assertEqual([e.entry.path for e in self.drive.changes()], ["a", "b"])
        self.assertEqual([p for p, _ in seen], ["/entries"] * 2 + ["/changes"] * 2)
        self.assertEqual(seen[1][1]["as_of"], self.stamp["seq"])

    def test_old_server_probe_is_discarded_once_per_drive(self) -> None:
        seen: list[str] = []

        def old(path: str, query: dict[str, object] | None = None) -> dict[str, object]:
            seen.append(path)
            page: dict[str, object] = self.get(path, query)
            page.pop("snapshot", None)
            if seen == ["/changes"]:
                self.drive.write("c", "")
            return page

        with patch.object(self.drive, "_get", side_effect=old):
            for _ in range(2):
                self.assertEqual([e.entry.path for e in self.drive.changes()], ["a", "b", "c"])
        self.assertEqual(seen, ["/changes", "", "/changes", "", "", "/changes", ""])

    def test_a_missing_or_changed_stamp_stops_before_page_two(self) -> None:
        cases: tuple[dict[str, str | int] | None, ...] = (
            None,
            {"epoch": "different", "seq": 20},
            {**self.stamp, "seq": 1},
        )
        for read in (self.drive.list, self.drive.changes):
            for second in cases:
                with self.subTest(read=read.__name__, second=second):
                    stamps: Iterator[dict[str, str | int] | None] = iter((self.stamp, second))

                    def get(path: str, query: dict[str, object] | None = None) -> dict[str, object]:
                        if path == "":
                            root: dict[str, object] = self.get(path)
                            return root
                        page: dict[str, object] = self.get(path, {**(query or {}), "limit": 1})
                        stamp = next(stamps)
                        if stamp is None:
                            page.pop("snapshot", None)
                        else:
                            page["snapshot"] = stamp
                        return page

                    with patch.object(self.drive, "_get", side_effect=get):
                        pages = read()
                        next(pages)
                        with self.assertRaises(DriveReset):
                            next(pages)

    def test_invalid_is_not_a_legacy_page(self) -> None:
        bad: list[object] = [None, {}, [], {"epoch": "", "seq": 2}, {"seq": 2}, {"epoch": "e"}]
        bad.extend({"epoch": "e", "seq": n} for n in (-1, 1 << 63, True, "2", 2.0))
        for read in (self.drive.list, self.drive.changes):
            for stamp in bad:
                with self.subTest(read=read.__name__, stamp=stamp):
                    with patch.object(self.drive, "_get", return_value={"snapshot": stamp}):
                        with self.assertRaises(Invalid):
                            next(read())
