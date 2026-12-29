from support import Case

from bonito_drive import Entry


class MovingPages(Case):
    """Listings of more than one page while the drive changes."""

    def fill(self, folder: str = "") -> list[str]:
        paths = [f"{folder}f{i:04}" for i in range(1100)]
        for part in (paths[:1000], paths[1000:]):
            with self.drive.change() as change:
                for path in part:
                    change.write(path, "")
        return paths

    def test_moves_between_pages(self) -> None:
        for recursive in (False, True):
            with self.subTest(recursive=recursive):
                folder = f"d{recursive:d}/"
                paths = self.fill(folder)
                entries = self.drive.list(folder[:-1], recursive=recursive)
                seen = [next(entries).path]
                self.drive.move(paths[1050], folder + "a")
                self.drive.move(paths[3], folder + "z")
                self.drive.delete(paths[1051])
                self.drive.write(folder + "y", "")
                self.assertEqual(seen + [e.path for e in entries], paths)

    def test_a_loop_that_renames_ends(self) -> None:
        paths, seen = self.fill(), []
        for entry in self.drive.list():
            seen.append(entry.path)
            if len(seen) > len(paths):
                break
            if len(seen) % 50 == 0:
                self.drive.move(entry.path, "z-" + entry.path)
        self.assertEqual(seen, paths)

    def test_a_folder_token_sees_the_same(self) -> None:
        paths = self.fill("in/")
        self.drive.write("out", "")
        token = self.account.create_token("t", self.name, folder="in").secret
        entries = self.connect(token=token).list("in")
        first: Entry = next(entries)
        self.assertEqual(first, self.drive.stat(first.path))
        self.drive.move(paths[1050], "in/a")
        self.assertEqual([first.path] + [e.path for e in entries], paths)
