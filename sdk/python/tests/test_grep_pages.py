from typing import Any
from unittest import mock

from support import Case


class GrepPages(Case):
    def setUp(self) -> None:
        super().setUp()
        self.limits: list[int] = []  # asked for, one per request
        self.sizes: list[int] = []  # matches in each reply that has any
        send = self.drive._client.json

        def json(method: str, target: str, **options: Any) -> Any:
            page = send(method, target, **options)
            if target.endswith("/grep"):
                self.limits.append(options["body"].get("limit", 0))
                if page["matches"]:
                    self.sizes.append(len(page["matches"]))
            return page

        patch = mock.patch.object(self.drive._client, "json", json)
        patch.start()
        self.addCleanup(patch.stop)

    def write(self, path: str, lines: int) -> list[tuple[str, int, str]]:
        self.drive.write(path, "".join(f"k{i}\n" for i in range(1, lines + 1)))
        return [(path, i, f"k{i}") for i in range(1, lines + 1)]

    def test_later_pages_are_large(self) -> None:
        want = self.write("big.txt", 2350)
        self.assertEqual([(m.path, m.line, m.text) for m in self.drive.grep("k")], want)
        self.assertEqual(self.sizes, [100, 1000, 1000, 250])
        self.assertEqual((self.limits[0], set(self.limits[1:])), (0, {1000}))

    def test_pages_across_files(self) -> None:
        want = self.write("a.txt", 700) + self.write("b.txt", 700)
        self.drive.write("c.bin", b"\0k")
        found = self.drive.grep("k")
        self.assertEqual([(m.path, m.line, m.text) for m in found], want)
        self.assertEqual(found.skipped, 1)

    def test_pages_with_context_stay_small(self) -> None:
        self.write("big.txt", 350)
        found = list(self.drive.grep("k", context=1))
        self.assertEqual([m.line for m in found], list(range(1, 351)))
        self.assertEqual((found[100].before, found[100].after), (("k100",), ("k102",)))
        self.assertEqual((self.sizes, set(self.limits)), ([100, 100, 100, 50], {0}))

    def test_a_page_is_fetched_only_when_it_is_read(self) -> None:
        self.write("big.txt", 2350)
        found = self.drive.grep("k")
        self.assertEqual(self.limits, [])
        for _ in range(100):
            next(found)
        self.assertEqual(self.limits, [0])
        self.assertEqual(next(found).line, 101)
        self.assertEqual(self.limits, [0, 1000])
